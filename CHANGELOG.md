# Changelog

## 0.3.0 - 2026-12-29

SNMP checks, ping over IPv6, and a website for the documentation. An upgrade from 0.2.0 keeps all
data.

### Added

- **SNMP checks,** versions 1, 2c and 3. A check reads one value, the uptime unless you name another
  OID, and can compare it with the value that you expect: `--type snmp --param community=...`.
  Version 3 signs with MD5 or SHA and encrypts with DES or AES, also the way Cisco devices do.
  `docs/MEASUREMENT.md` has the parameters.
- **Ping over IPv6.** Before, an IPv6 target was an error. A name with both kinds of address still
  uses IPv4, unless its IP version is IPv6.
- **The licenses** of the Go modules inside the executable: `netwatch licenses` prints them, and the
  packages have them in `/usr/share/doc/netwatch/copyright`. The files of 0.1.0 and 0.2.0 lack them.
- **The documentation is a website:** <https://robert-patrick-texas.github.io/netwatch/>. `make docs`
  builds it, and each push to `main` publishes it.

### Changed

- **The latency of a ping** is that of the echo alone. Before, it held the DNS lookup of a target with
  a name, so such a monitor can show a lower latency from now on.
- **Dependencies:** the newest release of every module, and a new one, `github.com/gosnmp/gosnmp`.

## 0.2.0 - 2026-12-29

Edit and delete, a new web UI, and results that survive a database outage in full. An upgrade
from 0.1.0 keeps all data. Read "Changed" first if you have scripts that use the CLI or the API.

### Added

- **Edit and delete** monitors and groups, in the web UI, the API and the CLI: `netwatch show`,
  `edit`, `delete --yes`, and `group list|add|edit|delete`. An edit changes only the settings you
  give, and the next check uses them. `delete` without `--yes` says what would go, and deletes
  nothing.
- **More settings for a monitor:** timeout, failure and recovery thresholds, IP family and tags,
  when you add, edit or import it. The CLI takes 0 for the default, as the API does, also for
  `--spread-n`.
- **A secret stays with its server.** An edit that moves an HTTP target to another scheme, host or
  port gets 400 while the monitor keeps a stored `authorization`, `header` or `body`. Enter them
  again, or remove them.
- **A new web UI.** The overview counts the monitors by state, lists the problems first with their
  reason, and groups the rest. Filter it by text or by state. The strip beside each monitor shows
  its last 30 real checks; before, it repeated the current state.
- **A page for each monitor,** with its own address: availability for 24 hours and 7 days with how
  much of the time was measured, a latency chart, recent checks, incidents and settings.
- **The web UI fits more places:** a phone, a keyboard, a screen reader, the system's light or dark
  theme, and a path behind a reverse proxy, such as `https://example.com/netwatch/`.
  `docs/TLS.md` has a complete nginx example.
- **The history of each pause and maintenance window.** An upgrade starts it for a monitor that is
  paused or in maintenance.
- **A notice after a stop that was not clean,** to each notification channel, at most one in each
  hour of the clock. Health shows `unclean_start`.
- **Health and `/metrics` say more:** a database that is down (`database_down`), results that wait
  for it (`spool_waiting`) or that it refused (`spool_rejected`), how long the check that has
  waited longest has been due (`schedule_lag_ns`), and bad groups (`group_problems`).
- **The status list and the live stream** also give each monitor's group, tags and last 30 outcomes.
  `not_run` among them is a check that netwatch itself could not run.
- **`GET /api/v1/me`** gives the role of the caller.
- **README:** a new front page, a start in five minutes, and a tour with pictures. Its example
  monitors are well-known public services (`examples/public-services.yaml`). `make screenshots`
  takes the pictures from a running netwatch.

### Changed

- **Import deletes.** A row with `delete: true` now deletes the monitor or the group. 0.1.0 skipped
  such a row, so look at old import files before you use them again. A preview gives the same
  results as the import, and changes nothing.
- **`netwatch import` prints a line for each row.** For the answer in JSON, add `--json`.
- **The CLI prints errors as plain text on standard error,** not as JSON on standard output. The
  exit codes are the same.
- **Add, edit and import use the same rules.** They refuse a timeout longer than the interval, a TCP
  target with no host or no port, an HTTP target that is not a URL, and an unknown group.
- **API errors are always JSON,** with the right code. A wrong method gets 405, an unknown path or
  monitor 404, and a time, window or bucket kind that the API cannot read 400: before, it was
  ignored, and the answer was for another time. An empty list is `[]`, never `null`. A path with
  a slash at its end, such as `/api/v1/monitors/ID/pause/`, gets 404.
- **Names, targets, tags and IDs with a control character** get 400, and in an address 404.
- **A target takes no user name or password.** Use the `authorization` parameter. A target from
  0.1.0 that has one keeps working, and shows as `http://***@host/`.
- **The ntfy topic,** and an ntfy server address with a sign-in, now read `***`.
- **A write from a browser that sends no `Sec-Fetch-Site`** gets 403 when its `Origin` is another
  host or port. Behind a proxy on a port other than 443, pass on `Host $http_host` (`docs/TLS.md`).
- **`/api/v1/ready` gives 503 while the database is down,** not only when the spool is full.
- **A degraded monitor that goes down tells its channels:** one notice more, with the event `open`,
  the same `incident_id` and the state `down`.
- **The latency of a check with several probes** is the mean of its replies, in the status list
  (`last_rtt_ns`) and in each client. Before, it was the first reply.
- **The message of a failed HTTP check starts with the cause,** such as
  `dial tcp 192.0.2.10:443: connect: connection refused`. It no longer repeats the method and the
  URL. After a redirect to another server, it names that server.
- **The message of a check** is one line of 500 characters at most, with no control characters, so a
  target cannot write to your terminal. The SSH check reads 1,024 bytes at most.
- **The web UI asks for the token** and has a sign-out. It sends the token in a header, never in an
  address, so a bookmark of the page with `?token=` no longer signs in.
- **Raw checks are kept 8 days,** not 7, so that a 7-day report is complete. A longer report shows
  the older time as unknown and gives its coverage.
- **HTTP checks name themselves `netwatch/<version>`.** Go's default name got 403 from some sites,
  which then counted as down.
- **HTTP checks use the monitor's timeout.** They no longer stop each request at 10 seconds.
- **SQLite writes each result fully to the disk** before the spool lets go of it, so that a power
  loss does not take back stored results.
- **The first start after the upgrade** builds an index that the hourly clean-up uses. That takes
  about one second for two million results on a fast disk.
- **A token's last use** is written once a minute at most, not at each request.
- **The SQLite file is readable by its owner and group only.** A start corrects the file of an older
  version.
- **PostgreSQL:** netwatch uses 10 connections at most, and the locks of a daemon that is gone end
  after 60 seconds. A start that finds the locks of another session waits for up to 90 seconds, and
  then says so.
- **Dependencies:** the newest release of every module.

### Fixed

- **A database that hangs no longer stops the checks.** One dead connection could stop every check
  and every notice, while health said that all was well. No write waits without an end now, and a
  result is in the spool before it waits, so a crash does not lose it.
- **15-minute history stays whole.** The hourly clean-up overwrote about one in four 15-minute
  buckets with a part of its data when it became 30 days old. What 0.1.0 damaged does not come back.
  The clean-up is also about 9 times faster, and notices no longer wait for it.
- **After a database outage:** the results that waited now count. They go in by the time of each
  check, and open and end incidents at those times. A target that is still down gives one notice,
  with the time it went down.
- **During a database outage:** the checks go on, with the last known monitors, groups and targets.
- **One record that the database always refuses** no longer fills the spool. netwatch sets it aside
  in `rejected.jsonl` in the spool directory. A database that is down, locked, read-only or out of
  space never causes this.
- **A full spool,** or a disk that takes no writes: a new result goes straight to the database.
  Before, it was lost. A full spool makes room without waiting for the hourly job, and
  `spool_degraded` clears by itself.
- **A crash can no longer lose or double an incident or its notice.** Both are saved in the same step
  as the result that caused them.
- **A monitor that goes down in a pause or a maintenance window,** and is still down after it, gets
  its incident and its notice.
- **An incident that 0.1.0 left open for a healthy monitor** ends at the upgrade. It hid the next
  outage.
- **Notices arrive in order.** The end of an incident waits for the notice of its start, so the last
  word on a target that is up is never "down". A channel that does not answer holds up no other
  channel.
- **Slack, Discord, Telegram, ntfy and email notices** give the time of the event.
- **A check that netwatch itself could not run,** such as a ping without the right to send one, no
  longer counts as lost in the latency history.
- **An HTTP check drops its credentials** on a redirect from https to http.
- **A check now** goes on when its client leaves, and its result counts.
- **Availability reports** leave out every past pause and maintenance window, not only the latest
  one. They cover their whole window: before, a report read only the newest 10,000 checks, about 28
  hours at a 10 s interval. A monitor that was already down counts as down from the first moment.
  Time after now is unknown, and so are the first failures of a new monitor, until they reach the
  failure threshold.
- **A bad group in the database** (a cycle of parents, or a missing parent) no longer stops every
  monitor. netwatch ignores the bad link, keeps every check running, and logs the problem once.
- **When every worker is busy,** the check that has waited longest goes first. Before, the same
  monitors could wait forever.
- **The public status page** shows each state with its own mark and word. A monitor that is unknown,
  stale or paused no longer has a green dot. When the database fails, the page says that it is not
  available, not that it does not exist. However many people load it, it cannot slow down the checks:
  all public pages and live streams share one read of the database a second.
- **A failure of the database** gives 500 with a fixed text, and the cause is in the daemon's log.
  Before, a good token got 401 and a write got 400, as if the user were wrong.
- **A live stream ends when its token is revoked,** no longer holds up a stop of the daemon for 5
  seconds, and tells nginx not to buffer it.
- **`netwatch add`, `check` and `import`** wait for a spread check or a large import to end. They
  stopped after 15 seconds and reported a failure; an import then had stored only some of its rows.
- **The CLI refuses to follow a redirect of a write.** Before, a write to an address that redirects
  could look done when nothing had changed.
- **A failed add** leaves nothing behind in the database, and neither does a result that arrives
  after its monitor was deleted.
- **SQLite:** the busy timeout and the sync setting hold on every connection, not only the first.
- **SQLite:** a data directory with a `?` in its name works. 0.1.0 cut the path at the `?` and kept
  the database there, for example in `/data/what` for the directory `/data/what?x`. Move that file to
  `netwatch.db` in the data directory before the upgrade, or netwatch starts with an empty database.
- **PostgreSQL:** a NUL byte or bad UTF-8 in the answer of a target no longer makes the database
  refuse the result.
- **The spool directory is safer:** a second daemon on the same data directory refuses to start (on
  Linux), and a disk error while the spool opens no longer cuts results from it.
- **The Unix socket** has mode 0660 from its first moment.
- **The daemon closes a connection** that does not send its request headers within 10 seconds or its
  body within 30, or that is idle for 2 minutes.
- **The daemon stops at once.** It no longer waits for the timeout of a check, for a notification
  channel, or for a PostgreSQL lock at its start.
- **The log** names a database that cannot be read once, not five times a second.
- **The released files** no longer hold folder names of the computer that built them. The files of
  0.1.0 were built again from the same source on 2026-12-29 for the same reason, so their checksums
  changed.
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
