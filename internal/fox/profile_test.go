//go:build linux

package fox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"fox-dayi-bot/internal/ocr"
	"github.com/disgoorg/disgo/discord"
)

func currentKiB(t *testing.T) int {
	t.Helper()
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			n, err := strconv.Atoi(strings.Fields(line)[1])
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
	}
	t.Fatal("RSS metric unavailable")
	return 0
}

// Exercise the actual interaction decoder, permission checks, query paths,
// file limits, Tesseract process and multipart-capable local REST transport.
// This is a component profile, not a production Gateway measurement.
func TestLocalProfile(t *testing.T) {
	root := os.Getenv("FOX_SYNTHETIC_SAMPLES")
	if root == "" {
		t.Skip("requires generated fixtures; use tools/profile.py")
	}
	h := setup(t)
	h.call(owner, addRule("example.com"))
	samples := []string{"clear-01.png", "small-02.png", "blank-01.png"}
	count := 0
	h.app.ocr = ocr.New(3, func(_ context.Context, _ discord.Attachment, _ int) ([]byte, error) {
		file := samples[count%len(samples)]
		count++
		return os.ReadFile(filepath.Join(root, file))
	}, ocr.Tesseract("tesseract"))
	for i := range 40 {
		h.call(role, table("查询", str("地址", fmt.Sprintf("x%d.example.com", i))))
	}
	before := currentKiB(t)
	high := before
	for i := range 2000 {
		h.at = h.at.Add(time.Second)
		switch i % 4 {
		case 0:
			h.call(role, table("统计"))
		case 1:
			h.call(role, table("查询", str("地址", "sub.example.com")))
		case 2:
			h.call(role, inspectMessage(fmt.Sprint(50100+i), object{"content": "sub.example.com 192.0.2.8 www.example.org"}))
		case 3:
			h.call(trusted, subCommand("快速处罚", "查询", str("用户id", "44")))
		}
		if i%25 == 0 {
			high = max(high, currentKiB(t))
		}
	}
	ordinary := currentKiB(t)
	for i := range 12 {
		data := inspectMessage(fmt.Sprint(60000+i), object{"attachments": []object{{"filename": "fixture.png", "content_type": "image/png"}}})
		r := h.call(role, data)
		switch i % 3 {
		case 0:
			expect(t, r, "api.example.com")
		case 1:
			expect(t, r, "192.0.2.47")
		case 2:
			if !strings.Contains(r.Content, "未发现地址") && !strings.Contains(r.Content, "未识别出文字") {
				t.Fatal("unexpected blank verdict")
			}
		}
	}
	a, q := h.app.ocr.Load()
	if count != 12 || a != 0 || q != 0 {
		t.Fatal("unreleased OCR slot")
	}
	if _, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil); err != syscall.ECHILD {
		t.Fatal("unexpected remaining child process", err)
	}
	t.Logf("sampleKiB warm=%d ordinary=%d high=%d afterOCR=%d calls=2000 ocr=%d children=0", before, ordinary, high, currentKiB(t), count)
}
