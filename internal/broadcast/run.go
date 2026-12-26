package broadcast

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/schedule"
	"fox-dayi-bot/internal/storage"
)

var _ schedule.Source = (*Engine)(nil)

func nextAfter(due time.Time, period time.Duration, now time.Time) time.Time {
	if due.After(now) {
		return due
	}
	return now.Add(period - now.Sub(due)%period)
}

func (e *Engine) Recover(ctx context.Context, now time.Time) error {
	return storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET state='skipped',detail='广播中断，跳过本轮',updated_ms=?
		 WHERE kind='broadcast' AND state='queued' AND scope LIKE 'run/%'`, now.UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE broadcast_runs SET status='interrupted' WHERE status IN ('claimed','sending')`); err != nil {
			return err
		}
		return skipMissed(ctx, tx, nil, now)
	})
}

// A guild may stay unavailable past a deadline after process-wide recovery.
// Advance just its timers, leaving all in-flight receipts alone.
func (e *Engine) SkipMissed(ctx context.Context, guild ID, now time.Time) error {
	return storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		return skipMissed(ctx, tx, guild.String(), now)
	})
}

func skipMissed(ctx context.Context, tx *sql.Tx, guild any, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `UPDATE broadcasts SET status='ended',revision=revision+1
		WHERE status='active' AND period_ms=0 AND due_ms<=?1 AND (?2 IS NULL OR guild=?2)`, now.UnixMilli(), guild); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE broadcasts SET due_ms=due_ms+(((?1-due_ms)/period_ms)+1)*period_ms,revision=revision+1
		WHERE status='active' AND period_ms>0 AND due_ms<=?1 AND (?2 IS NULL OR guild=?2)`, now.UnixMilli(), guild)
	return err
}

func (e *Engine) Next(ctx context.Context) (time.Time, error) {
	var due sql.NullInt64
	err := e.DB.QueryRowContext(ctx, "SELECT min(due_ms) FROM broadcasts WHERE status='active'"+schedule.ActiveGuild, e.Guilds.JSON()).Scan(&due)
	if err != nil || !due.Valid {
		return time.Time{}, err
	}
	return time.UnixMilli(due.Int64), nil
}

type execution struct {
	ID   int64
	job  Job
	kind string
}

func (e *Engine) claim(ctx context.Context, now time.Time, manualID int64, revision int64, kind string) (execution, error) {
	x := execution{kind: kind}
	err := storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		var err error
		if kind == "scheduled" {
			x.job, err = scan(tx.QueryRowContext(ctx, selectJob+"WHERE status='active'"+schedule.ActiveGuild+"AND due_ms<=?2 ORDER BY due_ms,id LIMIT 1", e.Guilds.JSON(), now.UnixMilli()))
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
		} else {
			x.job, err = scan(tx.QueryRowContext(ctx, selectJob+"WHERE status='active' AND id=? AND revision=?", manualID, revision))
			if errors.Is(err, sql.ErrNoRows) {
				return storage.ErrChanged
			}
		}
		if err != nil {
			return err
		}
		j := &x.job
		tick := now
		if kind == "scheduled" {
			tick = j.At
			if j.Period == 0 {
				j.Status = "ended"
			} else {
				j.At = nextAfter(j.At, j.Period, now)
			}
			if err = storage.One(tx.ExecContext(ctx, `UPDATE broadcasts SET status=?,due_ms=?,revision=revision+1
      WHERE id=? AND status='active' AND revision=?`, j.Status, j.At.UnixMilli(), j.ID, j.Revision)); err != nil {
				return err
			}
			j.Revision++
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO broadcast_runs(job,kind,tick_ms,started_ms,status,revision) VALUES(?,?,?,?,'claimed',?)`, j.ID, kind, tick.UnixMilli(), now.UnixMilli(), j.Revision)
		if err != nil {
			return err
		}
		x.ID, err = result.LastInsertId()
		return err
	})
	return x, err
}

func (e *Engine) Claim(ctx context.Context, now time.Time) (schedule.Work, error) {
	x, err := e.claim(ctx, now, 0, 0, "scheduled")
	if err != nil || x.ID == 0 {
		return nil, err
	}
	return func(ctx context.Context) error { _, err := e.execute(ctx, x); return err }, nil
}

func (e *Engine) NowOnce(ctx context.Context, p Principal, id, revision int64) ([]community.Result, error) {
	if _, err := e.Get(ctx, p, id); err != nil {
		return nil, err
	}
	return e.manual(ctx, id, revision, "manual")
}

func (e *Engine) manual(ctx context.Context, id, revision int64, kind string) ([]community.Result, error) {
	x, err := e.claim(ctx, e.Now(), id, revision, kind)
	if err != nil {
		return nil, err
	}
	return e.execute(ctx, x)
}

func (e *Engine) execute(ctx context.Context, x execution) ([]community.Result, error) {
	j := x.job
	outcome := "interrupted"
	if e.OnRun != nil {
		defer func() { e.OnRun(j.ID, x.kind, outcome) }()
	}
	scope := fmt.Sprintf("run/%d", x.ID)
	original, check := e.verify(ctx, j)
	// Recheck the entire allowlist while marking the run started. Changes to
	// unstarted jobs invalidate claimed work, including stale edit panels.
	err := storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		var rev int64
		var status string
		if err := tx.QueryRowContext(ctx, "SELECT revision,status FROM broadcasts WHERE id=?", j.ID).Scan(&rev, &status); err != nil {
			return err
		}
		if j.Revision != rev || j.Status != status {
			check = storage.ErrChanged
		}
		if check == nil {
			check = checkTargets(ctx, tx, original, original.Tier(e.Config), j.Targets)
		}
		next := "sending"
		if check != nil {
			next = "skipped"
		}
		if errors.Is(check, community.ErrDenied) {
			if err := storage.One(tx.ExecContext(ctx, "UPDATE broadcasts SET status='paused',revision=revision+1 WHERE id=? AND revision=?", j.ID, j.Revision)); err != nil {
				return err
			}
			next = "paused"
		}
		if err := storage.One(tx.ExecContext(ctx, "UPDATE broadcast_runs SET status=? WHERE id=? AND status='claimed'", next, x.ID)); err != nil {
			return err
		}
		if next == "sending" {
			for _, ch := range j.Targets {
				if _, err := tx.ExecContext(ctx, `INSERT INTO deliveries(scope,kind,target,state,updated_ms) VALUES(?,'broadcast',?,'queued',?)`, scope, ch.String(), e.Now().UnixMilli()); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if check != nil {
		outcome = "skipped"
		if errors.Is(check, community.ErrDenied) {
			outcome = "paused"
		}
		if !errors.Is(check, storage.ErrChanged) {
			e.Alert("broadcast-check", j.ID)
		}
		e.Wake()
		return nil, check
	}
	journal := community.Journal{DB: e.DB, Sender: e.Platform, Now: e.Now}
	completed := false
	defer func() {
		if completed {
			return
		}
		wb, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
		defer cancel()
		if err := storage.Write(wb, e.DB, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(wb, `UPDATE deliveries SET state=CASE state WHEN 'queued' THEN 'skipped' ELSE 'unknown' END,
			  detail='本轮中断',updated_ms=? WHERE scope=? AND state IN ('queued','intent')`, e.Now().UnixMilli(), scope); err != nil {
				return err
			}
			return storage.One(tx.ExecContext(wb, "UPDATE broadcast_runs SET status='interrupted' WHERE id=? AND status='sending'", x.ID))
		}); err != nil {
			e.Alert("broadcast-storage", j.ID)
		}
		e.Alert("broadcast-interrupted", j.ID)
	}()
	var results []community.Result
	final := "done"
	for _, ch := range j.Targets {
		r, err := journal.SendQueued(ctx, scope, ch, community.Delivery{Kind: "broadcast", Guild: j.Guild, Channel: ch, Text: j.Render()})
		results = append(results, r)
		if err != nil {
			e.Alert("broadcast-storage", j.ID)
			return results, err
		}
		if r.Outcome == community.Skipped {
			if final == "done" {
				final = "skipped"
			}
			continue
		}
		if r.Outcome != community.Done {
			final = "issues"
			e.Alert("broadcast-"+string(r.Outcome), j.ID)
		}
	}
	err = storage.One(e.DB.ExecContext(ctx, "UPDATE broadcast_runs SET status=? WHERE id=? AND status='sending'", final, x.ID))
	completed = err == nil
	if completed {
		outcome = final
	}
	return results, err
}

type Counts struct{ Done, Failed, Unknown int }

func (e *Engine) Stats(ctx context.Context, p Principal, id int64) (c Counts, err error) {
	if _, err = e.Get(ctx, p, id); err != nil {
		return
	}
	err = e.DB.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE d.state='done'),count(*) FILTER(WHERE d.state='failed'),
 count(*) FILTER(WHERE d.state IN ('intent','unknown')) FROM broadcast_runs r
 JOIN deliveries d ON d.scope='run/'||r.id WHERE r.job=? AND d.kind='broadcast'`, id).Scan(&c.Done, &c.Failed, &c.Unknown)
	return
}

type Record struct {
	Run, TickMS    int64
	Kind, Status   string
	Target, Remote ID
	Outcome        community.Outcome
	Recalled       bool
}

// Use the original run targets, never the current (possibly edited) job.
func (e *Engine) Records(ctx context.Context, p Principal, id, before int64) ([]Record, bool, error) {
	if before < 0 {
		return nil, false, community.ErrInvalid
	}
	if _, err := e.Get(ctx, p, id); err != nil {
		return nil, false, err
	}
	const limit = 10
	rows, err := e.DB.QueryContext(ctx, `SELECT r.id,r.tick_ms,r.kind,r.status,
 coalesce(d.target,'0'),coalesce(d.remote_id,'0'),coalesce(d.state,''),coalesce(d.detail='broadcast-recalled',0)
 FROM (SELECT id,tick_ms,kind,status FROM broadcast_runs WHERE job=? AND (?=0 OR id<?) ORDER BY id DESC LIMIT ?) r
 LEFT JOIN deliveries d ON d.scope='run/'||r.id AND d.kind='broadcast' ORDER BY r.id DESC,d.target`, id, before, before, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var list []Record
	var last int64
	count := 0
	for rows.Next() {
		var row Record
		if err = rows.Scan(&row.Run, &row.TickMS, &row.Kind, &row.Status, &row.Target, &row.Remote, &row.Outcome, &row.Recalled); err != nil {
			return nil, false, err
		}
		if row.Run != last {
			count++
			last = row.Run
		}
		if count > limit {
			return list, true, nil
		}
		list = append(list, row)
	}
	return list, false, rows.Err()
}
