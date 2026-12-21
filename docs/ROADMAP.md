# Roadmap

What is next, what is not done yet, and what is done.

## Next

- [ ] Publish 0.1.0: the tag and the GitHub release, with the files from `make dist`.

## Not done yet

### Checks

- [ ] SNMP checks (v1, v2c, v3).
- [ ] ICMP over IPv6.
- [ ] DNS over TLS and over HTTPS, and DNSSEC trust anchors. The DNS check reads `/etc/hosts`
  before DNS, as Go's resolver does.
- [ ] SSH checks that log in, with a host-key policy. The SSH check wants `SSH-` as the first
  line, where RFC 4253 allows other lines before it.
- [ ] Set a check's timeout (`timeout_ns`) from the API, the CLI and import.
- [ ] The HTTP check uses the proxy environment variables, and stops each request at 10 s.

### Scheduling and availability

- [ ] Keep the history of pause and maintenance windows. Availability now excludes only the
  latest maintenance window, and the whole report window while a monitor is paused.
- [ ] Fair turns when the worker pool is full: the order of the list decides who waits.
- [ ] A bad group tree in the database stops every monitor and logs an error 5 times a second.
- [ ] Export the scheduler's lag (`ScheduleLagNs`) beside missed work.
- [ ] Availability segments take O(n·m) time over up to 10,000 observations.

### Storage

- [ ] Replayed observations change the alert state.
- [ ] Spool segment files: replay and reclaim hold the uncommitted tail in memory, up to the
  capacity, and reclaim holds the lock while it rewrites.
- [ ] A rule for a frame that the database always refuses: today it blocks the checkpoint.
- [ ] A collector incident for an unclean restart (the daemon logs the bytes cut).
- [ ] `degraded` clears without a restart once the spool has room again.
- [ ] An index on `finished_at` for the hourly purge.
- [ ] SQLite settings (busy timeout, synchronous) on every connection.

### API and clients

- [ ] Edit and delete monitors and groups.
- [ ] Show dead-lettered notifications to an operator.
- [ ] The CLI over HTTPS with a self-signed certificate (a CA file).
- [ ] TUI: add, history, maintenance and groups.
- [ ] Refuse a bad `from`, `to` or `window`; send JSON errors as JSON; send empty lists as
  `[]`; refuse methods other than GET and POST on `/api/v1/groups`.
- [ ] Create the socket with a mode of 0660 from the start, not after a chmod.
- [ ] Heatmaps and SLA tier views beyond the waffle strip.

### Releases

- [ ] `update --apply` refuses a release without `SHA256SUMS`.
- [ ] Version compare that knows pre-release suffixes.
- [ ] Signed releases, published from CI.
- [ ] ACME tested against a public name on port 443.

## Done

- [x] **M1, a working vertical slice:** the daemon, the CLI, HTTP and ICMP checks, SQLite
  history, the web UI, the TUI, pause and resume, intervals by group, a bounded scheduler and
  a minimal spool.
- [x] **M2, trustworthy collection:** spread probes, SLA math, retention, spool limits, crash
  recovery, and PostgreSQL.
- [x] **M3, operations:** tokens and roles, TLS, DNS and SSH checks, notifications, incidents,
  public status pages, live updates (SSE), import, and the parity matrix.
- [x] **M4, packaging:** systemd, a `.deb`, a container image, TLS modes, backup and restore,
  updates, readiness and Prometheus metrics, and a benchmark.
- [x] **Adopted** (2026-12-20): Go 1.27, the newest dependencies, `make check`.
- [x] **The review before 0.1.0** (2026-12-20): tests for every package, and the fixes in
  `CHANGELOG.md`.
