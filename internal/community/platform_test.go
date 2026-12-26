package community_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/sim"
	"fox-dayi-bot/internal/storage"
)

type ID = community.ID

func TestReadSource(t *testing.T) {
	c := &config.Config{Owner: 1, Guilds: map[ID]config.Guild{10: {}, 11: {}}}
	p := community.Principal{Guild: 10, User: 1}
	d := sim.New()
	d.Channels[100] = community.Channel{ID: 100, Guild: 10, PrivateThread: true}
	d.Messages[sim.Pair{Guild: 100, User: 200}] = community.Message{ID: 200, Channel: 100, Guild: 10, Author: 4}
	both := community.Access{View: true, History: true, ThreadMember: true}
	d.Permissions[sim.Pair{Guild: 100, User: 99}] = both
	for _, perm := range []community.Access{{View: true, History: true}, {ThreadMember: true, History: true}, {ManageThreads: true}, {View: true}} {
		d.Permissions[sim.Pair{Guild: 100, User: 1}] = perm
		if _, err := community.ReadSource(t.Context(), c, d, p, 99, 10, 100, 200); err == nil {
			t.Fatal("accepted partial visibility")
		}
	}
	d.Permissions[sim.Pair{Guild: 100, User: 1}] = both
	if _, err := community.ReadSource(t.Context(), c, d, p, 99, 10, 100, 200); err != nil {
		t.Fatal(err)
	}
	if _, err := community.ReadSource(t.Context(), c, d, p, 99, 11, 100, 200); err == nil {
		t.Fatal("cross-guild")
	}
	d.Channels[100] = community.Channel{ID: 100, Guild: 10, Voice: true}
	if _, err := community.ReadSource(t.Context(), c, d, p, 99, 10, 100, 200); err == nil {
		t.Fatal("voice without connect")
	}
}

func TestDeliveryIntentAndRecovery(t *testing.T) {
	db, err := storage.Open(t.Context(), filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	d := sim.New()
	j := community.Journal{DB: db, Sender: d, Now: time.Now}
	var wg sync.WaitGroup
	send := func() {
		_, err := j.Send(t.Context(), "case/1", 2, community.Delivery{Kind: "dm"})
		if err != nil {
			t.Error(err)
		}
	}
	for range 20 {
		wg.Go(send)
	}
	wg.Wait()
	if len(d.Sent) != 1 {
		t.Fatal("duplicate delivery")
	}
	ctx, cancel := context.WithCancel(t.Context())
	d.OnSend = func(community.Delivery) community.Receipt {
		cancel()
		return community.Receipt{Outcome: community.Done, ID: 30}
	}
	r, err := j.Send(ctx, "case/2", 3, community.Delivery{Kind: "dm"})
	if err == nil || r.Outcome != community.Unknown {
		t.Fatal(r, err)
	}
	var notices int
	notify := func(kind string, id int64) {
		if kind != "delivery_unknown" || id != 2 {
			t.Fatal(kind, id)
		}
		notices++
	}
	if err := community.RecoverWorkers(t.Context(), db, true, false, notify); err != nil || notices != 0 {
		t.Fatal("broadcast-only recovery touched a moderation message", notices, err)
	}
	for range 2 {
		if err := community.RecoverWorkers(t.Context(), db, false, true, notify); err != nil || notices != 1 {
			t.Fatal("missing or repeated delivery alert", notices, err)
		}
	}
	r, err = j.Send(t.Context(), "case/2", 3, community.Delivery{Kind: "dm"})
	if err != nil || r.Outcome != community.Unknown || !r.Reused || len(d.Sent) != 2 {
		t.Fatal(r, err)
	}
	if _, err = db.Exec("DROP TABLE deliveries"); err != nil {
		t.Fatal(err)
	}
	if _, err = j.Send(t.Context(), "case/3", 3, community.Delivery{Kind: "dm"}); err == nil || len(d.Sent) != 2 {
		t.Fatal("uncommitted delivery")
	}
}
