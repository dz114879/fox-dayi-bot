package schedule

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type fakeSource struct {
	mu    sync.Mutex
	at    time.Time
	calls int
	run   Work
}

func (s *fakeSource) Recover(context.Context, time.Time) error { return nil }
func (s *fakeSource) Next(context.Context) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.at, nil
}
func (s *fakeSource) Claim(ctx context.Context, now time.Time) (Work, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.at.IsZero() || s.at.After(now) {
		return nil, nil
	}
	s.at = time.Time{}
	s.calls++
	return s.run, nil
}
func TestWakeAndConcurrentJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		slow := &fakeSource{at: time.Now().Add(time.Hour), run: func(ctx context.Context) error { <-ctx.Done(); return nil }}
		fast := &fakeSource{at: time.Now().Add(time.Minute), run: func(context.Context) error { return nil }}
		c := New(func(e error) { t.Error(e) }, slow, fast)
		if err := c.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		go c.Run(ctx)
		synctest.Wait()
		slow.mu.Lock()
		slow.at = time.Now().Add(20 * time.Second)
		slow.mu.Unlock()
		c.Wake()
		c.Wake()
		time.Sleep(30 * time.Second)
		synctest.Wait()
		if slow.count() != 1 || fast.count() != 0 {
			t.Fatal(slow.count(), fast.count())
		}
		time.Sleep(31 * time.Second)
		synctest.Wait()
		if fast.count() != 1 || slow.count() != 1 {
			t.Fatal("slow transport blocked a due job")
		}
		cancel()
	})
}

func (s *fakeSource) count() int { s.mu.Lock(); defer s.mu.Unlock(); return s.calls }
