package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/gorilla/websocket"

	"fox-dayi-bot/internal/catalog"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/fox"
	"fox-dayi-bot/internal/sim"
)

const testConfig = `owner_id = "1"
database = "db/fox.sqlite"
[[guilds]]
id = "10"`

func writeConfig(t *testing.T, s string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(s), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPreflight(t *testing.T) {
	start := func(context.Context, *config.Config, *catalog.Store, string) error {
		t.Fatal("unexpected attempt to contact Discord")
		return nil
	}
	valid := writeConfig(t, testConfig)
	for _, path := range []string{
		writeConfig(t, ""), writeConfig(t, "owner_id=\"1\"\ndatabase=\"test\""),
		writeConfig(t, strings.Replace(testConfig, "db/fox.sqlite", "config.toml", 1)),
		writeConfig(t, strings.Replace(testConfig, "db/fox.sqlite", ".", 1)),
		filepath.Join(t.TempDir(), "absent.toml"),
	} {
		if err := run(t.Context(), path, false, rand.Text(), start); err == nil {
			t.Fatal("bad settings accepted")
		}
	}
	if err := run(t.Context(), valid, false, "", start); err == nil {
		t.Fatal("missing environment variable")
	}
	for range 2 {
		if err := run(t.Context(), valid, true, "", start); err != nil {
			t.Fatal(err)
		}
	}
}

func TestShutdownTimeout(t *testing.T) {
	s := newService(&config.Config{})
	s.wg.Go(func() { <-s.ctx.Done() })
	if err := s.shutdown(time.Millisecond); err == nil {
		t.Fatal("timeout reported as success")
	}
	s.wg.Wait()
	if !s.stopping {
		t.Error("still accepting")
	}
}

// The fake Gateway and REST endpoints run on loopback. Exercise disgo's
// handshake, dispatch, registration, private callback and orderly shutdown.
func TestGateway(t *testing.T)                 { gatewayScenario(t, false, false) }
func TestGatewayScheduled(t *testing.T)        { gatewayScenario(t, true, false) }
func TestGatewayInvalidReference(t *testing.T) { gatewayScenario(t, true, true) }

func gatewayScenario(t *testing.T, scheduled, invalid bool) {
	sending, release := make(chan struct{}, 1), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	started := make(chan *websocket.Conn, 1)
	registered := make(chan string, 16)
	replies := make(chan string, 4)
	var upgrade websocket.Upgrader
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/gateway":
			fmt.Fprintf(w, `{"url":"ws://%s/ws"}`, r.Host)
		case r.URL.Path == "/ws":
			conn, err := upgrade.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			started <- conn
		case r.URL.Path == "/guilds/10" && r.Method == "GET":
			fmt.Fprint(w, `{"id":"10","owner_id":"1","roles":[{"id":"10","permissions":"0"},{"id":"22","position":1}]}`)
		case r.URL.Path == "/guilds/10/members/99" && r.Method == "GET":
			fmt.Fprint(w, `{"user":{"id":"99","bot":true},"roles":[]}`)
		case r.URL.Path == "/applications/99/guilds/10/commands" && r.Method == "POST":
			var cmd map[string]any
			if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil {
				t.Error(err)
				return
			}
			name, _ := cmd["name"].(string)
			registered <- name
			cmd["id"] = "99"
			cmd["guild_id"] = "10"
			cmd["application_id"] = "99"
			cmd["version"] = "1"
			json.NewEncoder(w).Encode(cmd)
		case scheduled && r.URL.Path == "/guilds/10/members/1" && r.Method == "GET":
			fmt.Fprint(w, `{"user":{"id":"1"},"roles":[]}`)
		case scheduled && r.URL.Path == "/channels/100" && r.Method == "GET":
			fmt.Fprint(w, `{"id":"100","type":0,"guild_id":"10"}`)
		case scheduled && r.URL.Path == "/channels/100/messages" && r.Method == "POST":
			sending <- struct{}{}
			select {
			case <-release:
				fmt.Fprint(w, `{"channel_id":"100","id":"321"}`)
			case <-r.Context().Done():
				t.Error("started job canceled before draining")
			case <-time.After(4 * time.Second):
				t.Error("shutdown failed to stop claim loop")
			}
		case strings.HasPrefix(r.URL.Path, "/interactions/") && strings.HasSuffix(r.URL.Path, "/callback"):
			var cb struct {
				Type int `json:"type"`
				Data struct {
					Content string `json:"content"`
					Flags   int    `json:"flags"`
				} `json:"data"`
			}
			if err := json.NewDecoder(r.Body).Decode(&cb); err != nil {
				t.Error(err)
				return
			}
			if cb.Data.Flags&64 != 0 || cb.Type != 4 {
				t.Error("ping must be public")
			}
			replies <- cb.Data.Content
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Error("unexpected endpoint or unauthorized guild")
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer server.Close()
	settings := testConfig + "\ntrusted_roles=[\"22\"]"
	if invalid {
		settings = testConfig + "\ntrusted_roles=[\"1234\"]"
	}
	if scheduled {
		settings += "\n[workflows]\nbroadcast=true\n"
	}
	path := writeConfig(t, settings)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	s := newService(cfg)
	// The SDK uses the first segment of a credential to obtain the application ID.
	synthetic := base64.RawStdEncoding.EncodeToString([]byte("99")) + "." + rand.Text()
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, path, false, synthetic, func(ctx context.Context, cfg *config.Config, db *catalog.Store, token string) error {
			if scheduled {
				if _, err := db.DB().Exec(`INSERT INTO broadcasts(guild,author,signature,targets,body,period_ms,due_ms,created_ms,status) VALUES('10','1','测试','["100"]','提醒',0,?,1,'active');
				INSERT INTO deliveries(scope,kind,target,state,updated_ms) VALUES ('case/77','dm','42','intent',1)`, time.Now().Add(time.Hour).UnixMilli()); err != nil {
					return err
				}
			}
			return s.serve(ctx, db, token, bot.WithRestClientConfigOpts(rest.WithURL(server.URL)), bot.WithGatewayConfigOpts(gateway.WithCompression(gateway.CompressionNone)))
		})
	}()
	var conn *websocket.Conn
	select {
	case conn = <-started:
	case err := <-done:
		t.Fatal("early exit", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer conn.Close()
	defer cancel()
	conn.SetReadDeadline(time.Now().Add(4 * time.Second))
	send := func(payload string) {
		t.Helper()
		if err := conn.WriteMessage(websocket.TextMessage, []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
	send(`{"op":10,"d":{"heartbeat_interval":45000}}`)
	var id struct {
		Op   int `json:"op"`
		Data struct {
			Intents int `json:"intents"`
		} `json:"d"`
	}
	if err := conn.ReadJSON(&id); err != nil {
		t.Fatal(err)
	}
	if id.Op != 2 || id.Data.Intents != int(gateway.IntentGuilds) {
		t.Fatal("unexpected gateway subscription")
	}
	send(`{"op":0,"t":"READY","s":1,"d":{"v":10,"user":{"id":"99","bot":true},"session_id":"test","guilds":[{"id":"10","unavailable":true},{"id":"20","unavailable":true}],"application":{"id":"99"}}}`)
	send(`{"op":0,"t":"GUILD_CREATE","s":2,"d":{"id":"20","name":"unlisted"}}`)
	send(`{"op":0,"t":"GUILD_CREATE","s":3,"d":{"id":"10","name":"listed"}}`)
	if invalid {
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "权限核对失败") ||
				s.tasks != nil || s.tasksStarted || len(registered) != 0 || len(sending) != 0 {
				t.Fatalf("invalid startup: err=%v tasks=%t registered=%d", err, s.tasksStarted, len(registered))
			}
		case <-ctx.Done():
			t.Fatal("invalid references must terminate startup")
		}
		return
	}
	for _, want := range fox.Commands() {
		select {
		case name := <-registered:
			if name != want.CommandName() {
				t.Fatal(name)
			}
		case <-ctx.Done():
			t.Fatal("missing command", want.CommandName())
		}
	}
	if scheduled {
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			s.mu.Lock()
			ready := s.guilds[10] != nil && s.guilds[10].active && s.tasksStarted
			s.mu.Unlock()
			if ready {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("service never ready")
			case <-tick.C:
			}
		}
	} else {
		s.wg.Wait()
	}
	send(`{"op":0,"t":"GUILD_CREATE","s":4,"d":{"id":"10","name":"listed"}}`)
	interaction := func(seq int, guild, user string) {
		send(fmt.Sprintf(`{"op":0,"t":"INTERACTION_CREATE","s":%d,"d":{"id":"%d","application_id":"99","version":1,"type":2,"token":"%s","guild_id":"%s","channel":{"id":"100","type":0,"guild_id":"%s"},"member":{"user":{"id":"%s"},"roles":[]},"data":{"name":"ping","id":"99","type":1,"guild_id":"%s"}}}`, seq, 300+seq, rand.Text(), guild, guild, user, guild))
	}
	interaction(5, "20", "1")
	interaction(6, "10", "1")
	select {
	case r := <-replies:
		if !strings.Contains(r, "Pong!") || strings.Contains(r, "Ready") {
			t.Fatal(r)
		}
	case <-ctx.Done():
		t.Fatal("no callback")
	}
	if scheduled {
		if s.tasks.Moderation != nil || s.tasks.Broadcast == nil {
			t.Fatal("wrong modules enabled")
		}
		bc := s.tasks.Broadcast
		if _, err = bc.DB.Exec("UPDATE broadcasts SET due_ms=?", time.Now().UnixMilli()); err != nil {
			t.Fatal(err)
		}
		bc.Wake()
		select {
		case <-sending:
		case <-ctx.Done():
			t.Fatal("worker never sent")
		}
		cancel()
		select {
		case <-s.claims.Done():
		case <-time.After(time.Second):
			t.Fatal("new jobs still accepted")
		}
		if s.ctx.Err() != nil {
			t.Fatal("active context ended early")
		}
		close(release)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("shutdown timed out")
	}
	if scheduled {
		store, err := catalog.OpenReadOnly(t.Context(), cfg.Database)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		var sent, untouched int
		err = store.DB().QueryRow(`SELECT (SELECT count(*) FROM deliveries WHERE kind='broadcast' AND state='done' AND remote_id='321'),(SELECT count(*) FROM deliveries WHERE scope='case/77' AND state='intent')`).Scan(&sent, &untouched)
		if err != nil || sent != 1 || untouched != 1 || len(sending) != 0 {
			t.Fatal("drain or scope error", err, sent, untouched)
		}
	}
	if len(registered) != 0 || len(replies) != 0 {
		t.Fatal("duplicate registration or extra reply")
	}
}

func TestDeferredGuildWork(t *testing.T) {
	ctx := t.Context()
	cfg, err := config.Load(writeConfig(t, testConfig+"\n[[guilds]]\nid=\"11\"\n[workflows]\nbroadcast=true\nmoderation=true"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := catalog.Open(ctx, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.DB().Exec(`INSERT INTO broadcasts(guild,author,signature,targets,body,period_ms,due_ms,created_ms,status)
 VALUES('10','1','s','["100"]','A',60000,1,1,'active'),('11','1','s','["101"]','B',60000,1,1,'active');
 INSERT INTO deliveries(scope,kind,target,state,updated_ms) VALUES ('run/1','broadcast','100','intent',1)`)
	if err != nil {
		t.Fatal(err)
	}
	s := newService(cfg)
	defer s.cancel()
	if err := sim.SeedNotices(ctx, db.DB()); err != nil {
		t.Fatal(err)
	}
	s.app = fox.New(cfg, db, nil, 99, nil)
	s.recoverTasks = sync.OnceValue(s.recoverWorkflows)
	list := []discord.UnavailableGuild{{ID: 10, Unavailable: true}, {ID: 11, Unavailable: true}}
	s.inventory(list)
	s.wg.Wait()
	if s.tasks == nil || s.tasksStarted {
		t.Fatal("expected local recovery only before the first active guild")
	}
	var recovered int
	if err := db.DB().QueryRow(`SELECT count(*) FROM deliveries WHERE state='unknown'`).Scan(&recovered); err != nil || recovered != 1 {
		t.Fatal("missing interrupted receipt", recovered, err)
	}
	_, err = db.DB().Exec(`UPDATE broadcasts SET due_ms=1;
 INSERT INTO cases(user_id,actor,guild,channel,message,mode,reason,reason_key,scopes,phase,created_ms,due_ms,updated_ms)
 VALUES('2','1','10','100','123','appointment','x','x','[]','waiting',1,1,1)`)
	if err != nil {
		t.Fatal(err)
	}
	bc, mod := s.tasks.Broadcast, s.tasks.Moderation
	now := time.Now()
	check := func(wantBC, wantMod bool) {
		t.Helper()
		b, err := bc.Claim(ctx, now)
		if err != nil || (b != nil) != wantBC {
			t.Fatal("broadcast", b != nil, err)
		}
		m, err := mod.Claim(ctx, now)
		if err != nil || (m != nil) != wantMod {
			t.Fatal("appointment", m != nil, err)
		}
	}
	check(false, false)
	s.guilds[11] = &guildState{active: true}
	check(true, false)
	s.leave(11)
	s.guilds[10] = &guildState{active: true}
	s.inventory(nil)
	check(false, false)
	s.inventory(list)
	s.wg.Wait()
	check(false, false)
	s.guilds[10] = &guildState{active: true}
	check(true, true)
	check(false, false)
	var runs int
	if err := db.DB().QueryRow(`SELECT count(*) FROM broadcast_runs WHERE status='claimed'`).Scan(&runs); err != nil || runs != 2 {
		t.Fatal("recovered a second time or duplicated a claim", runs, err)
	}
}

func TestDeadlinesDuringRegistration(t *testing.T) {
	ctx := t.Context()
	cfg, err := config.Load(writeConfig(t, testConfig+"\n[[guilds]]\nid=\"11\"\n[workflows]\nbroadcast=true\nmoderation=true"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := catalog.Open(ctx, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := newService(cfg)
	defer s.cancel()
	if err := sim.SeedNotices(ctx, db.DB()); err != nil {
		t.Fatal(err)
	}
	s.app = fox.New(cfg, db, nil, 99, nil)
	if err := s.recoverWorkflows(); err != nil {
		t.Fatal(err)
	}
	// While only guild 10 is registering, two whole minutes elapse.
	_, err = db.DB().Exec(`INSERT INTO broadcasts(guild,author,signature,targets,body,period_ms,due_ms,created_ms,status)
 VALUES('10','1','s','["100"]','once',0,1000,1,'active'),('10','1','s','["100"]','later',0,180000,1,'active'),
 ('10','1','s','["100"]','loop',60000,1000,1,'active'),('11','1','s','["101"]','other',0,1000,1,'active');
 INSERT INTO cases(user_id,actor,guild,channel,message,mode,reason,reason_key,scopes,phase,created_ms,due_ms,updated_ms)
 VALUES('2','1','10','100','123','appointment','x','x','[]','waiting',1,1000,1);
 INSERT INTO target_locks(user_id,case_id) VALUES('2',last_insert_rowid())`)
	if err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(121000)
	for range 2 {
		if err := s.skipMissed(ctx, 10, now); err != nil {
			t.Fatal(err)
		}
	}
	var ok bool
	err = db.DB().QueryRow(`SELECT
	 (SELECT status FROM broadcasts WHERE body='once')='ended' AND
	 (SELECT status FROM broadcasts WHERE body='other')='active' AND
	 (SELECT due_ms FROM broadcasts WHERE body='loop')=181000 AND
	 (SELECT due_ms FROM broadcasts WHERE body='later' AND status='active')=180000 AND
	 (SELECT phase FROM cases WHERE user_id='2')='expired' AND
	 NOT EXISTS(SELECT 1 FROM target_locks) AND NOT EXISTS(SELECT 1 FROM broadcast_runs)`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("invalid recovery of missed deadlines: %v", err)
	}
}

func TestShutdownDrainsAcceptedWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newService(&config.Config{})
		s.guilds[10] = &guildState{active: true}
		s.leave(10)
		if _, exists := s.guilds[10]; exists {
			t.Fatal("stale guild")
		}
		completed := false
		s.wg.Go(func() {
			time.Sleep(time.Second)
			if s.ctx.Err() != nil {
				t.Error("canceled too early")
			}
			completed = true
		})
		err := s.shutdown(12 * time.Second)
		if err != nil || !completed || !s.stopping || s.ctx.Err() == nil {
			t.Fatal("shutdown did not wait for accepted work")
		}
	})
}
