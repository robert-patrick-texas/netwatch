package clock

import "time"

// Clock provides injectable wall and monotonic time.
type Clock interface {
	Now() time.Time                  // UTC wall
	Since(t time.Time) time.Duration // prefers monotonic when t from MonotonicStart
	Monotonic() time.Duration        // time since process epoch (synthetic)
}

// Real is the production clock.
type Real struct {
	start time.Time
}

func NewReal() *Real {
	return &Real{start: time.Now()}
}

func (r *Real) Now() time.Time { return time.Now().UTC() }

func (r *Real) Since(t time.Time) time.Duration { return time.Since(t) }

func (r *Real) Monotonic() time.Duration { return time.Since(r.start) }

// Fake is a deterministic clock for tests.
type Fake struct {
	Wall  time.Time
	Mono  time.Duration
	StepN time.Duration
}

func NewFake(start time.Time) *Fake {
	return &Fake{Wall: start.UTC()}
}

func (f *Fake) Now() time.Time { return f.Wall }

func (f *Fake) Since(t time.Time) time.Duration {
	return f.Wall.Sub(t)
}

func (f *Fake) Monotonic() time.Duration { return f.Mono }

func (f *Fake) Advance(d time.Duration) {
	f.Wall = f.Wall.Add(d)
	f.Mono += d
}
