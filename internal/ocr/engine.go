// Package ocr starts one short-lived local recognizer at a time. Pending
// requests hold attachment metadata only. No image or OCR text goes to logs.
package ocr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"fox-dayi-bot/internal/attachment"
	"fox-dayi-bot/internal/catalog"
	"github.com/disgoorg/disgo/discord"
)

const (
	MaxBytes  = 5 << 20
	MaxPixels = 8_000_000
	MaxOutput = 32 << 10
	MaxImages = 3
	Timeout   = 12 * time.Second
)

var (
	ErrBusy    = errors.New("本地识别队列已满")
	ErrFormat  = errors.New("图片损坏或格式不支持，请使用 PNG、JPEG 或 GIF")
	ErrPixels  = errors.New("图片像素或尺寸超限")
	ErrTimeout = errors.New("本地识别超时")
	ErrStopped = errors.New("识别任务已取消")
	ErrProcess = errors.New("本地识别程序运行失败")
	ErrOutput  = errors.New("识别文字超限")
)

type Reading struct {
	Text    string
	Elapsed time.Duration
	PeakKiB int64
}
type Run func(context.Context, []byte) (Reading, error)
type Engine struct {
	slots, active chan struct{}
	run           Run
	download      attachment.Fetch
	timeout       time.Duration
	Alert         func(string)
}

func New(queue int, fetch attachment.Fetch, run Run) *Engine {
	return &Engine{slots: make(chan struct{}, 1+max(0, min(queue, 12))), active: make(chan struct{}, 1), run: run, download: fetch, timeout: Timeout, Alert: func(string) {}}
}
func (e *Engine) Load() (int, int) { return len(e.active), max(0, len(e.slots)-len(e.active)) }

func isImage(a discord.Attachment) bool {
	if a.ContentType != nil && *a.ContentType != "" {
		mime, _, _ := strings.Cut(strings.ToLower(*a.ContentType), ";")
		return strings.HasPrefix(mime, "image/")
	}
	switch strings.ToLower(filepath.Ext(a.Filename)) {
	case ".jpg", ".jpeg", ".png", ".gif", ".bmp", ".webp", ".avif":
		return true
	}
	return false
}
func (e *Engine) Scan(ctx context.Context, items []discord.Attachment) ([]catalog.Source, []string) {
	var images []discord.Attachment
	for _, item := range items {
		if isImage(item) {
			images = append(images, item)
		}
	}
	if len(images) == 0 {
		return nil, nil
	}
	if e == nil {
		return nil, []string{fmt.Sprintf("检测到 %d 张图片，本地 OCR 已关闭。", len(images))}
	}
	var notes []string
	if len(images) > MaxImages {
		notes = append(notes, fmt.Sprintf("共 %d 张图片，仅处理前 %d 张。", len(images), MaxImages))
		images = images[:MaxImages]
	}
	// Reserve a queue slot before downloading anything, including the first file.
	select {
	case e.slots <- struct{}{}:
		defer func() { <-e.slots }()
	default:
		return nil, append(notes, ErrBusy.Error())
	}
	select {
	case e.active <- struct{}{}:
		defer func() { <-e.active }()
	case <-ctx.Done():
		return nil, append(notes, ErrStopped.Error())
	}
	var sources []catalog.Source
	for i, img := range images {
		if ctx.Err() != nil {
			return sources, append(notes, ErrStopped.Error())
		}
		label := fmt.Sprintf("图片 %d", i+1)
		r, err := e.one(ctx, img)
		if err != nil {
			notes = append(notes, label+" · "+err.Error())
			if errors.Is(err, ErrProcess) || errors.Is(err, ErrTimeout) || errors.Is(err, ErrOutput) {
				e.Alert("ocr_failed")
			}
			continue
		}
		if strings.TrimSpace(r.Text) == "" {
			notes = append(notes, label+" · 未识别出文字")
			continue
		}
		sources = append(sources, catalog.Source{Label: label, Text: r.Text})
	}
	return sources, notes
}
func (e *Engine) one(parent context.Context, img discord.Attachment) (Reading, error) {
	if img.Size > MaxBytes {
		return Reading{}, attachment.ErrLimit
	}
	ctx, cancel := context.WithTimeout(parent, e.timeout)
	defer cancel()
	b, err := e.download(ctx, img, MaxBytes)
	var r Reading
	if err == nil {
		r, err = e.run(ctx, b)
	}
	if ctx.Err() == context.DeadlineExceeded {
		return Reading{}, ErrTimeout
	}
	if ctx.Err() != nil {
		return Reading{}, ErrStopped
	}
	if len(r.Text) > MaxOutput {
		return Reading{}, ErrOutput
	}
	if err != nil {
		for _, safe := range []error{ErrFormat, ErrPixels, ErrTimeout, ErrStopped, ErrProcess, ErrOutput, attachment.ErrSource, attachment.ErrLimit, attachment.ErrDownload} {
			if errors.Is(err, safe) {
				return Reading{}, safe
			}
		}
		return Reading{}, ErrProcess
	}
	return r, nil
}

// Decode once into a bounded grayscale raster. This strips metadata, extra
// GIF frames and any trailing payload before handing the result to Tesseract.
func prepare(data []byte) ([]byte, error) { return prepareScale(data, 1) }
func prepareScale(data []byte, factor int) ([]byte, error) {
	if len(data) > MaxBytes {
		return nil, attachment.ErrLimit
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, ErrFormat
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 8192 || cfg.Height > 8192 || cfg.Width*cfg.Height > MaxPixels {
		return nil, ErrPixels
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, ErrFormat
	}
	bounds := img.Bounds()
	if bounds.Dx() > cfg.Width || bounds.Dy() > cfg.Height {
		return nil, ErrPixels
	}
	gray := image.NewGray(bounds)
	draw.Draw(gray, bounds, image.White, image.Point{}, draw.Src)
	draw.Draw(gray, bounds, img, bounds.Min, draw.Over)
	if factor > 1 && factor <= 4 && bounds.Dx()*bounds.Dy() <= MaxPixels/(factor*factor) && max(bounds.Dx(), bounds.Dy()) <= 8192/factor {
		gray = enlarge(gray, factor)
	}
	var buf bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}
	if err = encoder.Encode(&buf, gray); err != nil {
		return nil, ErrFormat
	}
	return buf.Bytes(), nil
}

type capWriter struct {
	data     bytes.Buffer
	overflow bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	if len(p) > MaxOutput-w.data.Len() {
		w.overflow = true
		return 0, ErrOutput
	}
	return w.data.Write(p)
}
func Tesseract(executable string) Run { return Scaled(executable, 4) }
func Scaled(executable string, factor int) Run {
	return func(ctx context.Context, raw []byte) (Reading, error) {
		start := time.Now()
		data, err := prepareScale(raw, factor)
		if err != nil {
			return Reading{}, err
		}
		cmd := exec.CommandContext(ctx, executable, "stdin", "stdout", "-l", "eng", "--psm", "6")
		cmd.Env = []string{"OMP_THREAD_LIMIT=1", "OMP_NUM_THREADS=1", "LANG=C", "PATH=/usr/bin:/bin"}
		cmd.Stdin = bytes.NewReader(data)
		var stdout capWriter
		cmd.Stdout = &stdout
		cmd.Stderr = io.Discard
		cmd.WaitDelay = time.Second
		err = cmd.Run()
		r := Reading{Elapsed: time.Since(start), PeakKiB: peak(cmd)}
		if ctx.Err() == context.DeadlineExceeded {
			return r, ErrTimeout
		}
		if ctx.Err() != nil {
			return r, ErrStopped
		}
		if stdout.overflow {
			return r, ErrOutput
		}
		if err != nil {
			return r, ErrProcess
		}
		r.Text = stdout.data.String()
		return r, nil
	}
}

// Purely geometric interpolation. No guesses about domain spelling.
func enlarge(src *image.Gray, n int) *image.Gray {
	w, h := src.Rect.Dx(), src.Rect.Dy()
	dst := image.NewGray(image.Rect(0, 0, n*w, n*h))
	for y := range h * n {
		y0 := y / n
		a, b := src.Pix[y0*src.Stride:], src.Pix[min(y0+1, h-1)*src.Stride:]
		row := dst.Pix[y*dst.Stride:]
		v := y % n
		for x := range w * n {
			x0 := x / n
			x1 := min(x0+1, w-1)
			u := x % n
			above, below := int(a[x0])*(n-u)+int(a[x1])*u, int(b[x0])*(n-u)+int(b[x1])*u
			row[x] = uint8((above*(n-v) + below*v) / (n * n))
		}
	}
	return dst
}
