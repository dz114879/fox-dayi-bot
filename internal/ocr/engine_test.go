package ocr

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fox-dayi-bot/internal/attachment"
	"github.com/disgoorg/disgo/discord"
)

func TestBoundedQueue(t *testing.T) {
	var fetched atomic.Int64
	var active atomic.Int64
	start, finish := make(chan struct{}, 3), make(chan struct{})
	e := New(1, func(_ context.Context, _ discord.Attachment, _ int) ([]byte, error) { fetched.Add(1); return nil, nil }, func(ctx context.Context, b []byte) (Reading, error) {
		if active.Add(1) != 1 {
			t.Error("parallel recognizers")
		}
		start <- struct{}{}
		<-finish
		active.Add(-1)
		return Reading{Text: "api.example.org"}, nil
	})
	attachments := []discord.Attachment{{Filename: "img.png"}}
	first, second := make(chan struct{}), make(chan struct{})
	go func() { e.Scan(t.Context(), attachments); close(first) }()
	<-start
	go func() { e.Scan(t.Context(), attachments); close(second) }()
	until := time.Now().Add(3 * time.Second)
	for len(e.slots) != 2 {
		if time.Now().After(until) {
			t.Fatal("queue")
		}
		runtime.Gosched()
	}
	_, notes := e.Scan(t.Context(), attachments)
	a, q := e.Load()
	if len(notes) != 1 || notes[0] != ErrBusy.Error() || fetched.Load() != 1 || a != 1 || q != 1 {
		t.Fatal(notes, fetched.Load(), a, q)
	}
	close(finish)
	<-first
	<-second
	if fetched.Load() != 2 || active.Load() != 0 {
		t.Fatal("worker leak")
	}
}
func TestValidationAndPartial(t *testing.T) {
	var count int
	e := New(0, func(_ context.Context, a discord.Attachment, _ int) ([]byte, error) {
		count++
		return []byte(a.Filename), nil
	}, func(_ context.Context, b []byte) (Reading, error) {
		if string(b) == "broken.png" {
			return Reading{}, errors.New("sensitive temporary error")
		}
		return Reading{Text: "x.example"}, nil
	})
	video := "video/mp4"
	all := []discord.Attachment{{Filename: "1.png", ContentType: &video}, {Filename: "a.json"}, {Filename: "good.jpg"}, {Filename: "broken.png"}, {Filename: "2.png", Size: MaxBytes + 1}, {Filename: "4.png"}}
	src, notes := e.Scan(t.Context(), all)
	if count != 2 || len(src) != 1 || len(notes) != 3 || strings.Contains(strings.Join(notes, " "), "sensitive") {
		t.Fatal(count, notes, src)
	}
	if _, err := prepare([]byte("invalid")); !errors.Is(err, ErrFormat) {
		t.Fatal(err)
	}
	if _, err := prepare(make([]byte, MaxBytes+1)); !errors.Is(err, attachment.ErrLimit) {
		t.Fatal(err)
	}
	if _, err := prepare(picture(t, 8193)); !errors.Is(err, ErrPixels) {
		t.Fatal(err)
	}
	if _, err := prepare(picture(t, 30)); err != nil {
		t.Fatal(err)
	}
}
func picture(t *testing.T, w int) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, w, 20))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func TestDeadlineAndOutput(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("POSIX mock commands")
	}
	path := filepath.Join(t.TempDir(), "reader")
	data := picture(t, 50)
	for _, tc := range []struct {
		script string
		want   error
	}{{"exec sleep 20", ErrTimeout}, {"exec head -c 100000 /dev/zero", ErrOutput}, {"exit 1", ErrProcess}, {"cat >/dev/null; echo x.example", nil}} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+tc.script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 600*time.Millisecond)
		start := time.Now()
		r, err := Tesseract(path)(ctx, data)
		cancel()
		if !errors.Is(err, tc.want) || time.Since(start) > 3*time.Second {
			t.Fatal(err, tc.want)
		}
		if err == nil && strings.TrimSpace(r.Text) != "x.example" {
			t.Fatal(r)
		}
	}
}
