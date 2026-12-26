// Package view keeps Discord text within the UTF-16 message budget.
package view

import (
	"strings"
	"unicode/utf16"
)

var markdownSafe = strings.NewReplacer("\\", "＼", "*", "＊", "_", "＿", "`", "｀", "|", "｜", "~", "～", "[", "［", "]", "］", "<", "＜", ">", "＞", "@", "＠")

// Text flattens an untrusted label into one safe line of Markdown.
func Text(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	s = markdownSafe.Replace(s)
	return Clip(s, limit)
}

func Units(s string) int {
	size := 0
	for _, r := range s {
		size += utf16.RuneLen(r)
	}
	return size
}

func Clip(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if Units(s) <= limit {
		return s
	}
	size := 0
	for i, r := range s {
		size += utf16.RuneLen(r)
		if size >= limit {
			return s[:i] + "…"
		}
	}
	return s
}

// Each block stays on one page. Repeat section labels after page breaks.
type Block struct{ Section, Body string }

func Pages(blocks []Block) []string {
	const budget = 1780 // leave room for title and page counter
	var pages []string
	var page strings.Builder
	section := ""
	for _, b := range blocks {
		title := Clip(b.Section, 100)
		body := Clip(b.Body, budget-110)
		label := ""
		if title != "" {
			label = "**" + title + "**\n"
		}
		add := body
		if section != title {
			add = label + body
		}
		if page.Len() > 0 && Units(page.String())+Units(add)+2 > budget {
			pages = append(pages, page.String())
			page.Reset()
			add = label + body
		}
		if page.Len() > 0 {
			page.WriteString("\n\n")
		}
		page.WriteString(add)
		section = title
	}
	if page.Len() != 0 {
		pages = append(pages, page.String())
	}
	return pages
}
