package main

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
)

const managementConfig = `owner_id="1"
database="unused.sqlite"
enforce_residency=true
[workflows]
moderation=true
[[guilds]]
id="10"
link_group="peers"
management_guild_id="11"
trusted_roles=["20"]
remove_roles=["21"]
[[guilds]]
id="11"
link_group="peers"
log_channels=["30"]
vote_channel="31"
[[guilds]]
id="12"
`

// Only the source can manage roles; only the host can post evidence.
func managementRead(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	switch r.Method + " " + r.URL.Path {
	case "GET /guilds/10":
		fmt.Fprintf(w, `{"id":"10","owner_id":"1","roles":[{"id":"10"},{"id":"20"},{"id":"21","position":1},{"id":"22","position":2,"permissions":"%d"}]}`, discord.PermissionManageRoles)
	case "GET /guilds/10/members/99":
		fmt.Fprint(w, `{"user":{"id":"99","bot":true},"roles":["22"]}`)
	case "GET /guilds/11":
		perms := discord.PermissionViewChannel | discord.PermissionReadMessageHistory | discord.PermissionEmbedLinks | discord.PermissionAttachFiles | discord.PermissionSendMessages
		fmt.Fprintf(w, `{"id":"11","owner_id":"1","roles":[{"id":"11","permissions":"%d"}]}`, perms)
	case "GET /guilds/12":
		fmt.Fprint(w, `{"id":"12","owner_id":"1","roles":[{"id":"12"}]}`)
	case "GET /guilds/11/members/99", "GET /guilds/12/members/99":
		fmt.Fprint(w, `{"user":{"id":"99","bot":true},"roles":[]}`)
	case "GET /channels/30", "GET /channels/31":
		fmt.Fprintf(w, `{"id":"%s","type":0,"guild_id":"11"}`, filepath.Base(r.URL.Path))
	default:
		t.Error("unexpected request", r.Method, r.URL.Path)
		w.WriteHeader(403)
	}
}

func TestPermissionCheckManagement(t *testing.T) {
	path := writeConfig(t, managementConfig)
	for _, blocked := range []string{"", "/guilds/10/members/99", "/channels/30", "/channels/31"} {
		t.Run("blocked"+blocked, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == blocked {
					w.WriteHeader(403)
					return
				}
				managementRead(t, w, r)
			}))
			defer server.Close()
			synthetic := base64.RawStdEncoding.EncodeToString([]byte("99")) + "." + rand.Text()
			err := permissionCheck(t.Context(), path, synthetic, bot.WithRestClientConfigOpts(rest.WithURL(server.URL)))
			if (err == nil) != (blocked == "") {
				t.Fatal(blocked, err)
			}
		})
	}
}

func TestPermissionCheckOnlyReads(t *testing.T) {
	path := writeConfig(t, `owner_id="1"
 database="unused.sqlite"
 enforce_residency=true
 [workflows]
 broadcast=true
 moderation=true
 [[guilds]]
 id="10"
 trusted_roles=["20"]
 remove_roles=["21"]
 log_channels=["30"]
 vote_channel="31"
 `)
	var attempts atomic.Int64
	var bad atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("permission check tried %s", r.Method)
			w.WriteHeader(405)
			return
		}
		attempts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/guilds/10":
			perm := discord.PermissionManageRoles | discord.PermissionViewChannel | discord.PermissionReadMessageHistory | discord.PermissionEmbedLinks | discord.PermissionAttachFiles | discord.PermissionSendMessages | discord.PermissionSendMessagesInThreads
			if bad.Load() {
				perm &^= discord.PermissionManageRoles
			}
			fmt.Fprintf(w, `{"id":"10","owner_id":"1","roles":[{"id":"10","permissions":"0"},{"id":"20","position":1},{"id":"21","position":2},{"id":"22","position":4,"permissions":"%d"}]}`, perm)
		case "/guilds/10/members/99":
			fmt.Fprint(w, `{"user":{"id":"99","bot":true},"roles":["22"]}`)
		case "/channels/30":
			fmt.Fprint(w, `{"id":"30","type":0,"guild_id":"10"}`)
		case "/channels/31":
			fmt.Fprint(w, `{"id":"31","type":12,"guild_id":"10","parent_id":"30"}`)
		case "/channels/31/thread-members/99":
			fmt.Fprint(w, `{"id":"31","user_id":"99"}`)
		default:
			t.Error("unexpected endpoint", r.URL.Path)
			w.WriteHeader(403)
		}
	}))
	defer server.Close()
	synthetic := base64.RawStdEncoding.EncodeToString([]byte("99")) + "." + rand.Text()
	check := func() error {
		return permissionCheck(t.Context(), path, synthetic, bot.WithRestClientConfigOpts(rest.WithURL(server.URL)))
	}
	if err := check(); err != nil {
		t.Fatal(err)
	}
	bad.Store(true)
	if err := check(); err == nil {
		t.Fatal("missing role permission accepted")
	}
	if attempts.Load() != 12 {
		t.Fatal("unexpected requests", attempts.Load())
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "unused.sqlite")); !os.IsNotExist(err) {
		t.Fatal("opened the data file")
	}
}
