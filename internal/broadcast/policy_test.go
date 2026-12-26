package broadcast

import (
	"testing"
	"time"

	"fox-dayi-bot/internal/community"
)

func TestRevocationStopsRemainingRound(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.d.Channels[102] = community.Channel{ID: 102, Guild: 10}
	targets := []ID{100, 101, 102}
	for _, ch := range targets {
		if err := f.Allow(ctx, owner, ch, true); err != nil {
			t.Fatal(err)
		}
	}
	j, err := f.Create(ctx, trusted, Spec{Body: "alert", Targets: targets, Period: 10 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	f.d.OnSend = func(d community.Delivery) community.Receipt {
		if d.Channel == 100 {
			if err := f.Allow(ctx, owner, 101, false); err != nil {
				t.Fatal(err)
			}
		}
		return community.Receipt{Outcome: community.Done, ID: 999}
	}
	f.now = j.At
	if err = f.fire(t); err != nil {
		t.Fatal(err)
	}
	if err = f.Allow(ctx, owner, 101, true); err != nil {
		t.Fatal(err)
	}
	f.restart(t)
	current, err := f.Get(ctx, owner, j.ID)
	if err != nil || current.Status != "paused" || len(f.d.Sent) != 1 || f.alerts == 0 {
		t.Fatalf("status=%s sent=%d alerts=%d err=%v", current.Status, len(f.d.Sent), f.alerts, err)
	}
}

func TestIntentFailureAndRestart(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	j, err := f.Create(ctx, owner, Spec{Body: "alert", Targets: []ID{100}, At: f.now.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.DB.Exec(`CREATE TEMP TRIGGER deny BEFORE UPDATE ON deliveries WHEN NEW.state='intent' BEGIN SELECT RAISE(ABORT,'blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err = f.NowOnce(ctx, owner, j.ID, j.Revision); err == nil || len(f.d.Sent) != 0 {
		t.Fatal(err, len(f.d.Sent))
	}
	f.restart(t)
	if _, err = f.DB.Exec(`INSERT INTO broadcast_runs(job,kind,tick_ms,started_ms,status,revision) VALUES(1,'manual',22,22,'sending',1); INSERT INTO deliveries(scope,kind,target,state,updated_ms) VALUES('run/2','broadcast','100','intent',22)`); err != nil {
		t.Fatal(err)
	}
	f.restart(t)
	f.restart(t)
	records, _, err := f.Records(ctx, owner, j.ID, 0)
	if err != nil || len(records) != 2 || records[0].Outcome != community.Unknown || records[1].Outcome != community.Skipped || len(f.d.Sent) != 0 {
		t.Fatal(records, err, len(f.d.Sent))
	}
}
