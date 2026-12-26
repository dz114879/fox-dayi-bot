package discordapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"github.com/disgoorg/disgo/rest"
)

func TestReadSourcePermissions(t *testing.T) {
	for _, test := range []struct {
		label   string
		denied  string
		private bool
		want    bool
	}{
		{"visible", "", false, true}, {"actor missing", "2", false, false}, {"bot missing", "99", false, false}, {"private actor absent", "2", true, false}, {"private bot absent", "99", true, false}, {"private both", "", true, true},
		{"missing parent", "parent", true, false},
	} {
		t.Run(test.label, func(t *testing.T) {
			var reads atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method != "GET" {
					t.Error("unexpected write")
				}
				switch r.URL.Path {
				case "/channels/10", "/channels/11":
					if test.private && r.URL.Path == "/channels/10" {
						if test.denied == "parent" {
							fmt.Fprint(w, `{"id":"10","type":12,"guild_id":"1"}`)
							return
						}
						fmt.Fprint(w, `{"id":"10","type":12,"guild_id":"1","parent_id":"11"}`)
						return
					}
					id := "10"
					if test.private {
						id = "11"
					}
					overwrite := "[]"
					if !test.private && test.denied != "" {
						overwrite = fmt.Sprintf(`[{"type":1,"id":"%s","deny":"65536","allow":"0"}]`, test.denied)
					}
					fmt.Fprintf(w, `{"id":"%s","type":0,"guild_id":"1","permission_overwrites":%s}`, id, overwrite)
				case "/guilds/1":
					fmt.Fprint(w, `{"id":"1","owner_id":"3","roles":[{"id":"1","permissions":"66560"}]}`)
				case "/guilds/1/members/2", "/guilds/1/members/99":
					fmt.Fprintf(w, `{"user":{"id":"%s"},"roles":[]}`, r.URL.Path[len("/guilds/1/members/"):])
				case "/channels/10/thread-members/2", "/channels/10/thread-members/99":
					user := r.URL.Path[len("/channels/10/thread-members/"):]
					if test.denied == user {
						w.WriteHeader(404)
						fmt.Fprint(w, `{"code":10007}`)
						return
					}
					fmt.Fprintf(w, `{"user_id":"%s","id":"10"}`, user)
				case "/channels/10/messages/77":
					reads.Add(1)
					fmt.Fprint(w, `{"id":"77","channel_id":"10","author":{"id":"44"}}`)
				default:
					t.Error("unknown path", r.URL.Path)
					w.WriteHeader(400)
				}
			}))
			defer srv.Close()
			api := rest.New(rest.NewClient("", rest.WithURL(srv.URL), rest.WithRateLimiterConfigOpts(rest.WithMaxRetries(0))))
			defer api.Close(context.Background())
			cfg := &config.Config{Owner: 2, Guilds: map[ID]config.Guild{1: {}}}
			m, err := community.ReadSource(t.Context(), cfg, Reader{API: api}, community.Principal{Guild: 1, User: 2}, 99, 1, 10, 77)
			if (err == nil) != test.want || test.want && m.Author != 44 || !test.want && reads.Load() != 0 {
				t.Fatal(err, m, reads.Load())
			}
		})
	}
}
