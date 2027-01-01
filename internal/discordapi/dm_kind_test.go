package discordapi

import (
	"net/http"
	"strings"
	"testing"

	"fox-dayi-bot/internal/community"
)

func TestDirectRejectsInvalidPartsBeforeOpeningChannel(t *testing.T) {
	calls := 0
	w := mockWriter(t, func(r *http.Request) (*http.Response, error) {
		calls++
		t.Fatalf("unexpected request %s", r.URL.Path)
		return nil, nil
	})
	for _, text := range []string{"\n \t", strings.Repeat("文", 2001)} {
		r := w.Deliver(t.Context(), community.Delivery{Kind: "dm_0002", Guild: 10, User: 22, Text: text})
		if r.Outcome != community.Failed || calls != 0 {
			t.Fatal(r, calls)
		}
	}
	for _, kind := range []string{"dm_0000", "dm_0001", "dm_1", "dm_2", "dm_00002", "dm_x", "dm_0002x"} {
		r := w.Deliver(t.Context(), community.Delivery{Kind: kind, Guild: 10, User: 22, Text: "测试"})
		if r.Outcome != community.Failed || calls != 0 {
			t.Fatal(kind, r, calls)
		}
	}
}
