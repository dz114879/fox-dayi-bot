package moderation

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"fox-dayi-bot/internal/storage"
)

// guard also runs on cancellation and panic. Only the original claimant may
// reconcile its own unfinished stage, never a later reversal or another case.
func (e *Engine) guard(ctx context.Context, c Case) {
	wb, cancel := writeback(ctx)
	defer cancel()
	var phase string
	var rev int
	if err := e.DB.QueryRowContext(wb, "SELECT phase,reversal FROM cases WHERE id=?", c.ID).Scan(&phase, &rev); err != nil {
		e.Alert("recovery_failed", c.ID)
		return
	}
	if phase != c.Phase || rev != c.Reversal {
		return
	}
	err := storage.Write(wb, e.DB, func(tx *sql.Tx) error {
		current, err := load(wb, tx, c.ID)
		if err != nil {
			return err
		}
		if current.Phase != c.Phase || current.Reversal != c.Reversal {
			return storage.ErrChanged
		}
		return e.reconcile(wb, tx, current, e.Now())
	})
	if err != nil {
		e.Alert("recovery_failed", c.ID)
		return
	}
	e.Alert("recovered_"+c.Phase, c.ID)
	if e.WakeQueue != nil {
		e.WakeQueue()
	}
}

// The caller has exclusive ownership of the interrupted transition. Never
// infer a role write from a member's current roles, and never issue a retry.
func (e *Engine) reconcile(ctx context.Context, tx *sql.Tx, c Case, now time.Time) error {
	switch c.Phase {
	case "preparing", "waiting":
		phase := "canceled"
		_, configured := e.Config.Guilds[c.Source.Guild]
		if c.Phase == "waiting" && configured {
			phase = "expired"
		}
		if err := storage.One(tx.ExecContext(ctx, `UPDATE cases SET phase=?,updated_ms=? WHERE id=? AND phase=?`, phase, now.UnixMilli(), c.ID, c.Phase)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET state='skipped',detail='预约创建或等待已结束',updated_ms=?
   WHERE scope=? AND state='queued' AND kind IN('snapshot','card','edit_card_waiting')`, now.UnixMilli(), scope(c.ID)); err != nil {
			return err
		}
		if !configured {
			// Retain existing evidence without queuing work in a removed guild.
			if err := guildResult(ctx, tx, c.ID, "remove", c.Source.Guild, "触发服务器已移出授权范围，预约取消"); err != nil {
				return err
			}
		} else if err := e.queueCards(ctx, tx, c.ID, phase); err != nil {
			return err
		}
		return release(ctx, tx, c)
	case "executing", "reversing":
		if _, err := tx.ExecContext(ctx, `UPDATE role_actions SET state=CASE state WHEN 'intent' THEN 'unknown' ELSE 'interrupted' END,detail='操作中断'
   WHERE case_id=? AND state IN('planned','intent')`, c.ID); err != nil {
			return err
		}
		op := "remove"
		if c.Phase == "reversing" {
			op = "restore"
		} else {
			// Planning commits all guild results together. Before that commit
			// we know the declared scope, but no member's actual roles.
			var planned bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM case_results WHERE case_id=? AND op='remove')`, c.ID).Scan(&planned); err != nil {
				return err
			}
			if !planned {
				for _, s := range c.Scopes {
					if err := guildResult(ctx, tx, c.ID, op, s.Guild, "中断未执行"); err != nil {
						return err
					}
				}
			}
		}
		return e.settle(ctx, tx, c, op)
	}
	return storage.ErrChanged
}

// Expire only waiting appointments missed during this guild's downtime.
// Never replay recovery of another worker's executing or reversing case.
func (e *Engine) SkipMissed(ctx context.Context, guild ID, now time.Time) error {
	return storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		missed, err := cases(ctx, tx, `guild=? AND phase='waiting' AND due_ms<=?`, guild.String(), now.UnixMilli())
		if err != nil {
			return err
		}
		for _, c := range missed {
			if err := e.reconcile(ctx, tx, c, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// Recover runs locally before admission. A deletion decision is terminal even
// when no response survived. Trust a prior confirmed receipt if there is one.
func (e *Engine) Recover(ctx context.Context, now time.Time) error {
	var affected []Case
	var deletes []int64
	err := storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		if err := repairLinks(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, "SELECT case_id FROM votes WHERE state='deleting' ORDER BY case_id")
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			deletes = append(deletes, id)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return err
		}
		for _, id := range deletes {
			v, err := getVote(ctx, tx, id)
			if err != nil {
				return err
			}
			var s string
			err = tx.QueryRowContext(ctx, "SELECT state FROM deliveries WHERE scope=? AND kind='delete_original' AND target=?", scope(id), v.Message.String()).Scan(&s)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			state := "unknown"
			if s == "done" {
				state = "deleted"
			} else if s == "failed" {
				state = "failed"
			}
			if err = storage.One(tx.ExecContext(ctx, "UPDATE votes SET state=? WHERE case_id=? AND state='deleting'", state, id)); err != nil {
				return err
			}
			if err = e.queue(ctx, tx, id, "edit_vote", v.Channel); err != nil {
				return err
			}
		}
		pending, err := cases(ctx, tx, `phase IN('preparing','executing','reversing','waiting')`)
		if err != nil {
			return err
		}
		for _, c := range pending {
			// The gateway inventory can still be empty here. Only configuration
			// determines permanent removal, not a temporary disconnection.
			if _, ok := e.Config.Guilds[c.Source.Guild]; ok && c.Phase == "waiting" && c.DueMS > now.UnixMilli() {
				continue
			}
			affected = append(affected, c)
			if err = e.reconcile(ctx, tx, c, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, c := range affected {
		e.Alert("recovered_"+c.Phase, c.ID)
	}
	for _, id := range deletes {
		e.Alert("delete_recovered", id)
	}
	return nil
}
