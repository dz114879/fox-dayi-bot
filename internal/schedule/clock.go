// Package schedule wakes persistent work. Modules own the records and the
// predicates that claim them. There is only one active timer for all modules.
package schedule

import (
	"context"
	"errors"
	"sync"
	"time"
)

type Work func(context.Context) error

type Source interface {
	Recover(context.Context, time.Time) error
	Next(context.Context) (time.Time, error)
	Claim(context.Context, time.Time) (Work, error)
}

type Clock struct {
	sources []Source
	changed chan struct{}
	report  func(error)
	now     func() time.Time
}

func New(report func(error), sources ...Source) *Clock {
	return WithTime(time.Now, report, sources...)
}
func WithTime(now func() time.Time, report func(error), sources ...Source) *Clock {
	if report == nil {
		report = func(error) {}
	}
	return &Clock{sources: sources, changed: make(chan struct{}, 1), report: report, now: now}
}

// Wake is safe to call after any committed mutation, including from workers.
func (c *Clock) Wake() {
	select {
	case c.changed <- struct{}{}:
	default:
	}
}

func (c *Clock) Recover(ctx context.Context) error {
	return c.RecoverAt(ctx, c.now())
}
func (c *Clock) RecoverAt(ctx context.Context, now time.Time) error {
	for _, s := range c.sources {
		if err := s.Recover(ctx, now); err != nil {
			return err
		}
	}
	return nil
}

func (c *Clock) earliest(ctx context.Context) (Source, time.Time, error) {
	var source Source
	var at time.Time
	for _, s := range c.sources {
		t, err := s.Next(ctx)
		if err != nil {
			return nil, at, err
		}
		if !t.IsZero() && (at.IsZero() || t.Before(at)) {
			source = s
			at = t
		}
	}
	return source, at, nil
}

// Run stops claiming on cancellation and waits for workers to unwind. A slow
// transport uses one slot, never the clock or a database transaction.
func (c *Clock) Run(ctx context.Context) {
	c.RunUntil(ctx, ctx)
}

// RunUntil separates closing admission from the deadline for in-flight work.
func (c *Clock) RunUntil(ctx, active context.Context) {
	var workers sync.WaitGroup
	defer workers.Wait()
	slots := make(chan struct{}, 8)
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for ctx.Err() == nil {
		src, at, err := c.earliest(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			c.report(err)
			at = c.now().Add(time.Second)
		}
		var tick <-chan time.Time
		if !at.IsZero() {
			timer.Reset(max(0, at.Sub(c.now())))
			tick = timer.C
		} else {
			timer.Stop()
		}
		select {
		case <-ctx.Done():
			return
		case <-c.changed:
			continue
		case <-tick:
		}
		if src == nil {
			continue
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		if ctx.Err() != nil {
			return
		}
		run, err := src.Claim(ctx, c.now())
		if err != nil || run == nil {
			<-slots
			if err != nil && ctx.Err() == nil {
				c.report(err)
				timer.Reset(time.Second)
				select {
				case <-ctx.Done():
					return
				case <-timer.C:
				case <-c.changed:
				}
			}
			continue
		}
		workers.Go(func() {
			defer func() {
				if recover() != nil {
					c.report(errors.New("任务执行中断，保留待核对记录"))
				}
				<-slots
				c.Wake()
			}()
			work, cancel := context.WithTimeout(active, 90*time.Second)
			defer cancel()
			if err := run(work); err != nil && active.Err() == nil {
				c.report(err)
			}
		})
	}
}
