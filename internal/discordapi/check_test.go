package discordapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"fox-dayi-bot/internal/config"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
)

func TestCheckGuildDelegatedRemoval(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /guilds/10":
			fmt.Fprintf(w, `{"id":"10","owner_id":"1","roles":[{"id":"10"},{"id":"20","position":1},{"id":"21","position":3},{"id":"22","position":2,"permissions":"%d"}]}`, discord.PermissionManageRoles)
		case "GET /guilds/10/members/99":
			fmt.Fprint(w, `{"user":{"id":"99","bot":true},"roles":["22"]}`)
		default:
			t.Error("source check crossed guild boundary", r.Method, r.URL.Path)
			w.WriteHeader(403)
		}
	}))
	defer server.Close()
	r := Reader{API: rest.New(rest.NewClient("", rest.WithURL(server.URL)))}
	defer r.API.Close(context.Background())
	for _, tc := range []struct {
		name                         string
		host, remove, trusted, issue ID
	}{
		{"delegated", 11, 20, 21, 0},
		{"local logs still required", 0, 20, 21, 10},
		{"local hierarchy", 11, 21, 20, 21},
		{"local trust", 11, 20, 23, 23},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := config.Guild{Group: "peers", Management: tc.host, Roles: []ID{tc.trusted}, Remove: []ID{tc.remove}}
			issues := r.CheckGuild(t.Context(), 10, 99, g)
			if tc.issue == 0 && len(issues) != 0 || tc.issue != 0 && (len(issues) != 1 || issues[0].Resource != tc.issue) {
				t.Fatal(issues)
			}
		})
	}
}
