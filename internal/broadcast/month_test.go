package broadcast

import (
	"os"
	"testing"
	"time"
)

// A deterministic month, four two-hour outages, and deliberately late wakes.
// Use the actual on-disk database and reopen it after every outage.
func TestMonthOfBroadcasts(t *testing.T) {
	if os.Getenv("FOX_LONG_TEST") != "1" {
		t.Skip("enable with FOX_LONG_TEST=1")
	}
	f := setup(t)
	ctx := t.Context()
	start := f.now
	j, err := f.Create(ctx, owner, Spec{Body: "定时演练", Targets: []ID{100, 101}, Period: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	run, skipped, restarts := 0, 0, 0
	for h := 1; h <= 30*24; h++ {
		tick := start.Add(time.Duration(h) * time.Hour)
		f.now = tick.Add(time.Duration((23*h)%137) * time.Second)
		if h%168 == 167 || h%168 == 0 {
			skipped++
			if h%168 == 0 {
				restarts++
				f.restart(t)
			}
			continue
		}
		next, err := f.Next(ctx)
		if err != nil || !next.Equal(tick) {
			t.Fatal(h, next, err)
		}
		if err = f.fire(t); err != nil {
			t.Fatal(h, err)
		}
		run++
		if work, err := f.Claim(ctx, f.now); err != nil || work != nil {
			t.Fatal("duplicate tick", h, err)
		}
	}
	counts, err := f.Stats(ctx, owner, j.ID)
	if err != nil || counts.Done != run*2 || counts.Failed != 0 || counts.Unknown != 0 || len(f.d.Sent) != run*2 || run != 712 || f.alerts > 0 {
		t.Fatal(counts, run, skipped, err)
	}
	var unique, total int
	err = f.DB.QueryRowContext(ctx, "SELECT count(DISTINCT tick_ms),count(*) FROM broadcast_runs WHERE status='done'").Scan(&unique, &total)
	if err != nil || unique != run || total != run {
		t.Fatal(unique, total, err)
	}
	t.Logf("days=30 slots=720 due=%d skipped=%d restarts=%d confirmed=%d unique=%d", run, skipped, restarts, counts.Done, unique)
}
