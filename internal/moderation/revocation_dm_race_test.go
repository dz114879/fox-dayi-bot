package moderation

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"fox-dayi-bot/internal/community"
)

func longDirectBody(t *testing.T, f *fixture) {
	t.Helper()
	body := strings.Repeat("文", 4000)
	_, err := f.DB.Exec(`UPDATE notice_settings SET document=json_set(document,'$.Essays[0].Body',?)`, body)
	must(t, err)
}

// Revocation commits while the first part of a long DM is in flight. The stale
// drain must accept that the remaining parts were already fenced, without
// alerts or errors, and without sending any later part.
func TestRevocationDuringMultiPartDMStopsStaleDrain(t *testing.T) {
	f := setup(t)
	longDirectBody(t, f)
	ctx, cancel := context.WithTimeout(f.ctx, 3*time.Second)
	defer cancel()
	revoked := make(chan error, 1)
	f.d.OnSend = func(d community.Delivery) community.Receipt {
		if d.Kind != "dm" {
			return good(d)
		}
		go func() {
			_, err := f.RevokeIfLatest(ctx, owner, 44, d.CaseID, nil)
			revoked <- err
		}()
		// Revocation commits before joining this case's in-flight drain.
		for {
			var phase string
			must(t, f.DB.QueryRowContext(ctx, "SELECT phase FROM cases WHERE id=?", d.CaseID).Scan(&phase))
			if phase == "revoked" {
				break
			}
			runtime.Gosched()
		}
		return good(d)
	}
	r, err := f.Start(ctx, req("concurrent-dm-revoke", 44))
	must(t, err)
	select {
	case err := <-revoked:
		must(t, err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	check(t, r.Phase == "revoked" && !r.Effective && r.Count == 0, r)
	check(t, f.alerts.Load() == 0, "spurious alerts", f.alerts.Load())
	check(t, len(f.sent("dm")) == 1, f.d.Sent)
	for _, kind := range []string{"dm_0002", "dm_0003", "dm_0004", "public", "vote"} {
		check(t, len(f.sent(kind)) == 0, kind, f.d.Sent)
	}
	check(t, len(f.sent("reverse_1_revoked")) == 2, f.d.Sent)
	check(t, f.count("SELECT count(*) FROM deliveries WHERE kind='dm_0002' AND state='skipped' AND detail='已开始撤销'") == 1, "second part not fenced")
	f.restart()
	must(t, f.ResumePending(f.ctx))
	check(t, f.alerts.Load() == 0 && len(f.sent("dm")) == 1 && len(f.sent("dm_0002")) == 0 && len(f.sent("public")) == 0, "recovery replayed or alerted", f.d.Sent)
}

// A storage failure while fencing a stopped DM must still surface as an error
// and alert; accepting an already-skipped row must not hide real failures.
func TestStaleSkipFailureIsNotIgnored(t *testing.T) {
	f := setup(t)
	longDirectBody(t, f)
	f.d.OnSend = func(d community.Delivery) community.Receipt {
		if d.Kind == "dm_0002" {
			return community.Receipt{Outcome: community.Failed}
		}
		return good(d)
	}
	f.sql(`CREATE TEMP TRIGGER stop_skip BEFORE UPDATE OF state ON deliveries
		WHEN OLD.kind='dm_0003' AND NEW.state='skipped' BEGIN SELECT RAISE(ABORT,'skip interrupted'); END`)
	ctx, cancel := context.WithTimeout(f.ctx, 3*time.Second)
	defer cancel()
	r, err := f.Start(ctx, req("skip-failure", 44))
	check(t, err != nil && strings.Contains(err.Error(), "skip interrupted"), err)
	check(t, r.Phase == "active" && len(f.sent("dm")) == 1 && len(f.sent("dm_0002")) == 1 && len(f.sent("dm_0003")) == 0, r, f.d.Sent)
	check(t, f.alerts.Load() >= 2, "failure alert missing", f.alerts.Load())
}
