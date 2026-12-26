package view

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTextAndClip(t *testing.T) {
	raw := "甲𐐀乙"
	if Units(raw) != 4 {
		t.Fatal("wrong UTF-16 length")
	}
	for i, want := range []string{"", "…", "甲…", "甲…", raw} {
		got := Clip(raw, i)
		if got != want || Units(got) > i || !utf8.ValidString(got) {
			t.Errorf("clip %d = %q", i, got)
		}
	}
	if got := Text("[标题](链接)\n @everyone", 100); strings.ContainsAny(got, "[]@\n") {
		t.Fatal(got)
	}
}

func TestPages(t *testing.T) {
	body := strings.Repeat("例", 700)
	pages := Pages([]Block{{"知识库", body}, {"知识库", body}, {"知识库", body}, {"教程", body}})
	if len(pages) != 2 {
		t.Fatal(len(pages))
	}
	for _, page := range pages {
		if Units(page) > 1780 || strings.Count(page, "**知识库**") != 1 {
			t.Error("bad section split")
		}
	}
	if !strings.Contains(pages[1], "**教程**") {
		t.Fatal("missing section")
	}
}
