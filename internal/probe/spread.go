package probe

import (
	"context"
	"errors"
	"time"

	"netwatch/internal/domain"
)

// CheckSpread runs N probes spaced across the interval window and aggregates results.
// Partial windows (ctx cancel) leave NeverAttempted for probes not started.
func CheckSpread(ctx context.Context, p Probe, spec domain.MonitorSpec) (domain.Observation, error) {
	n := spec.SpreadN
	if n <= 1 {
		return p.Check(ctx, spec)
	}
	interval := spec.Interval
	if interval <= 0 {
		interval = domain.DefaultInterval
	}
	perTimeout := spec.Timeout
	if perTimeout <= 0 {
		perTimeout = interval / time.Duration(n)
		if perTimeout < 500*time.Millisecond {
			perTimeout = 500 * time.Millisecond
		}
	}
	spacing := interval / time.Duration(n)
	start := time.Now()
	agg := domain.Observation{
		MonitorID: spec.MonitorID,
		StartedAt: time.Now().UTC(),
	}
	var rtts []int64
	degraded := false

	for i := 0; i < n; i++ {
		if ctx.Err() != nil {
			agg.NeverAttempted += n - i
			break
		}
		// Space probes across the window (probe 0 immediate).
		if i > 0 {
			deadline := start.Add(time.Duration(i) * spacing)
			wait := time.Until(deadline)
			if wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					timer.Stop()
					agg.NeverAttempted += n - i
					goto done
				case <-timer.C:
				}
			}
		}
		pctx, cancel := context.WithTimeout(ctx, perTimeout)
		one, err := p.Check(pctx, spec)
		cancel()
		if errors.Is(ctx.Err(), context.Canceled) && (err != nil || one.Outcome == domain.OutcomeTimeout) {
			// Shutdown cut this probe short. It has no result, so it does not
			// count as a target timeout.
			agg.NeverAttempted += n - i
			break
		}
		agg.Sent++
		if err != nil {
			agg.Timeouts++
			continue
		}
		switch one.Outcome {
		case domain.OutcomeOK:
			agg.OK++
			if len(one.RTTsNs) > 0 {
				rtts = append(rtts, one.RTTsNs[0])
			}
			if one.ResolvedIP != "" {
				agg.ResolvedIP = one.ResolvedIP
			}
			if one.HTTPStatus != 0 {
				agg.HTTPStatus = one.HTTPStatus
			}
		case domain.OutcomeTimeout:
			agg.Timeouts++
		case domain.OutcomeDegraded:
			agg.OK++ // the target answered; the window is at best degraded
			degraded = true
			rtts = append(rtts, one.RTTsNs...)
		default:
			// fail/error count as lost (no RTT)
			if one.Message != "" && agg.Message == "" {
				agg.Message = one.Message
			}
		}
		if one.CollectorSelf {
			agg.CollectorSelf = true
		}
	}
done:
	agg.RTTsNs = rtts
	// RFC 3550 interarrival jitter over every successful RTT, in nanoseconds.
	agg.JitterNs = JitterNs(rtts)
	agg.FinishedAt = time.Now().UTC()
	agg.ElapsedNs = time.Since(start).Nanoseconds()
	agg.Outcome = classifySpread(agg)
	if agg.Outcome == domain.OutcomeOK && degraded {
		agg.Outcome = domain.OutcomeDegraded
	}
	return agg, nil
}

func classifySpread(o domain.Observation) domain.Outcome {
	if o.CollectorSelf && o.OK == 0 && o.Sent > 0 {
		return domain.OutcomeError
	}
	if o.Sent == 0 {
		return domain.OutcomeError
	}
	if o.OK == o.Sent {
		return domain.OutcomeOK
	}
	if o.OK == 0 {
		if o.Timeouts == o.Sent {
			return domain.OutcomeTimeout
		}
		return domain.OutcomeFail
	}
	return domain.OutcomeDegraded
}

// JitterNs returns the RFC 3550 interarrival jitter of successive RTTs:
// J += (|D| - J) / 16, where D is the difference of two successive RTTs.
// Integer nanoseconds; fewer than two RTTs give 0.
func JitterNs(rtts []int64) int64 {
	var j, prev int64
	for i, rtt := range rtts {
		if i == 0 {
			prev = rtt
			continue
		}
		d := rtt - prev
		if d < 0 {
			d = -d
		}
		j += (d - j) / 16
		prev = rtt
	}
	return j
}
