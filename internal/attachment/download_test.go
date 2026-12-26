package attachment

import (
	"errors"
	"github.com/disgoorg/disgo/discord"
	"io"
	"net/http"
	"strings"
	"testing"
)

type round func(*http.Request) (*http.Response, error)

func (fn round) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }
func TestOnlyApprovedAttachment(t *testing.T) {
	var calls int
	status := 200
	get := New(round(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: status, Header: http.Header{"Location": []string{"https://example.invalid/"}}, Body: io.NopCloser(strings.NewReader("test"))}, nil
	}))
	base := "https://cdn.discordapp.com/attachments/123/789/"
	for _, url := range []string{"http://cdn.discordapp.com/attachments/123/789/file", "https://example.invalid/", "https://cdn.discordapp.com.example.org/attachments/123/789/a", "https://cdn.discordapp.com/attachments/123/788/file", base + "%2e%2e", base + "dir%2Fother"} {
		if _, err := get(t.Context(), discord.Attachment{ID: 789, URL: url}, 4); !errors.Is(err, ErrSource) {
			t.Fatal(err)
		}
	}
	a := discord.Attachment{ID: 789, URL: base + "a.png?ex=test"}
	if calls != 0 {
		t.Fatal(calls)
	}
	if _, err := get(t.Context(), a, 3); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	if b, err := get(t.Context(), a, 4); err != nil || string(b) != "test" {
		t.Fatal(err)
	}
	status = 302
	if _, err := get(t.Context(), a, 4); !errors.Is(err, ErrDownload) || calls != 3 {
		t.Fatal(err, calls)
	}
}
