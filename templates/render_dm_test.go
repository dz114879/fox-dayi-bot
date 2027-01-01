package templates

import (
	"strings"
	"testing"
	"unicode/utf8"

	"fox-dayi-bot/internal/view"
)

func TestDirectNoBlankParts(t *testing.T) {
	for _, tc := range []struct {
		name, appeal string
		lossless     bool
	}{
		{"trailing newline", strings.Repeat("字", 2000) + "\n", true},
		{"surrogate pair", strings.Repeat("\U0001F98A", 1000) + "\n", true},
		{"CRLF", strings.Repeat("字", 1999) + "\r\n", true},
		{"long paragraph", strings.Repeat("字", 3999) + "\n", true},
		{"leading whitespace", strings.Repeat(" ", 2500) + "申诉", false},
		{"long gap", "开头" + strings.Repeat("\n", 3000) + "结尾", false},
		{"short", "前\n\n后", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := Snapshot{Reason: "模拟", Body: "教育正文", Verify: "验证指引", Appeal: tc.appeal}
			parts := s.Direct("影响", 1, 2, false)
			for i, p := range parts {
				if strings.TrimSpace(p) == "" || view.Units(p) > 2000 || !utf8.ValidString(p) {
					t.Fatalf("invalid part %d (%d units)", i+1, view.Units(p))
				}
			}
			joined := strings.Join(parts, "")
			want := s.Body + "\n\n" + s.Verify + "\n\n" + s.Appeal
			if !tc.lossless {
				joined = strings.Join(strings.Fields(joined), "")
				want = strings.Join(strings.Fields(want), "")
			}
			if !strings.HasSuffix(joined, want) || strings.Count(joined, "重新答题通知") != 1 {
				t.Fatal("missing or repeated content")
			}
			if tc.name == "short" && len(parts) != 1 {
				t.Fatalf("short message split into %d parts", len(parts))
			}
		})
	}
}
