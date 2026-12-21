// Package clock gives the code an injectable wall and monotonic clock.
package clock

import (
	"sync"
	"time"
)

// Clock provides injectable wall and monotonic time.
type Clock interface {
	Now() time.Time                  // UTC wall
	Since(t time.Time) time.Duration // time elapsed since t
	Monotonic() time.Duration        // time since the clock was made
}

// Real is the production clock.
type Real struct {
	start time.Time
}

func NewReal() *Real {
	return &Real{start: time.Now()}
}

// Now returns the wall time in UTC. The UTC conversion drops Go's monotonic
// reading, so Since(Now()) measures wall time, not monotonic time.
func (r *Real) Now() time.Time { return time.Now().UTC() }

// Since returns the time elapsed since t. It uses the monotonic reading when t
// carries one (a value from time.Now does; a value from Now does not).
func (r *Real) Since(t time.Time) time.Duration { return time.Since(t) }

// Monotonic returns the monotonic time since NewReal.
func (r *Real) Monotonic() time.Duration { return time.Since(r.start) }

// Fake is a deterministic clock for tests. It is safe for concurrent use.
type Fake struct {
	mu   sync.Mutex
	wall time.Time
	mono time.Duration
}

// NewFake returns a Fake clock that reads start (in UTC) until moved.
func NewFake(start time.Time) *Fake {
	return &Fake{wall: start.UTC()}
}

func (f *Fake) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.wall
}

func (f *Fake) Since(t time.Time) time.Duration {
	return f.Now().Sub(t)
}

func (f *Fake) Monotonic() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mono
}

// Advance moves both the wall and the monotonic clock forward by d.
func (f *Fake) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wall = f.wall.Add(d)
	f.mono += d
}

// Set moves the wall clock to t, forward or back, as a wall clock step does.
// The monotonic clock does not move.
func (f *Fake) Set(t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wall = t.UTC()
}
