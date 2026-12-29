# Changelog

## Unreleased

### Fixed

- **Docs:** the table in `docs/PARITY.md` has one column, a row for each operation, so GitHub
  shows it whole. Two rows were wrong there: "Pause / resume" had its values in the wrong
  columns, and "Buckets" lost its default time.

## 0.1.0 - 2026-12-21

The first release of netwatch: a network availability monitor in one Go executable for
Ubuntu 26.04 LTS. A review of the code and the docs before this release added tests to every
package and fixed what the tests found.

### What it does

- A daemon checks targets over HTTP, ICMP, TCP, TLS, DNS and SSH, every 10 seconds to 15
  minutes, with one probe or several spread over each interval.
- Results go to a spool on disk, then to SQLite (built in) or PostgreSQL, so a database outage
  loses nothing that was spooled.
- States: healthy, degraded, down, unknown and stale, with fail and recover thresholds.
  Availability is weighted by time and compared with SLA tiers that never round up.
- History: 1-minute buckets for 30 days and 15-minute buckets for 400 days, with latency
  percentiles.
- A REST API with live updates (SSE), a web UI, a command line and a terminal UI.
- Tokens with three roles (viewer, operator, admin), public status pages, and notifications by
  webhook, ntfy, Slack, Discord, Telegram and email, with retries.
- TLS from files, a self-signed certificate or ACME; backup and restore; an update check and
  apply; readiness and Prometheus metrics.
- A .deb, an install tarball, a static binary and a container image.

### Found and fixed by the review

- **Scheduler:** a monitor whose interval grew never ran again, and a clock that stepped back
  stalled every monitor. Missed work is counted once, and a full worker pool retries.
- **Probes:** a failed check no longer stores a round-trip time. Custom headers and cookies are
  not sent to another host on a redirect. Each check's deadline is the smaller of its interval
  and its timeout.
- **Storage:** `restore --force` read the archive only after it had deleted the data. A torn
  spool header could stop the daemon from starting. A failed write could stall the spool for
  good. SQLite times sorted wrongly within a second. Each observation reaches its 1-minute
  bucket once, also when it is replayed. Backup refuses to run while the daemon runs.
- **Access:** behind a reverse proxy, any remote client was admin until the first token existed;
  forwarded requests no longer get that bootstrap, and neither does DNS rebinding. Tokens in a
  URL work only on the event stream.
- **Update:** a checksum file named `SHA256SUMS` was not used. Downloads have a size and time
  limit, and the binary is never missing during an apply.
- **Notifications:** an SMTP server that stalled kept a goroutine forever. Saving a channel with
  its redacted `***` secrets overwrote them.
- **Clients:** the TUI sent no token, so it failed once the first token existed. A mistyped CLI
  flag no longer runs the command anyway, and failed import rows set the exit code.
- **Packaging:** the install tarball could replace `/lib` on a merged-/usr system. The service
  now starts again after an upgrade of the .deb. The daemon deleted any file at its socket path.

### Known limits

- ICMP checks are IPv4 only, and need `net.ipv4.ping_group_range` or `CAP_NET_RAW`.
- `netwatch update --check-only` reads GitHub's releases; while the repository is private,
  GitHub answers 404. Use `--metadata-url`, or the .deb.
- No client edits or deletes a monitor yet.
- The CLI cannot reach a daemon that serves a self-signed certificate over HTTPS; use the Unix
  socket.
- A replayed observation does not change the alert state.
- With PostgreSQL, `netwatch backup` does not hold the database: use `pg_dump`.
- The rest is in `docs/ROADMAP.md`.
