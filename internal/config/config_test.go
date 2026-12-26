package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/disgoorg/snowflake/v2"
)

const fixture = `owner_id="1"
database="data/fox.sqlite"
[[guilds]]
id="100"
trusted_users=["2"]
trusted_roles=["3"]
[[guilds]]
id="200"
`

func read(t *testing.T, content string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

func TestAuthorize(t *testing.T) {
	c, err := read(t, fixture)
	if err != nil {
		t.Fatal(err)
	}
	if c.Wiki.Limit != 5 || c.Wiki.BaseURL != DefaultWiki || !filepath.IsAbs(c.Database) {
		t.Fatal("defaults or relative path")
	}
	for _, tc := range []struct {
		g, u  snowflake.ID
		roles []snowflake.ID
		want  Tier
	}{
		{0, 1, nil, Denied}, {300, 1, nil, Denied}, {200, 1, nil, Owner}, {100, 2, nil, Trusted}, {200, 2, nil, User},
		{100, 9, []snowflake.ID{4, 3}, Trusted}, {200, 9, []snowflake.ID{3}, User}, {100, 9, nil, User}, {100, 0, nil, Denied},
	} {
		if got := c.Authorize(tc.g, tc.u, tc.roles); got != tc.want {
			t.Errorf("authorize %+v = %d", tc, got)
		}
	}
}

func TestInvalidConfig(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing configuration accepted")
	}
	for i, data := range []string{"", "?", "owner_id=\"1\"\ndatabase=\"a\"",
		strings.Replace(fixture, "\"1\"", "\"0\"", 1), strings.Replace(fixture, "\"200\"", "\"100\"", 1),
		strings.Replace(fixture, "\"3\"", "\"100\"", 1), strings.Replace(fixture, "\"3\"", "\"01\"", 1),
		strings.Replace(fixture, "\"2\"", "\"2\",\"2\"", 1),
		strings.Replace(fixture, "data/fox.sqlite", ":memory:", 1),
		fixture + "[wiki]\nlimit=0", fixture + "[wiki]\nlimit=51", fixture + "[wiki]\nbase_url=\"https://user@example.org/?a=private\"",
		fixture + "typo=\"private\"", fixture + "[wiki]\nlimit=\"private\""} {
		if _, err := read(t, data); err == nil || strings.Contains(err.Error(), "private") {
			t.Errorf("invalid case %d accepted or echoed value", i)
		}
	}
}

func TestLinkedRemovalNeedsOriginEvidence(t *testing.T) {
	const linked = `owner_id="1"
 database="db.sqlite"
 [workflows]
 moderation=true
 [[guilds]]
 id="20"
 link_group="peers"
 remove_roles=["27"]
 log_channels=["28"]
 [[guilds]]
 id="10"
 link_group="peers"
 `
	if _, err := read(t, linked); err == nil || !strings.Contains(err.Error(), "10") || !strings.Contains(err.Error(), "log_channels") {
		t.Fatal("unlogged linked removal accepted", err)
	}
	if _, err := read(t, linked+`log_channels=["11"]`); err != nil {
		t.Fatal(err)
	}
}

const delegated = `owner_id="1"
database="db.sqlite"
[workflows]
moderation=true
[[guilds]]
id="10"
link_group="peers"
management_guild_id="20"
remove_roles=["11"]
trusted_roles=["12"]
[[guilds]]
id="20"
link_group="peers"
log_channels=["21", "22"]
vote_channel="22"
trusted_roles=["23"]
`

func TestManagementOptIn(t *testing.T) {
	cfg, err := read(t, delegated+`[[guilds]]
id="30"
link_group="peers"
log_channels=["31"]`)
	if err != nil {
		t.Fatal(err)
	}
	if g := cfg.Guilds[10]; g.Management != 20 || len(g.Logs) != 0 || g.Vote != 0 || cfg.Authorize(10, 2, []snowflake.ID{23}) != User {
		t.Fatal("source inherited management settings", g)
	}
	for _, source := range []snowflake.ID{10, 20} {
		if id, g := cfg.Management(source); id != 20 || len(g.Logs) != 2 || g.Logs[0] != 21 || g.Vote != 22 || g.Roles[0] != 23 {
			t.Fatal(source, id, g)
		}
	}
	if id, g := cfg.Management(30); id != 30 || g.Logs[0] != 31 || g.Vote != 0 {
		t.Fatal("link group alone changed destination", id, g)
	}
	delete(cfg.Guilds, 20)
	for _, source := range []snowflake.ID{10, 20, 0} {
		if id, g := cfg.Management(source); id != 0 || g.Group != "" || len(g.Logs) != 0 || g.Vote != 0 {
			t.Fatal("missing guild failed open", source, id, g)
		}
	}
}

func TestInvalidManagement(t *testing.T) {
	const route = `management_guild_id="20"`
	const logs = `log_channels=["21", "22"]`
	// Explicit routes must be valid even in preview mode.
	preview := strings.Replace(delegated, "moderation=true", "moderation=false", 1)
	for _, tc := range []struct{ name, from, to string }{
		{"empty ID", route, `management_guild_id=""`},
		{"malformed ID", route, `management_guild_id="020"`},
		{"self", route, `management_guild_id="10"`},
		{"missing", route, `management_guild_id="30"`},
		{"different group", `link_group="peers"` + "\n" + route, `link_group="other"` + "\n" + route},
		{"empty group", `link_group="peers"`, ""},
		{"no host logs", logs, ""},
		{"source logs", route, route + "\n" + logs},
		{"source vote", route, route + "\n" + `vote_channel="12"`},
		{"cycle", logs + "\n" + `vote_channel="22"`, `management_guild_id="10"`},
		{"chain", logs, `management_guild_id="30"
[[guilds]]
id="30"
link_group="peers"
log_channels=["31"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := read(t, strings.ReplaceAll(preview, tc.from, tc.to)); err == nil || !strings.Contains(err.Error(), "management_guild_id") {
				t.Fatal("invalid management route", err)
			}
		})
	}
}

func TestWorkflowSwitchesDefaultToPreview(t *testing.T) {
	for _, m := range []Workflows{{}, {Broadcast: true}, {Moderation: true}, {true, true}} {
		text := fixture
		if m.Broadcast || m.Moderation {
			text += "\n[workflows]\n"
			if m.Broadcast {
				text += "broadcast=true\n"
			}
			if m.Moderation {
				text += "moderation=true\n"
			}
		}
		c, err := read(t, text)
		if err != nil || c.Workflows != m || c.Enforce {
			t.Fatal(m, err)
		}
	}
	if _, err := read(t, fixture+"\n[workflows]\nmoderation=\"true\""); err == nil {
		t.Fatal("string flag accepted")
	}
}
