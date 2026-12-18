# Measurement & availability contract

## Intervals and scheduling

- Allowed intervals: 10s, 30s, 1m, 5m, 10m, 15m. Default **1m**.
- Stable phase offset: `hash(monitorID) % interval` so restarts do not herd.
- Bounded worker pool (default 64). Per-check deadline = `min(interval, configured timeout)`.
- No overlapping executions of the same monitor: skip if previous still running; count as **missed work**, increment scheduler lag metric.
- Overload: queue depth bounded; excess ticks recorded as missed, no catch-up burst after clock jump or restart.
- Wall clock UTC for stored timestamps; monotonic clock for RTT/elapsed.

## Probe modes

- **Single** (default): one probe per interval.
- **Spread**: N probes spaced across the window (e.g. 5 ICMP @ 12s in 60s). Window `[T, T+interval)`. Deadline for probe i is start_i + per-probe timeout. Partial window on shutdown: store attempted counts only.
- Fields: `sent`, `ok`, `timeouts`, `never_attempted`, `rtts_ns[]` (successful only). Timeout has no RTT.
- Jitter: RFC 3550 interarrival jitter over successful RTTs, stored as `jitter_ns`.
  Estimator: `J += (|D(i-1,i)| - J) / 16` where `D` is the difference of successive RTT samples (nanoseconds). Units: nanoseconds.

## States

| State | Meaning |
|---|---|
| healthy | consecutive successes ≥ recovery threshold |
| degraded | partial loss / slow (probe-specific) but not down |
| down | consecutive failures ≥ failure threshold |
| unknown | no eligible observation yet, or uncertainty gap after unclean restart |
| stale | last observation older than `stale_after` (default 2× interval) |

Independent flags: **paused** (no schedule), **maintenance** (measure, silence notify), **collector_degraded**.

Defaults: fail threshold 3, recover threshold 2, stale-after 2× interval.

## Availability (time-weighted)

For window `[W0, W1)`:

- Walk observations in time order; each state covers until next observation or stale cutoff.
- **Eligible:** healthy, degraded, down (degraded counts as up for “observed uptime”, down as down).
- **Excluded:** maintenance intervals.
- **Unknown:** gaps with no observation, post-crash uncertainty, before first observation.
- `availability = up_eligible / (up_eligible + down_eligible)` — never include unknown/excluded in denominator.
- Also expose `observed_coverage`, `unknown_time`, `excluded_time`.
- SLA tiers 99.5 / 99.9 / 99.99 / 99.999 / 100%: compare raw ratio; **never round up** into a better tier.
- Sampled uptime resolution ≈ interval; document ±1 interval edge error.

## Worked timeline example

Window 10:00–10:10 (UTC), interval 1m, fail=3, recover=2.

| Time | Event | State after | Notes |
|---|---|---|---|
| 10:00 | OK | healthy | |
| 10:01 | OK | healthy | |
| 10:02 | fail | healthy (1/3) | |
| 10:03 | fail | healthy (2/3) | |
| 10:04 | fail | **down** | downtime starts 10:04 |
| 10:05 | OK | down (1/2 recover) | |
| 10:06 | OK | **healthy** | downtime ends 10:06 |
| 10:06–10:08 | maintenance | measuring, excluded | |
| 10:08 | pause | no new samples | |
| 10:09 | (gap) | unknown while paused | excluded from avail if paused? **Paused time is excluded** (M1 assumption) |
| 10:09:30 | resume + OK | healthy | |

Loss example (spread 5): sent=5, ok=3, timeouts=2 → loss=40%, RTTs for 3 successes only; state may be **degraded** if loss in (0,100%) per policy.

## History / rollups

- Raw observations retained **7d**; product view: **1-minute** resolution **30d**; **15-minute** UTC buckets to **400d**.
- Bucket preserves count, sum, min, max, mergeable log2 histogram for P50/P90/P95.
- Mean = sum/count; loss = lost/sent; percentiles from successful replies only.
- Daemon runs hourly purge + 1m→15m compact + spool reclaim.
