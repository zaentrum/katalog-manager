// Package pace holds what is read to a rate (library.move.rate): what a move
// copies and checks, and what the second reading of a title's files reads.
package pace

import (
	"context"
	"time"
)

// Meter holds what is read to the rate.
type Meter struct{ free time.Time }

// Takes notes n bytes at rate bytes a second, 0 for no limit.
func (m *Meter) Takes(n int64, rate int64) {
	if rate <= 0 {
		m.free = time.Time{}
		return
	}
	if now := time.Now(); m.free.Before(now) {
		m.free = now
	}
	m.free = m.free.Add(time.Duration(float64(n) / float64(rate) * float64(time.Second)))
}

// Until is how long the next bytes wait, not above 0 where they need not.
func (m *Meter) Until() time.Duration {
	if m.free.IsZero() {
		return 0
	}
	return time.Until(m.free)
}

// Wait waits until the next bytes may go.
func (m *Meter) Wait(ctx context.Context) error { return Sleep(ctx, time.Until(m.free)) }

// Sleep waits for d, or until ctx ends.
func Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
