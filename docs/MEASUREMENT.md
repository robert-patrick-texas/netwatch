# Measurement & availability contract

## Intervals and scheduling

- Allowed intervals: 10s, 30s, 1m, 5m, 10m, 15m. Default **1m**.
- Stable phase offset: `fnv64a(monitorID) % interval`, so restarts do not herd. The scheduler looks every 200 ms, so a check can start up to 200 ms after its slot begins.
- Bounded worker pool (default 64). When every worker is busy, a due check waits for a later look. The check that has waited longest goes first, so no monitor starves. A slot that ends with no check counts once as **missed work**. For a check that waits for a worker, the count grows when the check starts at last.
- Per-check deadline = `min(interval, timeout)`. The timeout is 10 s unless the monitor has its own. A timeout longer than the interval is refused.
- While the database cannot be read, the checks go on with the last monitors, groups and targets that the daemon read. The results wait in the spool.
- No overlapping executions of the same monitor: while a check still runs, each slot it overlaps is skipped and counted once as missed work.
- **Schedule lag** is how long the check that has waited longest has been due. The scheduler sets it at each look that finds a due check, also when no worker is free. Health shows it as `schedule_lag_ns`, and `/metrics` as `netwatch_schedule_lag_seconds`, beside missed work. A lag that stays well above 0.2 s, or missed work that grows, means the pool is too small (`--workers`) or the checks are too slow.
- A spread check holds its worker for most of its interval. Give the pool more workers than there are spread monitors.
- A monitor with no interval of its own takes the one of the nearest group above it, else the default.
- **A bad group does not stop the checks.** Every write refuses a cycle of parents and a missing parent. When the database holds one all the same, netwatch ignores that link to the parent, and every monitor keeps running. A monitor that got its interval through that link runs at the default. The log names the group once, and says once when the problem is gone. Health counts these problems as `group_problems`, and `/metrics` as `netwatch_group_problems`.
- A monitor runs no check on first sight. It waits for its next slot after a daemon start, an add, a resume, or an interval change. The CLI `check` command (the API's check-now call) runs one at once.
- No catch-up burst. After a forward clock jump, the monitor runs one check and counts the skipped slots as missed work. After a backward step, it waits for its next slot. Paused time is not missed work.
- Wall clock UTC for stored timestamps; monotonic clock for RTT/elapsed.

## Probe modes

- **Single** (default): one probe per interval.
- **Spread**: N probes spaced across the window (e.g. 5 ICMP @ 12s in 60s). Window `[T, T+interval)`. Probe i starts at `T + i × interval/N`; its deadline is its start plus the check timeout, and never past the window end.
- **A shutdown** ends a single check at once, and drops its result.
- **Partial window on shutdown:** attempted probes are stored; the rest count as `never_attempted`. A probe that shutdown cuts short counts as never attempted, not as a timeout. A window that shutdown cuts short before any probe finished is not stored.
- **Spread outcome:** all probes OK → `ok` (`degraded` if any probe reported degraded). Some lost → `degraded`. None OK → `timeout` if every probe timed out, else `fail`.
- Fields: `sent`, `ok`, `timeouts`, `never_attempted`, `rtts_ns[]` (successful only). A failed or timed-out probe has no RTT.
- **One latency for a check:** the status list (`last_rtt_ns`), the CLI and the web UI show the mean of the successful RTTs. The history keeps each one.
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
| icmp | host, or an IPv4 or IPv6 address | none |
| snmp | `host[:port]` (161) | `version`: 1, 2c (default) or 3; the sign-in below; `oid` (the uptime); `expect`: the exact value |

- **http:** names itself `netwatch/<version>` in `User-Agent`; the `header` parameter can set another name. Follows up to 5 redirects. On a redirect to another host or port, or from https to http, it drops `Authorization`, `Cookie` and the `header` parameter.
- **tls:** `degraded` when the leaf certificate expires in fewer than `warn_days`; `fail` when it has expired. Only the leaf certificate's date is checked.
- **ssh:** the first line from the server must start with `SSH-`, and end within 1,024 bytes. The probe does not log in.
- **icmp:** an echo over IPv4 or IPv6. A name with both kinds of address uses IPv4, unless `ip_family` is `ipv6`. A link-local address needs its interface, such as `fe80::1%eth0`. The latency is that of the echo, without the lookup of the name. It needs the unprivileged ping socket (the daemon's group inside `net.ipv4.ping_group_range`) or `CAP_NET_RAW`. Without either, the check is a collector error, which does not change the monitor's state. The web UI says "Could not run", and does not count it as failed.
- **snmp:** reads one value over UDP, once: a lost packet counts, as in a ping. The check fails when the agent has no value for the `oid`, or another value than `expect`.
  - **Versions 1 and 2c** need `community`. They send it, and the answer, in clear text.
  - **Version 3** needs `username`. `auth_protocol` and `auth_password` sign the messages, and `priv_protocol` and `priv_password` encrypt them too. `context` is optional. A password has 8 characters or more.
  - **Protocols:** `auth_protocol` is MD5, SHA, SHA-224, SHA-256, SHA-384 or SHA-512. `priv_protocol` is DES, AES, AES-192, AES-256, AES-192-C or AES-256-C. The two that end in C are the ones of Cisco devices.
  - **`oid`** is a number, such as `1.3.6.1.2.1.2.2.1.8.5` for the state of interface 5. `expect=1` then means "up". An uptime reads as hours, minutes and seconds, bytes that are no text as `00:1b:54`, and a text of several lines as one line.
  - **No answer** is a timeout. An agent does not say that a community, a version, an encryption password or a context is wrong: it is silent.
  - **The latency** is that of the last request. Version 3 asks for the agent's identity first, in requests of their own.
- **IP family:** `icmp` and `snmp` use the monitor's `ip_family`. The other checks store it and take any address.
- **A server with no IPv6** cannot reach an IPv6 target. The result is `error`, with "network is unreachable", and it counts as a failure.
- **The message** of a result is one line of 500 characters at most. Control characters are taken out: a target can send any text.
- `timeout` means the deadline passed (connect, handshake, banner or answer); `fail` means the target answered wrongly or refused; `error` means the check could not run as configured.

## States

| State | Meaning |
|---|---|
| healthy | consecutive successes ≥ recovery threshold (from down); a first OK from unknown or degraded |
| degraded | some loss in a spread window, or a probe warning (TLS certificate near expiry); a down monitor stays down |
| down | consecutive failures ≥ failure threshold |
| unknown | no observation yet; a new monitor stays unknown until its first OK or degraded result, or until it reaches the failure threshold |
| stale | last observation older than the stale limit, 2× the interval; set when status is read, not stored |

Independent flags: **paused** (no schedule), **maintenance** (measure, silence notify), **collector_degraded**.

Defaults: fail threshold 3, recover threshold 2. Each monitor can have its own two thresholds. The stale limit is always 2× the interval.

**Incidents:** a monitor that goes down or degraded gets an incident, and each enabled channel a notice. The incident ends when the monitor is healthy again. The channels hear of the end when they heard of the start. No incident opens for a result from a pause or a maintenance window. When the monitor is still down or degraded after it, the next bad result opens the incident.

**A degraded monitor that goes down** keeps its incident, which then says down. Each channel gets one notice more: again the event `open` with the same `incident_id`, now with the state `down`. A monitor that goes from down to degraded gives no notice.

**Each channel gets its notices on its own,** once a minute. One that does not answer holds up no other channel. A notice that fails is tried again after 1, 2, 4 and up to 64 minutes, 8 times in all. The notice of the end waits until the one of the start is delivered or given up, so the last word is never an old "down".

## Availability (time-weighted)

A report on the window `[W0, W1)` walks the stored checks in time order. Each check moves the
state by the rules above. The state lasts until the next check, but no longer than the stale limit.

- **Eligible:** healthy, degraded and down time. Degraded counts as up.
- **Excluded:** each pause and each maintenance window, from its start to its end. Time that two of them cover counts once. A pause that still lasts, and a maintenance window with a later end, count up to now.
- **Unknown:** time before the first check, time from the stale limit to the next check, and all time after now. The first failures of a new monitor are unknown too, until they reach the failure threshold.
- **The start of the window:** the report also reads the checks before `W0`: the last 100, and more until they settle the state at `W0`. When the stored checks do not go back far enough for that, the report starts from the first one, as for a new monitor.
- **Collector errors** do not count: the report reads the checks as if these were missing.
- **After a resume:** the state from before the pause still counts up to its stale limit. After that, time is unknown until the next check.
- `availability = up / (up + down)`. Unknown and excluded time are in neither. With no eligible time, or an empty window, availability is null and the tier is `n/a`.
- The report also gives `unknown_ns`, `excluded_ns` and `observed_coverage`, which is `(up + down + excluded) / window`. Read the coverage first: 100% availability at 20% coverage says little.
- SLA tiers 99.5 / 99.9 / 99.99 / 99.999 / 100%: compared in whole nanoseconds, so rounding can never lift a result into a better tier.
- **The edges of a downtime are late.** It starts at the check that reaches the failure threshold, and ends at the one that reaches the recovery threshold. The failures before the start count as up. With the default thresholds the start is 2 to 3 intervals late, and the end 1 to 2.

**A report reaches back 7 days.** The state needs the raw checks, and netwatch keeps those for
8 days. A longer window is allowed: the time without checks is unknown, and the coverage shows
it. A 30-day report has a coverage of 27% at most, unless a pause or maintenance covers older
time. The latency buckets go back further, but they hold no order of the checks, so they cannot
give the state.

**A report reads old checks with the settings of now.** netwatch keeps no history of the
interval or the thresholds. A change of the monitor or of its group therefore changes the
report on the time before it:

- **A shorter interval** lowers the stale limit. The old checks are then too far apart, and the time between them turns unknown. After a change from 5m to 1m, 3 of each 5 old minutes are unknown.
- **A longer interval** raises the stale limit. An old gap in the checks can then count as the state before it.
- **Other thresholds** move the start and the end of an old downtime, or make or remove one. Incidents that are already stored do not change.

**Cost:** time and memory grow in step with the number of checks. A 7-day report of a monitor
with a 10 s interval reads 60,480 checks. It takes about 0.25 s, and holds about 25 MB while
it runs.

## Worked timeline example

Window 10:00–10:15 (UTC), asked for at 10:14. Interval 1m, fail=3, recover=2, stale limit 2m.

| Time | Event | State after | Counts as |
|---|---|---|---|
| 9:58 | OK | healthy | before the window |
| 9:59 | fail | healthy (1/3) | before the window |
| 10:00 | fail | healthy (2/3) | up |
| 10:01 | fail | **down** | down |
| 10:02 | OK | down (1/2 recover) | down |
| 10:03 | OK | **healthy** | up |
| 10:04 | OK | healthy | up |
| 10:05 | OK; maintenance starts, planned to 10:08 | healthy | excluded |
| 10:06 | OK, the last check before the pause | healthy | excluded |
| 10:06:30 | pause | no checks | excluded; until 10:08 it overlaps the maintenance and counts once |
| 10:09:30 | resume | stale since 10:08 | unknown |
| 10:10 | OK | healthy | up |
| 10:11 | OK, then the daemon stops | healthy | up |
| 10:13 | stale limit of the last check | stale | unknown |
| 10:14 | now | | unknown, to the end of the window |

Result: up 6m (10:00–10:01, 10:03–10:05, 10:10–10:13), down 2m (10:01–10:03), excluded 4m30s (10:05–10:09:30), unknown 2m30s (10:09:30–10:10, 10:13–10:15). Availability = 6 / 8 = 75% (tier <99.5%); coverage = 12.5 / 15 = 83.3%. The first case of `TestTimelines` in `internal/avail` checks these numbers.

Loss example (spread 5): sent=5, ok=3, timeouts=2 → loss=40%, RTTs for 3 successes only; the outcome is **degraded** because loss is in (0,100%).

## History / rollups

- Raw observations are kept **8 days**, so that a 7-day availability report also finds the checks just before its window. **1-minute** buckets are kept **30 days**, and **15-minute** buckets **400 days**. Bucket windows are UTC.
- The store keeps each pause and each maintenance window with its start and end, for **400 days** after it ends. 0.1.0 kept only the current one: an upgrade takes the time of the monitor's last change as its start.
- A bucket keeps sent, OK and lost counts, the RTT sum, min and max, the sample count, and a log2 histogram of 64 slots.
- Mean = RTT sum / OK; loss = lost / sent. A zero divisor gives 0. P50, P90 and P95 come from the histogram, from successful replies only. Each is the midpoint of its slot, so it is within a factor of 2 of the true value.
- Each stored observation adds to its 1-minute bucket, but a collector error does not: the target lost nothing. When the 15-minute bucket of that window already exists, the write adds to it too, in the same transaction. A late write after compaction therefore still counts.
- Each hour the daemon runs the retention job. It reclaims the spool, and then purges old rows. Before it deletes 1-minute buckets, it builds the 15-minute bucket of each window that ended 2 minutes ago or more and has none. So a downtime longer than 30 days loses no 15-minute history. It never builds a bucket again that is there already.
- A result that waited in the spool counts as a new one does, once, with the time of its check: in the history, the buckets, the availability, the alert state and the incidents (see `docs/SPOOL.md`).
- The SQLite store keeps times as fixed-width UTC text, so text order is time order. PostgreSQL keeps `TIMESTAMPTZ`, with microsecond precision. Text sorts in byte order on both (`COLLATE "C"` on PostgreSQL).
