# Roadmap

What is next, what is not done yet, and what is done.

## Next

- [ ] Publish 0.3.0, with SNMP checks and ping over IPv6.

## Not done yet

### Checks

- [ ] SNMP: several values in one check, limits such as "below 80", names in place of OIDs, and traps.
- [ ] When the server of netwatch has no IPv6, an IPv6 target counts as down.
- [ ] DNS over TLS and over HTTPS, and DNSSEC trust anchors. The DNS check reads `/etc/hosts`
  before DNS, as Go's resolver does.
- [ ] SSH checks that log in, with a host-key policy. The SSH check wants `SSH-` as the first
  line, where RFC 4253 allows other lines before it.
- [ ] The HTTP check uses the proxy environment variables.
- [ ] Only the ICMP and SNMP checks use a monitor's `ip_family`. The other checks store it and take
  any address.

### Scheduling and availability

- [ ] Availability reports longer than 7 days. Raw checks are kept 8 days, and older time is
  unknown. A stored total of up, down, unknown and excluded time for each hour, written before
  the raw checks go, would give 30-day and yearly reports. Until then the web UI shows 24 hours
  and 7 days only.
- [ ] A history of the interval and the thresholds. A report reads old checks with the settings
  of now, so a shorter interval turns old time unknown, and a longer one can hide an old gap.
- [ ] A spread check holds a worker for most of its interval. With as many spread monitors as
  workers (64 by default), other checks wait.
- [ ] The missed work of a check that waits for a worker counts only when that check starts. A
  check-now, a pause or a restart that comes first loses it.
- [ ] The scheduler reads all monitors, groups and targets from the database five times a second.
  With 1,000 monitors on SQLite the idle daemon uses about 5% of one CPU core. Measure again
  (`BenchmarkTick`) before a much larger number of monitors.
- [ ] When the database hangs, and does not refuse, the first results wait up to 15 seconds for it.
  Their monitors run no check in that time.

### Storage

- [ ] Spool segment files. A reclaim copies all the results that wait, new results wait for that
  copy, and the disk needs room for it. That is slow for a spool of gigabytes. The index of the
  waiting results takes about 200 bytes of memory for each.
- [ ] Results go into the database one at a time. SQLite took about 300 a second on a server's
  shared disk, so a backlog of 100,000 results takes 5 to 6 minutes.
- [ ] While a full spool drains after a long outage, a monitor with older results that wait can
  lose its new ones, until half of the log is stored. A new result is also lost when the spool
  takes nothing and the database is down too.
- [ ] One refused record holds the newer results of its monitor, and so its notices, for 10
  minutes. A restart starts that time again.
- [ ] A record whose error always names a fault of the database, such as a damaged page, is never
  set aside. It holds its monitor and the checkpoint until the database is repaired.
- [ ] A daemon that starts while the database is down exits, and does not wait for it. A start that
  finds the PostgreSQL locks of a lost 0.1.0 daemon exits after 90 seconds, and again at each
  restart, until the server drops them. From 0.2.0 on, a lost daemon leaves no lock for longer than
  60 seconds.
- [ ] A SIGTERM does not end the opening of a SQLite database, such as a long upgrade.
- [ ] Two daemons on one database. The lock on the spool stops a second daemon with the same
  spool, on Linux only. Nothing stops two daemons with their own spools on one PostgreSQL database.
- [ ] Resolved incidents, and notices that were delivered or given up, are never purged.
- [ ] The hourly clean-up reads the times of all 1-minute buckets of 30 days, one monitor at a time:
  about 27 ms for each on SQLite, so about half a minute an hour for 1,000 monitors (computed from
  20).
- [ ] Latency buckets that 0.1.0 wrote still count the checks that netwatch could not run as lost.
  They go when their time is over: 30 days for the 1-minute buckets, 400 days for the 15-minute ones.
- [ ] A power loss during a sync is not tested.

### API and clients

- [ ] Show dead-lettered notifications to an operator.
- [ ] A channel gets at most 50 notices a minute, so 1,000 monitors that fail at once take 20 minutes
  for each channel.
- [ ] A monitor that goes from degraded to down while the database is down gets its second notice
  with the time of its last result, not the time it went down.
- [ ] Notification channels in the CLI and the web UI: only the API sets them up.
- [ ] Tokens, status pages and import in the web UI. In the CLI: incidents, and lists of the tokens
  and the status pages. `status-page create` takes monitor IDs only, not names or a group.
- [ ] The CLI over HTTPS with a self-signed certificate (a CA file).
- [ ] TUI: add, edit, history, maintenance and groups.
- [ ] Import that changes a monitor or a group that exists: such a row is skipped now. Group rows
  take no tags. An import is not one transaction: one that is stopped keeps the rows it has
  stored, and a second run adds the rest.
- [ ] While the database holds a bad group, which only a direct change of the database can make,
  every change of a group is refused unless it repairs one.
- [ ] Live updates that send only what changed. They send the whole status list every 2 seconds:
  89 KB for 200 monitors. All streams and public pages share one read of the database a second.
- [ ] A latency bucket of an hour or more. The 30-day chart reads up to 2,880 buckets, again each
  minute while the page is open.
- [ ] The web UI keeps its token in localStorage, which every page of the same host name can read
  (`docs/TLS.md`).
- [ ] The web UI does not show `spool_waiting` or `database_down`.
- [ ] The public status page is a plain dark list, with no light theme, no groups and no time of
  the last check.
- [ ] `netwatch add` waits for the first check. For a spread monitor that takes most of an
  interval, up to 15 minutes.
- [ ] Heatmaps and SLA tier views beyond the strip of the last 30 checks.

### Releases

- [ ] `update --apply` refuses a release without `SHA256SUMS`.
- [ ] Version compare that knows pre-release suffixes.
- [ ] Signed releases, published from CI.
- [ ] The licenses of the Go modules inside the executable are not in the release files.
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
- [x] **0.1.0 published** (2026-12-21).
- [x] **Edit, delete, and collection you can trust in an outage** (2026-12-29): edit and delete in
  every client but the TUI, a new web UI, availability from the full history of pauses, results of
  an outage that count, fair turns for the checks, JSON errors, and one SQL layer for SQLite and
  PostgreSQL. The list is in `CHANGELOG.md`.
- [x] **0.2.0 published** (2026-12-29).
- [x] **SNMP checks and ping over IPv6** (2026-12-29).
