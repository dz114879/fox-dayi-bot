package moderation

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/schedule"
	"fox-dayi-bot/internal/storage"
)

// Order matters. A card refers to its confirmed snapshot. Templates use the
// settled action list. A vote panel is created only after the success notice.
func priority(k string) int {
	if strings.HasPrefix(k, "receipt_") {
		return 6
	}
	if _, ok := community.DMPart(k); ok {
		return 3
	}
	switch k {
	case "snapshot":
		return 0
	case "card":
		return 1
	case "public":
		return 4
	case "vote":
		return 5
	default:
		return 2
	}
}

// Only the same case is serialized. No database connection is held while
// waiting for a previous flush or for Discord.
func (e *Engine) flush(ctx context.Context, id int64) error {
	err := e.drain(ctx, id)
	if err != nil && e.WakeQueue != nil {
		e.WakeQueue()
	}
	return err
}

func (e *Engine) drain(ctx context.Context, id int64) error {
	done := make(chan struct{})
	for {
		prior, loaded := e.flushing.LoadOrStore(id, done)
		if !loaded {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-prior.(chan struct{}):
		}
	}
	defer func() { e.flushing.Delete(id); close(done) }()
	r, err := e.report(ctx, id)
	if err != nil {
		return err
	}
	if r.Phase == "review" {
		e.Alert("role_unknown", id)
	}
	if len(r.Management(e.Config).Logs) == 0 {
		e.Alert("log_missing", id)
	}
	slices.SortStableFunc(r.Deliveries, func(a, b community.Result) int { return priority(a.Kind) - priority(b.Kind) })
	var failures []error
	for _, item := range r.Deliveries {
		if item.Outcome != community.Queued {
			continue
		}
		if err = ctx.Err(); err != nil {
			return errors.Join(err, errors.Join(failures...))
		}
		// Resolve commits before joining this case's flush. Leave the rest
		// of a superseded batch for that flush (or recovery) to render.
		if r.Phase == "review" {
			var phase string
			if err = e.DB.QueryRowContext(ctx, "SELECT phase FROM cases WHERE id=?", id).Scan(&phase); err != nil {
				return errors.Join(err, errors.Join(failures...))
			}
			if phase != r.Phase {
				break
			}
		}
		if item.Kind == "card" && r.Mode != Appointment && r.Phase != "review" {
			// Retire a reserved edit before sending an original that already
			// contains the final result, even if we stop just after its ACK.
			for i, edit := range r.Deliveries {
				if edit.Target == item.Target && edit.Kind == "edit_card_"+r.Phase && edit.Outcome == community.Queued {
					if _, err = e.skip(ctx, id, edit, community.Skipped, "原卡片直接展示核实结果"); err != nil {
						return errors.Join(err, errors.Join(failures...))
					}
					r.Deliveries[i].Outcome = community.Skipped
				}
			}
		}
		if strings.HasPrefix(item.Kind, "receipt_") && len(failures) != 0 {
			// A prior intent may still be queued; resume the receipt after it.
			continue
		}
		if err = e.deliverOne(ctx, r, item); err != nil {
			e.Alert("delivery_interrupted", id)
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// skip resolves an unclaimed delivery without overwriting a concurrent
// outcome. It returns false when another transaction already skipped the row
// (for example revocation superseding a multi-part direct message).
func (e *Engine) skip(ctx context.Context, id int64, item community.Result, status community.Outcome, detail string) (bool, error) {
	err := storage.One(e.DB.ExecContext(ctx, `UPDATE deliveries SET state=?,detail=?,updated_ms=? WHERE scope=? AND kind=? AND target=? AND state='queued'`, status, detail, e.Now().UnixMilli(), scope(id), item.Kind, item.Target.String()))
	if !errors.Is(err, storage.ErrChanged) {
		return err == nil, err
	}
	current, readErr := e.journal().Record(ctx, scope(id), item.Kind, item.Target)
	if readErr != nil {
		return false, readErr
	}
	if current.Outcome == community.Skipped {
		return false, nil
	}
	return false, err
}

func (e *Engine) deliverOne(ctx context.Context, r Report, item community.Result) error {
	d, skip, err := e.payload(ctx, r, item)
	if err != nil && !errors.Is(err, storage.ErrChanged) {
		return err
	}
	if skip != "" {
		if stopped := ctx.Err(); stopped != nil {
			return stopped
		}
		status := community.Failed
		if errors.Is(err, storage.ErrChanged) {
			status = community.Skipped
		}
		applied, skipErr := e.skip(ctx, r.ID, item, status, skip)
		if skipErr != nil {
			return skipErr
		}
		if applied && status == community.Failed {
			e.Alert("delivery_unavailable", r.ID)
		}
		return nil
	}
	result, err := e.journal().SendQueued(ctx, scope(r.ID), item.Target, d)
	if err == nil && result.Reused {
		return nil
	}
	if result.Outcome != community.Done || err != nil {
		e.Alert("delivery_"+item.Kind+"_"+string(result.Outcome), r.ID)
	}
	if err != nil || result.Remote == 0 {
		return err
	}
	ch, remote := item.Target.String(), result.Remote.String()
	switch item.Kind {
	case "vote":
		if result.Outcome == community.Done {
			_, err = e.DB.ExecContext(ctx, `INSERT INTO votes(case_id,guild,channel,message,panel_id,state) VALUES(?,?,?,?,?,'pending') ON CONFLICT DO NOTHING`, r.ID, d.Guild.String(), ch, r.Source.ID.String(), remote)
		}
	case "snapshot", "card":
		card, snap := "0", "0"
		if item.Kind == "snapshot" {
			snap = remote
		} else {
			card = remote
		}
		_, err = e.DB.ExecContext(ctx, `INSERT INTO evidence(case_id,channel,card,snapshot) VALUES(?,?,?,?)
  ON CONFLICT(case_id,channel) DO UPDATE SET
  card=CASE WHEN excluded.card='0' THEN evidence.card ELSE excluded.card END,
  snapshot=CASE WHEN excluded.snapshot='0' THEN evidence.snapshot ELSE excluded.snapshot END`, r.ID, ch, card, snap)
	}
	return err
}

// ResumePending is called only after local recovery, when the worker is
// enabled and Discord is available. Never replay an intent, delete or role write.
func (e *Engine) ResumePending(ctx context.Context) error {
	return e.ResumeUntil(ctx, ctx)
}
func (e *Engine) ResumeUntil(admission, ctx context.Context) error {
	rows, err := e.DB.QueryContext(admission, `SELECT DISTINCT c.id FROM deliveries d JOIN cases c ON c.id=CAST(substr(d.scope,6) AS INTEGER)
 WHERE d.state='queued' AND d.scope='case/'||c.id AND c.phase NOT IN ('preparing','executing','reversing')`+schedule.ActiveGuild+"ORDER BY c.id", e.Guilds.JSON())
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	var issues []error
	for _, id := range ids {
		if admission.Err() != nil {
			return admission.Err()
		}
		work, cancel := context.WithTimeout(ctx, 90*time.Second)
		err = e.drain(work, id)
		cancel()
		if err != nil {
			e.Alert("recovery_pending", id)
			issues = append(issues, err)
		}
	}
	return errors.Join(errors.Join(issues...), e.resumeNotices(admission, ctx))
}
