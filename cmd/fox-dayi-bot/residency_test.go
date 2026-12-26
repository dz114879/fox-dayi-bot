package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/fox"
	"fox-dayi-bot/internal/ops"
)

func replyGuildCommands(t *testing.T, w http.ResponseWriter, r *http.Request, guild string) {
	t.Helper()
	var v []map[string]any
	if err := json.NewDecoder(r.Body).Decode(&v); err != nil || len(v) != len(fox.Commands()) {
		t.Error("guild commands")
	}
	for _, cmd := range v {
		cmd["id"] = "99"
		cmd["application_id"] = "99"
		cmd["guild_id"] = guild
		cmd["version"] = "1"
	}
	json.NewEncoder(w).Encode(v)
}

func TestResidencyAndCommands(t *testing.T) {
	var mu sync.Mutex
	counts := map[string]int{}
	var checked atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		mu.Lock()
		counts[key]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method != "GET" && !checked.Load() {
			t.Error("write before the last configured channel was checked", key)
		}
		switch key {
		case "GET /guilds/10":
			fmt.Fprint(w, `{"id":"10","owner_id":"1","roles":[{"id":"10","permissions":"0"},{"id":"22","position":4,"permissions":"8"}]}`)
		case "GET /guilds/10/members/99":
			fmt.Fprint(w, `{"user":{"id":"99","bot":true},"roles":["22"]}`)
		case "GET /channels/30":
			checked.Store(true)
			fmt.Fprint(w, `{"id":"30","type":0,"guild_id":"10"}`)
		case "DELETE /users/@me/guilds/20":
			w.WriteHeader(http.StatusNoContent)
		case "PUT /applications/99/commands":
			var v []any
			if err := json.NewDecoder(r.Body).Decode(&v); err != nil || v == nil || len(v) != 0 {
				t.Error("bad global cleanup")
			}
			w.Write([]byte("[]"))
		case "PUT /applications/99/guilds/10/commands":
			replyGuildCommands(t, w, r, "10")
		default:
			t.Error(key)
			w.WriteHeader(http.StatusExpectationFailed)
		}
	}))
	defer server.Close()
	api := rest.New(rest.NewClient("", rest.WithURL(server.URL), rest.WithRateLimiterConfigOpts(rest.WithMaxRetries(0))))
	defer api.Close(context.Background())
	s := newService(&config.Config{Enforce: true})
	s.appID = 99
	s.api = api
	var alerts []string
	s.alerts = ops.New(func(_ context.Context, s string) bool { alerts = append(alerts, s); return true })
	s.inventory([]discord.UnavailableGuild{})
	s.join(20)
	if s.globalSynced || len(s.guilds) != 0 {
		t.Fatal("empty config caused writes")
	}
	s.cfg.Guilds = map[snowflake.ID]config.Guild{10: {Vote: 30}, 11: {}, 12: {Vote: 31}}
	s.inventory(nil)
	if s.globalSynced {
		t.Fatal("inventory incomplete")
	}
	s.inventory([]discord.UnavailableGuild{{ID: 10, Unavailable: true}, {ID: 11, Unavailable: true}, {ID: 20, Unavailable: true}})
	s.join(20)
	s.join(10)
	s.join(20)
	s.join(10)
	s.wg.Wait()
	if err := s.shutdown(3 * time.Second); err != nil {
		t.Fatal(err)
	}
	s.alerts.Close(t.Context())
	mu.Lock()
	defer mu.Unlock()
	if len(counts) != 6 || counts["DELETE /users/@me/guilds/20"] != 1 || counts["PUT /applications/99/guilds/10/commands"] != 1 || !s.guilds[10].active || s.guilds[20].active {
		t.Fatal(counts)
	}
	joined := strings.Join(alerts, " ")
	if !strings.Contains(joined, "ID 12") || !strings.Contains(joined, "ID 20") || strings.Contains(joined, "ID 11") {
		t.Fatal(joined)
	}
}

func managementService(t *testing.T, handler http.HandlerFunc) *service {
	t.Helper()
	cfg, err := config.Load(writeConfig(t, managementConfig))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	s := newService(cfg)
	s.appID = 99
	s.api = rest.New(rest.NewClient("", rest.WithURL(server.URL), rest.WithRateLimiterConfigOpts(rest.WithMaxRetries(0))))
	t.Cleanup(func() {
		if err := s.shutdown(time.Second); err != nil {
			t.Error(err)
		}
		s.api.Close(context.Background())
	})
	return s
}

func TestManagementPreflightBlocksAllWrites(t *testing.T) {
	for _, failure := range []string{"missing host", "foreign vote", "missing log"} {
		t.Run(failure, func(t *testing.T) {
			s := managementService(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case failure == "foreign vote" && r.URL.Path == "/channels/31":
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, `{"id":"31","type":0,"guild_id":"10"}`)
				case failure == "missing log" && r.URL.Path == "/channels/30":
					w.WriteHeader(404)
				default:
					managementRead(t, w, r)
				}
			})
			s.recoverTasks = func() error { t.Error("recovery before host validation"); return nil }
			list := []discord.UnavailableGuild{{ID: 10}}
			if failure != "missing host" {
				list = append(list, discord.UnavailableGuild{ID: 11})
			}
			s.inventory(list)
			s.join(10)
			s.wg.Wait()
			if len(s.preflightErr) != 1 || !s.stopping || s.globalSynced || len(s.activeGuilds()) != 0 {
				t.Fatal("invalid management guild did not stop startup")
			}
		})
	}
}

func TestManagementAdmission(t *testing.T) {
	for _, scenario := range []string{"ready", "late joins", "leave during preflight"} {
		t.Run(scenario, func(t *testing.T) {
			var s *service
			var votes, registrations atomic.Int64
			s = managementService(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "PUT /applications/99/commands":
					fmt.Fprint(w, `[]`)
				case "PUT /applications/99/guilds/10/commands":
					if registrations.Add(1) > votes.Load() {
						t.Error("source registered before host channel check")
					}
					replyGuildCommands(t, w, r, "10")
				case "PUT /applications/99/guilds/11/commands":
					replyGuildCommands(t, w, r, "11")
				case "PUT /applications/99/guilds/12/commands":
					replyGuildCommands(t, w, r, "12")
				default:
					if r.URL.Path == "/channels/31" && votes.Add(1) == 1 && scenario == "leave during preflight" {
						s.leave(11)
					}
					managementRead(t, w, r)
				}
			})
			if scenario == "late joins" {
				s.inventory([]discord.UnavailableGuild{{ID: 12}})
				s.join(12)
				s.wg.Wait()
			} else {
				s.inventory([]discord.UnavailableGuild{{ID: 10}, {ID: 11}})
			}
			s.join(10)
			s.wg.Wait()
			if scenario == "ready" {
				if registrations.Load() != 1 || !s.guilds[10].active {
					t.Fatal("unrelated missing guild blocked startup")
				}
				s.leave(11)
			} else if registrations.Load() != 0 {
				t.Fatal("source registered without a host")
			}
			if s.guilds[10].active || scenario == "late joins" && !s.guilds[12].active {
				t.Fatal("incorrect admission while host absent", s.activeGuilds())
			}
			before := votes.Load()
			s.join(11)
			s.wg.Wait()
			if votes.Load() != before+1 || !s.guilds[10].active || !s.guilds[11].active {
				t.Fatal("host recheck did not release the source", s.activeGuilds())
			}
		})
	}
}

// An invalid reference in a second guild must also block registration in
// the first guild and departure from an unrelated unlisted guild.
func TestInvalidInventoryPreventsAllWrites(t *testing.T) {
	for _, tc := range []struct {
		name     string
		settings config.Guild
	}{
		{"trusted", config.Guild{Roles: []snowflake.ID{1234}}},
		{"missing", config.Guild{Remove: []snowflake.ID{1234}, Logs: []snowflake.ID{30}}},
		{"hierarchy", config.Guild{Remove: []snowflake.ID{23}, Logs: []snowflake.ID{30}}},
		{"foreign", config.Guild{Logs: []snowflake.ID{31}}},
		{"unreadable", config.Guild{Vote: 32}},
		{"temporary", config.Guild{Vote: 33}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads, writes atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					writes.Add(1)
					w.WriteHeader(403)
					return
				}
				reads.Add(1)
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/guilds/11":
					fmt.Fprint(w, `{"id":"11","owner_id":"1","roles":[{"id":"11","permissions":"0"},{"id":"22","position":4,"permissions":"8"},{"id":"23","position":5}]}`)
				case "/guilds/11/members/99":
					fmt.Fprint(w, `{"user":{"id":"99","bot":true},"roles":["22"]}`)
				case "/channels/30":
					fmt.Fprint(w, `{"id":"30","type":0,"guild_id":"11"}`)
				case "/channels/31":
					fmt.Fprint(w, `{"id":"31","type":0,"guild_id":"10"}`)
				case "/channels/32":
					w.WriteHeader(404)
				case "/channels/33":
					w.WriteHeader(503)
				default:
					t.Error(r.URL.Path)
					w.WriteHeader(403)
				}
			}))
			defer server.Close()
			s := newService(&config.Config{Enforce: true, Guilds: map[snowflake.ID]config.Guild{10: {}, 11: tc.settings}})
			s.appID = 99
			s.api = rest.New(rest.NewClient("", rest.WithURL(server.URL), rest.WithRateLimiterConfigOpts(rest.WithMaxRetries(0))))
			defer s.api.Close(context.Background())
			s.join(10) // no authoritative inventory yet
			s.inventory([]discord.UnavailableGuild{{ID: 10}, {ID: 11}, {ID: 20}})
			s.join(20)
			s.join(10)
			s.join(11)
			s.wg.Wait()
			if len(s.preflightErr) != 1 || !s.stopping || s.tasksStarted || s.globalSynced || reads.Load() == 0 || writes.Load() != 0 {
				t.Fatalf("invalid preflight: reads=%d writes=%d stopping=%t", reads.Load(), writes.Load(), s.stopping)
			}
			for _, g := range s.guilds {
				if g.active {
					t.Error("interactions enabled on failed startup")
				}
			}
			if err := s.shutdown(time.Second); err != nil {
				t.Fatal(err)
			}
		})
	}
}
