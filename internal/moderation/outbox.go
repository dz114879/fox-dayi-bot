package moderation

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Queue in the transaction that decides the case state. Stored targets are
// immutable: a changed configuration can narrow the set but never add targets.
func (e *Engine) queue(ctx context.Context, tx *sql.Tx, id int64, kind string, target ID) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO deliveries(scope,kind,target,state,updated_ms)
 VALUES(?,?,?,'queued',?) ON CONFLICT DO NOTHING`, scope(id), kind, target.String(), e.Now().UnixMilli())
	return err
}

func (e *Engine) queueLogs(ctx context.Context, tx *sql.Tx, c Case, kinds ...string) error {
	for _, ch := range c.Management(e.Config).Logs {
		for _, kind := range kinds {
			if err := e.queue(ctx, tx, c.ID, kind, ch); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) queueCards(ctx context.Context, tx *sql.Tx, id int64, stage string) error {
	kind := "edit_card_" + stage
	if stage == "clear" {
		kind = "clear_card"
		if _, err := tx.ExecContext(ctx, `INSERT INTO deliveries(scope,kind,target,state,updated_ms)
  SELECT ?,'clear_snapshot',channel,'queued',? FROM evidence WHERE case_id=? AND snapshot<>'0'
  ON CONFLICT DO NOTHING`, scope(id), e.Now().UnixMilli(), id); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO deliveries(scope,kind,target,state,updated_ms)
 SELECT ?,?,channel,'queued',? FROM evidence WHERE case_id=? AND card<>'0'
 ON CONFLICT DO NOTHING`, scope(id), kind, e.Now().UnixMilli(), id)
	return err
}

func (e *Engine) queueResult(ctx context.Context, tx *sql.Tx, c Case, op string, resolved bool) error {
	if op == "restore" {
		return e.queueLogs(ctx, tx, c, fmt.Sprintf("reverse_%d_%s", c.Reversal, c.Phase))
	}
	if c.Mode == Appointment {
		if err := e.queueCards(ctx, tx, c.ID, c.Phase); err != nil {
			return err
		}
		if err := e.queue(ctx, tx, c.ID, "receipt_"+c.Phase, c.Actor); err != nil {
			return err
		}
	} else if resolved {
		// A review payload may already be built, even before its intent is
		// committed. Reserve edits by original target, not by evidence link.
		if _, err := tx.ExecContext(ctx, `INSERT INTO deliveries(scope,kind,target,state,updated_ms)
 SELECT scope,?,target,'queued',? FROM deliveries WHERE scope=? AND kind='card'
 AND (state IN ('queued','intent') OR (state='done' AND remote_id<>'0'))
 ON CONFLICT DO NOTHING`, "edit_card_"+c.Phase, e.Now().UnixMilli(), scope(c.ID)); err != nil {
			return err
		}
	} else if err := e.queueLogs(ctx, tx, c, "snapshot", "card"); err != nil {
		return err
	}
	if c.Phase != "active" || !c.Effective {
		return nil
	}
	if err := e.queue(ctx, tx, c.ID, "dm", c.Source.Author); err != nil {
		return err
	}
	if err := e.queue(ctx, tx, c.ID, "public", c.Source.Channel); err != nil {
		return err
	}
	if ch := c.Management(e.Config).Vote; ch != 0 {
		return e.queue(ctx, tx, c.ID, "vote", ch)
	}
	return nil
}

// Independent, bounded writeback remains available after an interaction or
// scheduler context expires. This context is never used to repeat a role write.
func writeback(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
}

// Repair secondary references from acknowledged message IDs. No external
// operation is needed, even if the process stopped before the link was stored.
func repairLinks(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{
		`INSERT INTO votes(case_id,guild,channel,message,panel_id,state)
 SELECT c.id,coalesce(c.management_guild,c.guild),d.target,c.message,d.remote_id,'pending'
 FROM deliveries d JOIN cases c ON c.id=CAST(substr(d.scope,6) AS INTEGER) AND d.scope='case/'||c.id
 WHERE d.kind='vote' AND d.state='done' AND d.remote_id<>'0'
 AND NOT EXISTS(SELECT 1 FROM votes v WHERE v.case_id=c.id)`,
		`INSERT INTO evidence(case_id,channel,card,snapshot)
 SELECT c.id,d.target,coalesce(max(CASE WHEN d.kind='card' THEN d.remote_id END),'0'),
 coalesce(max(CASE WHEN d.kind='snapshot' THEN d.remote_id END),'0')
 FROM deliveries d JOIN cases c ON c.id=CAST(substr(d.scope,6) AS INTEGER) AND d.scope='case/'||c.id
 LEFT JOIN evidence e ON e.case_id=c.id AND e.channel=d.target
 WHERE d.kind IN ('card','snapshot') AND d.remote_id<>'0' AND d.state IN ('done','failed')
 AND (e.case_id IS NULL OR (d.kind='card' AND e.card='0') OR (d.kind='snapshot' AND e.snapshot='0'))
 GROUP BY c.id,d.target ON CONFLICT(case_id,channel) DO UPDATE SET
 card=CASE WHEN evidence.card='0' THEN excluded.card ELSE evidence.card END,
 snapshot=CASE WHEN evidence.snapshot='0' THEN excluded.snapshot ELSE evidence.snapshot END`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
