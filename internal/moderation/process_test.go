package moderation

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/sim"
	"fox-dayi-bot/internal/storage"
)

// Exit without cleanup at an external request boundary. A fresh process must
// obtain the OS lock and recover using only committed rows in the same file.
func TestAbruptProcessRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cfg := &config.Config{Owner: 3, Guilds: map[ID]config.Guild{1: {Roles: []ID{99}, Remove: []ID{11, 12}, Logs: []ID{71}, Vote: 73}}}
	open := func(path string) (*Engine, *sim.Discord) {
		t.Helper()
		db, err := storage.Open(ctx, path)
		must(t, err)
		d := sim.New()
		d.Members[sim.Pair{Guild: 1, User: 44}] = community.Member{Present: true, Roles: []ID{11, 12}}
		for _, ch := range []ID{71, 73, 74} {
			d.Channels[ch] = community.Channel{ID: ch, Guild: 1}
		}
		must(t, sim.SeedNotices(ctx, db))
		e, err := New(db, cfg, d)
		must(t, err)
		return e, d
	}
	if stage := os.Getenv("FOX_CHILD_FAULT"); stage != "" {
		e, d := open(os.Getenv("FOX_CHILD_DATABASE"))
		d.OnChange = func(c community.Change) community.Outcome {
			if stage == "role" && c.Role == 12 {
				os.Exit(61)
			}
			return community.Done
		}
		d.OnSend = func(d community.Delivery) community.Receipt {
			if stage == "dm" && d.Kind == "dm" {
				os.Exit(62)
			}
			return good(d)
		}
		_, _ = e.Start(ctx, req("crash", 44))
		t.Fatal("child did not reach the failure point")
	}
	for _, scenario := range []struct {
		stage string
		exit  int
	}{{"role", 61}, {"dm", 62}} {
		path := filepath.Join(t.TempDir(), "process.sqlite")
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAbruptProcessRecovery$")
		cmd.Env = []string{"FOX_CHILD_FAULT=" + scenario.stage, "FOX_CHILD_DATABASE=" + path}
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != scenario.exit {
			t.Fatalf("wrong child exit: %v %s", err, out)
		}
		for attempt := range 2 {
			e, d := open(path)
			must(t, community.RecoverWorkers(ctx, e.DB, false, true, e.Alert))
			must(t, e.Recover(ctx, time.Now()))
			must(t, e.ResumePending(ctx))
			info, err := e.Inspect(ctx, owner, 1)
			must(t, err)
			check(t, info.Count == 1 && len(d.Changes) == 0 && len(info.Actions) == 2 && info.Actions[0].State == "done", info)
			if scenario.stage == "role" {
				check(t, info.Phase == "review" && info.Actions[1].State == "unknown" && info.Vote == nil, info)
			} else {
				missing, err := e.journal().Record(ctx, scope(1), "dm", 44)
				must(t, err)
				check(t, info.Phase == "active" && missing.Outcome == community.Unknown && info.Vote != nil, info)
			}
			for _, m := range d.Sent {
				if m.Kind == "dm" || attempt != 0 {
					t.Fatal("replayed", m.Kind)
				}
			}
			must(t, e.DB.Close())
		}
	}
}
