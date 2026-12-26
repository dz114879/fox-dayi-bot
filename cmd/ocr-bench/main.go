// Command ocr-bench compares whole normalized hosts, never characters or
// substring matches. Its output contains counts and row numbers only.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"fox-dayi-bot/internal/catalog"
	"fox-dayi-bot/internal/ocr"
)

type sample struct {
	File, Group string
	Expected    []string
}
type totals struct {
	Rows, Hosts, Correct, Missed, Wrong, Failed, Timeouts, Exact int
	PeakKiB, MaxMS, TotalMS                                      int64
}

func main() {
	manifest := flag.String("manifest", "manifest.json", "local sample manifest")
	times := flag.Int("repeat", 1, "number of complete passes")
	exe := flag.String("executable", "tesseract", "Tesseract binary")
	scale := flag.Int("scale", 1, "image enlargement, 1 to 4")
	flag.Parse()
	if err := bench(*manifest, *exe, *times, *scale); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func bench(manifest, exe string, times, scale int) error {
	if times < 1 || times > 100 {
		return fmt.Errorf("repeat 范围为 1～100")
	}
	raw, err := os.ReadFile(manifest)
	var list []sample
	if err != nil || json.Unmarshal(raw, &list) != nil || len(list) == 0 {
		return fmt.Errorf("请检查样本清单")
	}
	if scale < 1 || scale > 4 {
		return fmt.Errorf("scale 范围为 1～4")
	}
	run := ocr.Scaled(exe, scale)
	for pass := 1; pass <= times; pass++ {
		summary := map[string]*totals{}
		for i, s := range list {
			if !filepath.IsLocal(s.File) || !slices.Contains([]string{"clear", "small", "blank"}, s.Group) {
				return fmt.Errorf("第 %d 项类别或路径错误", i+1)
			}
			expected := map[string]bool{}
			for _, h := range s.Expected {
				k, err := catalog.Normalize(h)
				if err != nil || k != h || expected[k] {
					return fmt.Errorf("第 %d 项预期主机错误", i+1)
				}
				expected[k] = true
			}
			f, err := os.Open(filepath.Join(filepath.Dir(manifest), s.File))
			if err != nil {
				return fmt.Errorf("第 %d 项文件无法打开", i+1)
			}
			data, err := io.ReadAll(io.LimitReader(f, ocr.MaxBytes+1))
			f.Close()
			if err != nil {
				return fmt.Errorf("第 %d 项文件无法读取", i+1)
			}
			ctx, cancel := context.WithTimeout(context.Background(), ocr.Timeout)
			r, err := run(ctx, data)
			cancel()
			if summary[s.Group] == nil {
				summary[s.Group] = &totals{}
			}
			t := summary[s.Group]
			t.Rows++
			t.Hosts += len(expected)
			t.TotalMS += r.Elapsed.Milliseconds()
			t.MaxMS = max(t.MaxMS, r.Elapsed.Milliseconds())
			t.PeakKiB = max(t.PeakKiB, r.PeakKiB)
			wrong := 0
			if err != nil {
				t.Failed++
				if err == ocr.ErrTimeout {
					t.Timeouts++
				}
			} else {
				for _, hit := range catalog.Extract([]catalog.Source{{Label: "image", Text: r.Text}}) {
					if expected[hit.Host] {
						delete(expected, hit.Host)
						t.Correct++
					} else {
						wrong++
					}
				}
			}
			t.Wrong += wrong
			t.Missed += len(expected)
			if len(expected) == 0 && wrong == 0 && err == nil {
				t.Exact++
			}
			fmt.Printf("pass=%d row=%d ms=%d peakKiB=%d missed=%d wrong=%d failed=%t\n", pass, i+1, r.Elapsed.Milliseconds(), r.PeakKiB, len(expected), wrong, err != nil)
		}
		if err := json.NewEncoder(os.Stdout).Encode(summary); err != nil {
			return err
		}
	}
	return nil
}
