package moderation

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/schedule"
	"fox-dayi-bot/internal/storage"
)

// Occupied is advisory. Start and Revoke still arbitrate in their write transactions.
func (e *Engine) Occupied(ctx context.Context, p Principal, user ID) (Case, error) {
	if p.Tier(e.Config) < config.Trusted {
		return Case{}, community.ErrDenied
	}
	c, err := scanCase(e.DB.QueryRowContext(ctx, "SELECT "+columns+" FROM cases WHERE id=(SELECT case_id FROM target_locks WHERE user_id=?)", user.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return Case{}, nil
	}
	return c, err
}
func (c Case) CanCancel(p Principal, cfg *config.Config) bool {
	tier := p.Tier(cfg)
	return c.Phase == "waiting" && (tier == config.Owner || tier == config.Trusted && c.Actor == p.User && c.Source.Guild == p.Guild)
}
func (e *Engine) book(ctx context.Context, c Case) error {
	if err := e.flush(ctx, c.ID); err != nil {
		return err
	}
	var complete bool
	err := e.DB.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM deliveries s JOIN deliveries d ON d.scope=s.scope AND d.target=s.target
 JOIN evidence ev ON ev.case_id=? AND ev.channel=s.target AND ev.card=d.remote_id AND ev.snapshot=s.remote_id
 WHERE s.scope=? AND s.kind='snapshot' AND d.kind='card'
 AND s.state='done' AND d.state='done' AND s.remote_id<>'0' AND d.remote_id<>'0')`, c.ID, scope(c.ID)).Scan(&complete)
	if err != nil {
		return err
	}
	phase := "waiting"
	if !complete {
		phase = "failed"
	} else if c.DueMS <= e.Now().UnixMilli() {
		phase = "expired"
	}
	err = storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		if err := storage.One(tx.ExecContext(ctx, `UPDATE cases SET phase=?,updated_ms=? WHERE id=? AND phase='preparing'`, phase, e.Now().UnixMilli(), c.ID)); err != nil {
			return err
		}
		if err := e.queueCards(ctx, tx, c.ID, phase); err != nil {
			return err
		}
		if phase != "waiting" {
			return release(ctx, tx, c)
		}
		return e.queue(ctx, tx, c.ID, "appointment", c.Source.Channel)
	})
	if err != nil {
		return err
	}
	if phase != "waiting" {
		cardErr := e.flush(ctx, c.ID)
		e.Alert("appointment_unconfirmed", c.ID)
		if !complete {
			return errors.Join(ErrEvidence, cardErr)
		}
		return errors.Join(errors.New("完成留证时已超过预约时间"), cardErr)
	}
	e.Wake()
	return e.flush(ctx, c.ID)
}
func (e *Engine) Appointments(ctx context.Context, p Principal) ([]Case, error) {
	tier := p.Tier(e.Config)
	if tier < config.Trusted {
		return nil, community.ErrDenied
	}
	return cases(ctx, e.DB, "phase='waiting' AND guild=? ORDER BY due_ms,id", p.Guild.String())
}
func (e *Engine) Mine(ctx context.Context, p Principal) ([]Case, error) {
	if p.Tier(e.Config) == config.Owner {
		return cases(ctx, e.DB, "phase='waiting' AND actor=? ORDER BY due_ms,id", p.User.String())
	}
	if p.Tier(e.Config) < config.Trusted {
		return nil, community.ErrDenied
	}
	return cases(ctx, e.DB, "phase='waiting' AND actor=? AND guild=? ORDER BY due_ms,id", p.User.String(), p.Guild.String())
}
func (e *Engine) Cancel(ctx context.Context, p Principal, id int64) ([]Report, error) {
	if id <= 0 {
		return nil, community.ErrInvalid
	}
	return e.cancel(ctx, p, id, nil)
}

// CancelMineIfSame binds a bulk confirmation to the exact list shown to the
// actor. A new booking or a concurrent claim requires a fresh preview.
func (e *Engine) CancelMineIfSame(ctx context.Context, p Principal, expected []int64) ([]Report, error) {
	if len(expected) == 0 {
		return nil, community.ErrInvalid
	}
	return e.cancel(ctx, p, 0, expected)
}
func (e *Engine) cancel(ctx context.Context, p Principal, id int64, expected []int64) ([]Report, error) {
	tier := p.Tier(e.Config)
	if tier < config.Trusted {
		return nil, community.ErrDenied
	}
	var list []Case
	err := storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		var err error
		if id != 0 {
			c, err := load(ctx, tx, id)
			if err != nil {
				return err
			}
			if c.Phase == "waiting" && !c.CanCancel(p, e.Config) {
				return community.ErrDenied
			}
			if c.Phase != "waiting" {
				return storage.ErrChanged
			}
			list = []Case{c}
		} else {
			filter := "phase='waiting' AND actor=?"
			args := []any{p.User.String()}
			if tier != config.Owner {
				filter += " AND guild=?"
				args = append(args, p.Guild.String())
			}
			list, err = cases(ctx, tx, filter+" ORDER BY due_ms,id", args...)
			if err != nil {
				return err
			}
			if !slices.EqualFunc(list, expected, func(c Case, id int64) bool { return c.ID == id }) {
				return storage.ErrChanged
			}
		}
		for _, c := range list {
			now := e.Now().UnixMilli()
			if err = storage.One(tx.ExecContext(ctx, "UPDATE cases SET phase='canceled',updated_ms=? WHERE id=? AND phase='waiting'", now, c.ID)); err != nil {
				return err
			}
			if err = audit(ctx, tx, c, p.User, "cancel", nil, "waiting", "canceled", "主动取消", now); err != nil {
				return err
			}
			if err = e.queueCards(ctx, tx, c.ID, "clear"); err != nil {
				return err
			}
			if err = release(ctx, tx, c); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	e.Wake()
	var reports []Report
	var failures []error
	for _, c := range list {
		if err = e.flush(ctx, c.ID); err != nil {
			failures = append(failures, err)
		}
		r, err := e.report(ctx, c.ID)
		if err != nil {
			failures = append(failures, err)
		} else {
			reports = append(reports, r)
		}
	}
	return reports, errors.Join(failures...)
}
func (e *Engine) stopAppointment(ctx context.Context, c Case, reason string) error {
	err := storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		if err := guildResult(ctx, tx, c.ID, "remove", c.Source.Guild, reason); err != nil {
			return err
		}
		if err := storage.One(tx.ExecContext(ctx, "UPDATE cases SET phase='failed',updated_ms=? WHERE id=? AND phase='executing'", e.Now().UnixMilli(), c.ID)); err != nil {
			return err
		}
		if err := e.queueCards(ctx, tx, c.ID, "failed"); err != nil {
			return err
		}
		return release(ctx, tx, c)
	})
	if err != nil {
		return err
	}
	return e.flush(ctx, c.ID)
}
func (e *Engine) Next(ctx context.Context) (time.Time, error) {
	var due sql.NullInt64
	err := e.DB.QueryRowContext(ctx, "SELECT min(due_ms) FROM cases WHERE phase='waiting'"+schedule.ActiveGuild, e.Guilds.JSON()).Scan(&due)
	if err != nil || !due.Valid {
		return time.Time{}, err
	}
	return time.UnixMilli(due.Int64), nil
}
func (e *Engine) Claim(ctx context.Context, now time.Time) (schedule.Work, error) {
	var c Case
	err := storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		var err error
		c, err = scanCase(tx.QueryRowContext(ctx, "SELECT "+columns+" FROM cases WHERE phase='waiting'"+schedule.ActiveGuild+"AND due_ms<=?2 ORDER BY due_ms,id LIMIT 1", e.Guilds.JSON(), now.UnixMilli()))
		if err != nil {
			return err
		}
		return storage.One(tx.ExecContext(ctx, "UPDATE cases SET phase='executing',updated_ms=? WHERE id=? AND phase='waiting'", now.UnixMilli(), c.ID))
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.Phase = "executing"
	return func(ctx context.Context) error {
		defer e.guard(ctx, c)
		return e.execute(ctx, c, true)
	}, nil
}

var _ schedule.Source = (*Engine)(nil)
