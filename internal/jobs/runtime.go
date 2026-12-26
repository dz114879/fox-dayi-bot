// Package jobs assembles both durable workflows around a single timer. The
// caller supplies an isolated Discord boundary and starts Run after Open.
package jobs

import (
	"context"
	"database/sql"
	"sync"
	"time"

	"fox-dayi-bot/internal/broadcast"
	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/moderation"
	"fox-dayi-bot/internal/schedule"
)

type Runtime struct {
	Broadcast  *broadcast.Engine
	Moderation *moderation.Engine
	clock      *schedule.Clock
	resume     chan struct{}
	alert      func(string, int64)
	once       sync.Once
}

// Open precedes admission of new interactions. A failed recovery never hands
// out a running worker, and recovering a committed intent never resends it.
func Open(ctx context.Context, db *sql.DB, c *config.Config, p community.Platform, now func() time.Time, alert func(string, int64)) (*Runtime, error) {
	return OpenEnabled(ctx, db, c, p, now, alert, config.Workflows{Broadcast: true, Moderation: true})
}

// OpenEnabled completes local recovery without contacting Discord. Disabled
// modules retain only read access through the interaction preview.
func OpenEnabled(ctx context.Context, db *sql.DB, c *config.Config, p community.Platform, now func() time.Time, alert func(string, int64), features config.Workflows) (*Runtime, error) {
	if db == nil || c == nil || len(c.Guilds) == 0 || p == nil {
		return nil, community.ErrInvalid
	}
	if now == nil {
		now = time.Now
	}
	if alert == nil {
		alert = func(string, int64) {}
	}
	r := &Runtime{alert: alert}
	var sources []schedule.Source
	if features.Broadcast {
		bc := broadcast.New(db, c, p)
		bc.Now = now
		bc.Alert = alert
		r.Broadcast = bc
		sources = append(sources, bc)
	}
	if features.Moderation {
		m, err := moderation.New(db, c, p)
		if err != nil {
			return nil, err
		}
		m.Now = now
		m.Alert = alert
		r.Moderation = m
		r.resume = make(chan struct{}, 1)
		m.WakeQueue = func() {
			select {
			case r.resume <- struct{}{}:
			default:
			}
		}
		sources = append(sources, m)
	}
	if len(sources) == 0 {
		return nil, community.ErrInvalid
	}
	r.clock = schedule.WithTime(now, func(error) { alert("task_interrupted", 0) }, sources...)
	if r.Broadcast != nil {
		r.Broadcast.Wake = r.clock.Wake
	}
	if r.Moderation != nil {
		r.Moderation.Wake = r.clock.Wake
	}
	if err := community.RecoverWorkers(ctx, db, features.Broadcast, features.Moderation, alert); err != nil {
		return nil, err
	}
	if err := r.clock.RecoverAt(ctx, now()); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *Runtime) Run(ctx context.Context) { r.RunUntil(ctx, ctx) }

// RunUntil is called once after a complete READY. A reconnect must not create
// another timer. Cancel admission first, then bound the remaining active writes.
func (r *Runtime) RunUntil(admission, active context.Context) {
	r.once.Do(func() {
		var wg sync.WaitGroup
		if r.Moderation != nil {
			r.Moderation.WakeQueue()
			wg.Go(func() {
				for admission.Err() == nil {
					select {
					case <-admission.Done():
						return
					case <-r.resume:
						if admission.Err() != nil {
							return
						}
						r.resumeOnce(admission, active)
					}
				}
			})
		}
		r.clock.RunUntil(admission, active)
		wg.Wait()
	})
}

func (r *Runtime) resumeOnce(admission, active context.Context) {
	defer func() {
		if recover() != nil {
			r.alert("recovery_failed", 0)
		}
	}()
	if err := r.Moderation.ResumeUntil(admission, active); err != nil && admission.Err() == nil {
		r.alert("recovery_failed", 0)
	}
}
