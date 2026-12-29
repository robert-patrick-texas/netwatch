# Measurement & availability contract

## Intervals and scheduling

- Allowed intervals: 10s, 30s, 1m, 5m, 10m, 15m. Default **1m**.
- Stable phase offset: `fnv64a(monitorID) % interval`, so restarts do not herd. The scheduler looks every 200 ms, so a check can start up to 200 ms after its slot begins.
- Bounded worker pool (default 64). When every worker is busy, a due check waits for a later look. The check that has waited longest goes first, so no monitor starves. A slot that ends with no check counts once as **missed work**. For a check that waits for a worker, the count grows when the check starts at last.
- Per-check deadline = `min(interval, timeout)`. The timeout is 10 s unless the monitor sets `timeout_ns`. No API, CLI or import field sets `timeout_ns` yet. The HTTP probe also stops each request at 10 s.
- While the database cannot be read, the checks go on with the last monitors, groups and targets that the daemon read. The results wait in the spool.
- No overlapping executions of the same monitor: while a check still runs, each slot it overlaps is skipped and counted once as missed work.
- **Schedule lag** is how long the check that has waited longest has been due. The scheduler sets it at each look that finds a due check, also when no worker is free. Health shows it as `schedule_lag_ns`, and `/metrics` as `netwatch_schedule_lag_seconds`, beside missed work. A lag that stays well above 0.2 s, or missed work that grows, means the pool is too small (`--workers`) or the checks are too slow.
- A spread check holds its worker for most of its interval. Give the pool more workers than there are spread monitors.
- A monitor with no interval of its own takes the one of the nearest group above it, else the default.
- **A bad group does not stop the checks.** Every write refuses a cycle of parents, a missing parent and a duplicate group. When the database holds one all the same, netwatch ignores that link to the parent, and every monitor keeps running. A monitor that got its interval through that link runs at the default. The log names the group once, and says once when the problem is gone. Health counts these problems as `group_problems`, and `/metrics` as `netwatch_group_problems`.
- A monitor runs no check on first sight. It waits for its next slot after a daemon start, an add, a resume, or an interval change. The CLI `check` command (the API's check-now call) runs one at once.
- No catch-up burst. After a forward clock jump, the monitor runs one check and counts the skipped slots as missed work. After a backward step, it waits for its next slot. Paused time is not missed work.
- Wall clock UTC for stored timestamps; monotonic clock for RTT/elapsed.

## Probe modes

- **Single** (default): one probe per interval.
- **Spread**: N probes spaced across the window (e.g. 5 ICMP @ 12s in 60s). Window `[T, T+interval)`. Probe i starts at `T + i × interval/N`; its deadline is its start plus the check timeout, and never past the window end.
- **Partial window on shutdown:** attempted probes are stored; the rest count as `never_attempted`. A probe that shutdown cuts short counts as never attempted, not as a timeout. A window that shutdown cuts short before any probe finished is not stored.
- **Spread outcome:** all probes OK → `ok` (`degraded` if any probe reported degraded). Some lost → `degraded`. None OK → `timeout` if every probe timed out, else `fail`.
- Fields: `sent`, `ok`, `timeouts`, `never_attempted`, `rtts_ns[]` (successful only). A failed or timed-out probe has no RTT.
- Jitter: RFC 3550 interarrival jitter over successful RTTs, stored as `jitter_ns`.
  Estimator: `J += (|D(i-1,i)| - J) / 16` where `D` is the difference of successive RTT samples (integer nanoseconds). RFC 3550 uses one-way transit times; netwatch uses RTTs. A single probe has no jitter.

## Probe parameters

Each monitor has a type, a target and optional string parameters.

| Type | Target | Parameters |
|---|---|---|
| http | URL; `http://` is added when there is no scheme | `method` (GET), `body`, `content_type`, `header` (`Name: Value`), `authorization`, `expect_status` (200; not 100–999 is an error), `expect_keyword` (text in the first 1 MiB), `expect_json_path` (dotted object path), `expect_json_value` |
| tcp | `host:port` (port required) | none |
| tls | `host[:port]` (443) | `insecure=1` skips certificate checks; `warn_days` (14) |
| ssh | `host[:port]` (22) | `expect_banner` (text in the banner) |
| dns | name to look up | `qtype`: A (default), AAAA, ANY (A and AAAA), CNAME, TXT; other types are an error. `server` (`host[:port]`, 53; else the system resolver). `expect`: an IP (exact) or an answer (any case) |
| icmp | host or IPv4 address | none |

- **http:** follows up to 5 redirects. On a redirect to another host or port, it drops `Authorization`, `Cookie` and the `header` parameter.
- **tls:** `degraded` when the leaf certificate expires in fewer than `warn_days`; `fail` when it has expired. Only the leaf certificate's date is checked.
- **ssh:** the first line from the server must start with `SSH-`. The probe does not log in.
- **icmp:** IPv4 echo only; an IPv6 target is an error. It needs the unprivileged ping socket (the daemon's group inside `net.ipv4.ping_group_range`) or `CAP_NET_RAW`. Without either, the check is a collector error, which does not change the monitor's state.
- `timeout` means the deadline passed (connect, handshake, banner or answer); `fail` means the target answered wrongly or refused; `error` means the check could not run as configured.

## States

| State | Meaning |
|---|---|
| healthy | consecutive successes ≥ recovery threshold (from down); a first OK from unknown or degraded |
| degraded | some loss in a spread window, or a probe warning (TLS certificate near expiry); a down monitor stays down |
| down | consecutive failures ≥ failure threshold |
| unknown | no observation yet; a new monitor stays unknown until its first OK or degraded result, or until it reaches the failure threshold |
| stale | last observation older than `stale_after` (default 2× interval); set when status is read, not stored |

Independent flags: **paused** (no schedule), **maintenance** (measure, silence notify), **collector_degraded**.

Defaults: fail threshold 3, recover threshold 2, stale-after 2× interval.

**Incidents:** a monitor that goes down or degraded gets an incident, and each enabled channel a notice. The incident ends when the monitor is healthy again. The channels hear of the end when they heard of the start. No incident opens for a result from a pause or a maintenance window. When the monitor is still down or degraded after it, the next bad result opens the incident.

## Availability (time-weighted)

For window `[W0, W1)`:

- Walk observations in time order; each state covers until next observation or stale cutoff.
- **Eligible:** healthy, degraded, down (degraded counts as up for “observed uptime”, down as down).
- **Excluded:** maintenance and paused time.
- **Unknown:** before the first observation, and from the stale cutoff to the next observation (this covers a gap after a crash).
- `availability = up_eligible / (up_eligible + down_eligible)` — never include unknown/excluded in denominator. With no eligible time (or an empty window), availability is null and the tier is `n/a`.
- Also expose `observed_coverage`, `unknown_time`, `excluded_time`.
- SLA tiers 99.5 / 99.9 / 99.99 / 99.999 / 100%: compared in whole nanoseconds, so rounding can never lift a result into a better tier.
- Sampled uptime resolution ≈ interval; document ±1 interval edge error.
- **Known gap:** the service keeps no history of maintenance or pause windows. It excludes only the latest maintenance window (from the monitor's last update to `maintenance_until`), and the whole report window while the monitor is paused. Past pauses count as observed or unknown time.

## Worked timeline example

Window 10:00–10:10 (UTC), interval 1m, fail=3, recover=2, stale_after 2m.

| Time | Event | State after | Notes |
|---|---|---|---|
| 10:00 | OK | healthy | |
| 10:01 | OK | healthy | |
| 10:02 | fail | healthy (1/3) | |
| 10:03 | fail | healthy (2/3) | |
| 10:04 | fail | **down** | downtime starts 10:04 |
| 10:05 | OK | down (1/2 recover) | |
| 10:06 | OK | **healthy** | downtime ends 10:06 |
| 10:06–10:08 | maintenance | measuring, excluded | an OK at 10:07 |
| 10:08 | pause | no new samples | |
| 10:09 | (gap) | excluded while paused | **Paused time is excluded** |
| 10:09:30 | resume + OK | healthy | |

Result: up 4m30s (10:00–10:04 and 10:09:30–10:10), down 2m, excluded 3m30s, unknown 0. Availability = 4.5 / 6.5 = 69.2% (tier <99.5%); coverage 100%. The test `TestDocWorkedTimeline` in `internal/avail` checks these numbers.

Loss example (spread 5): sent=5, ok=3, timeouts=2 → loss=40%, RTTs for 3 successes only; the outcome is **degraded** because loss is in (0,100%).

## History / rollups

- Raw observations are kept **7 days**. **1-minute** buckets are kept **30 days**, and **15-minute** buckets **400 days**. Bucket windows are UTC.
- The store keeps each pause and each maintenance window with its start and end, for **400 days** after it ends. 0.1.0 kept only the current one: an upgrade takes the time of the monitor's last change as its start.
- A bucket keeps sent, OK and lost counts, the RTT sum, min and max, the sample count, and a log2 histogram of 64 slots.
- Mean = RTT sum / OK; loss = lost / sent. A zero divisor gives 0. P50, P90 and P95 come from the histogram, from successful replies only. Each is the midpoint of its slot, so it is within a factor of 2 of the true value.
- Each stored observation adds to its 1-minute bucket. When the 15-minute bucket of that window already exists, the write adds to it too, in the same transaction. A late write after compaction therefore still counts.
- Each hour the daemon runs the retention job. It purges old rows. Before it deletes 1-minute buckets, it builds any missing 15-minute bucket from them, so a downtime longer than 30 days loses no 15-minute history. It then builds the 15-minute bucket of each finished window of the last 30 days that has none, 2 minutes after the window ends. Last, it reclaims the spool.
- A result that waited in the spool counts as a new one does, once, with the time of its check: in the history, the buckets, the availability, the alert state and the incidents (see `docs/SPOOL.md`).
- The SQLite store keeps times as fixed-width UTC text, so text order is time order. PostgreSQL keeps `TIMESTAMPTZ`, with microsecond precision. Text sorts in byte order on both (`COLLATE "C"` on PostgreSQL).
