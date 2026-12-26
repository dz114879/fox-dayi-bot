package fox

import (
	"context"
	"fox-dayi-bot/internal/ocr"
	"github.com/disgoorg/disgo/discord"
	"strings"
	"testing"
)

func TestInspectionWithOCR(t *testing.T) {
	h := setup(t)
	files := []object{{"filename": "note.txt"}, {"filename": "1.png"}, {"filename": "2.jpg"}, {"filename": "3.png"}, {"filename": "4.png"}}
	expect(t, h.call(role, inspectMessage("401", object{"attachments": files})), "OCR 已关闭")
	delivered := 0
	h.app.ocr = ocr.New(2, func(_ context.Context, a discord.Attachment, n int) ([]byte, error) {
		delivered++
		return []byte(a.Filename), nil
	}, func(_ context.Context, b []byte) (ocr.Reading, error) {
		switch string(b) {
		case "2.jpg":
			return ocr.Reading{}, ocr.ErrFormat
		case "3.png":
			return ocr.Reading{Text: "https://example.org/path?hide=abc"}, nil
		}
		return ocr.Reading{Text: "part.example.net"}, nil
	})
	h.call(role, addRule("example.net"))
	data := inspectMessage("402", object{"content": "part.example.net", "attachments": files})
	r := h.call(role, data)
	for _, word := range []string{"前 3 张", "正文", "图片 1", "图片 2", "图片 3", "example.org", "合规", "未知"} {
		expect(t, r, word)
	}
	if strings.Count(r.Content, "part.example.net") != 1 || strings.Contains(r.Content, "hide=") || delivered != 3 {
		t.Fatal(r, delivered)
	}
	r = h.call(role, inspectMessage("403", object{"attachments": []object{{"filename": "2.jpg"}}}))
	if strings.Contains(r.Content, "未知") || strings.Contains(r.Content, "合规") {
		t.Fatal(r)
	}
	expect(t, r, "图片损坏")
}
