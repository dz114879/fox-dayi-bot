package broadcast

import (
	"testing"
	"time"

	"fox-dayi-bot/internal/community"
)

func TestReleaseChangeWhileSending(t *testing.T) {
	for _, op := range []string{"pause", "cancel", "edit"} {
		t.Run(op, func(t *testing.T) {
			f := setup(t)
			ctx := t.Context()
			s := Spec{Targets: []ID{100, 101}, Body: "before", Period: time.Minute}
			j, err := f.Create(ctx, owner, s)
			if err != nil {
				t.Fatal(err)
			}
			f.d.OnSend = func(d community.Delivery) community.Receipt {
				if d.Channel == 100 {
					current, err := f.Get(ctx, owner, j.ID)
					if err != nil {
						t.Fatal(err)
					}
					s.Body = "after"
					if err := f.Change(ctx, owner, j.ID, current.Revision, op, s); err != nil {
						t.Fatal(err)
					}
				}
				return community.Receipt{Outcome: community.Done, ID: 900 + d.Channel}
			}
			f.now = j.At
			if err := f.fire(t); err != nil {
				t.Fatal(err)
			}
			rows, _, err := f.Records(ctx, owner, j.ID, 0)
			if err != nil || len(f.d.Sent) != 1 || len(rows) != 2 || rows[0].Outcome != community.Done ||
				rows[1].Outcome != community.Skipped || rows[1].Remote != 0 || f.alerts != 0 {
				t.Fatalf("sent=%d records=%+v alerts=%d err=%v", len(f.d.Sent), rows, f.alerts, err)
			}
		})
	}
}

func TestReleaseRevokeWhileSending(t *testing.T) {
	for _, actor := range []Principal{trusted, owner} {
		t.Run(actor.User.String(), func(t *testing.T) {
			f := setup(t)
			ctx := t.Context()
			for _, ch := range []ID{100, 101} {
				if err := f.Allow(ctx, owner, ch, true); err != nil {
					t.Fatal(err)
				}
			}
			f.d.OnSend = func(d community.Delivery) community.Receipt {
				if d.Channel == 100 {
					if err := f.Allow(ctx, owner, 101, false); err != nil {
						t.Fatal(err)
					}
				}
				return community.Receipt{Outcome: community.Done, ID: 900 + d.Channel}
			}
			j, err := f.Create(ctx, actor, Spec{Targets: []ID{100, 101}, Body: "test", Period: 10 * time.Minute, First: true})
			if err != nil {
				t.Fatal(err)
			}
			want := community.Skipped
			if actor.User == owner.User {
				want = community.Done
			}
			rows, _, err := f.Records(ctx, actor, j.ID, 0)
			if err != nil || len(rows) != 2 || rows[0].Outcome != community.Done || rows[1].Outcome != want {
				t.Fatalf("expected %s for second target, records=%+v err=%v", want, rows, err)
			}
		})
	}
}
