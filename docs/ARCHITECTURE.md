# netwatch architecture

**Toolchain:** Go 1.27 (`go.mod`). **Target:** Ubuntu 26.04 LTS. The name and the license are in
`docs/DECISIONS.md` (D1, D2).

## The product in one sentence

One static Linux executable runs a daemon that checks targets, stores what it sees durably, and
serves the same operations to a command line, a terminal UI, a web UI and a REST API, for a NOC
and for outage triage.

## Process model

```
┌────────────────────────────────────────────────────────────────┐
│                  netwatch daemon (one process)                 │
│  scheduler ──► probes ──► spool (append) ──► store             │
│                                     (SQLite or PostgreSQL)     │
│  app.Service: authorize, change, query                         │
│       ▲                                                        │
│  REST API, SSE and the web UI, on HTTP(S) and the Unix socket  │
└────────────────────────────────────────────────────────────────┘
          ▲                               ▲
   netwatch CLI                      netwatch tui
 (Unix socket or HTTP)            (Unix socket or HTTP)
```

- **The daemon owns** scheduling, durable writes, authorization and the configuration.
- **The clients are thin.** The CLI calls the daemon's API over the Unix socket
  (`NETWATCH_SOCK`) or HTTP (`NETWATCH_URL`). The TUI does the same.
- **Context:** every probe and database call takes a `context.Context`. A pause lets a
  check in progress end. A shutdown cuts a spread check short, and drops the result of a single
  check in progress. A check's deadline is the smaller of its interval
  and its timeout. The store owns SQL transactions; the spool owns the append log.

## Entity relationships

```
Group (tree) 1──* Group
Group 1──* Monitor (primary policy group)
Group *──* Monitor (display memberships)
Host 1──* Endpoint
Endpoint 1──* Monitor
Monitor 1──* Observation
Monitor 1──* Incident
Monitor 1──* Exclusion (one pause, or one maintenance window)
Monitor has AlertState, Pause, Maintenance (independent of collector health)
```

- **Host** = identity (name, tags). **Endpoint** = resolvable address/URL + IP family preference. **Monitor** = one endpoint + one check type + parameters + primary group.
- Stable ULIDs survive renames/moves.
- Policy scalars: monitor override → nearest configured ancestor → global default. Tags: union. Notification destinations: merge with explicit disable/replace (M3). A write that makes a cycle is refused. A cycle found in the database is cut, so that every monitor keeps running.

## Measurement (summary)

| | |
|---|---|
| Interval | 10s, 30s, 1m (default), 5m, 10m, 15m |
| Spread | N probes in each interval; stores sent, ok, timeouts and the RTTs of successful probes only |
| States | healthy, degraded, down, unknown, stale; pause, maintenance and collector health kept apart |
| Availability | time-weighted over observed states; coverage, unknown and excluded time reported beside it |
| History | 1-minute buckets for 30 days, 15-minute buckets for 400 days, mergeable latency histograms for P50, P90 and P95 |

The details, with a worked timeline: `docs/MEASUREMENT.md`.

## Spool (summary)

A probe result is appended to the spool, then written to the database, then marked as stored
(the checkpoint); only stored frames are reclaimed. `Accept` returns before the background sync
(once a second), so the unsynced tail is at risk on a power loss. The default capacity is 4 GiB.
When the spool is full, it refuses new records and reports it. Such a result goes straight to
the database when no older one of its monitor waits, and is lost when the database is down too.

The scheduler records every result in one step (`internal/schedule/record.go`): a new one, and one
that waited while the database was down. The row, the bucket, the alert state, the incident and
the notices are one transaction (`Store.InTx`). The results of a monitor stay in order. A result
that the database refuses is set aside in a file, and does not block the others. The details:
`docs/SPOOL.md`.

## Packages

```
cmd/netwatch/   the entry point: daemon, tui, and the CLI commands
internal/
  api/          the versioned REST API, SSE, public status pages, metrics
  app/          Service: the operations every client uses
  auth/         tokens, roles, and the Unix socket's peer check
  avail/        time-weighted availability and SLA tiers
  backup/       backup and restore of the data directory
  buildinfo/    the name and the version
  cli/          the command line
  clock/        the wall and monotonic clock, and a fake for tests
  config/       YAML and JSON import
  daemon/       starts the store, spool, scheduler and listeners
  domain/       entities, IDs, states, observations and transitions
  netutil/      address helpers
  notify/       webhook, ntfy and SMTP notifications, through an outbox
  policy/       the group tree and the settings it passes down
  probe/        the checks: http, icmp, tcp, tls, dns, ssh, snmp, and spread
  proxytrust/   X-Forwarded-For, from trusted proxies only
  rollup/       1m and 15m latency buckets and their histograms
  schedule/     the scheduler, and the run of one check
  spool/        the append log and its checkpoint
  store/        the Store interface; one SQL layer for SQLite (the default) and PostgreSQL
  tlsutil/      the self-signed certificate
  tui/          the terminal UI
  update/       the update check and apply
  web/          the embedded web UI
```

### The web UI

`internal/web/static` holds plain HTML, CSS and ES modules: no framework and no build step.
The page loads nothing from another site.

| File | What it holds |
|---|---|
| `app.js` | the start: sign-in, live data, groups, warnings and routes (`#/`, `#/monitor/<ID>`, `#/groups`) |
| `api.js`, `live.js` | the API calls, and the live stream with its reconnects |
| `model.js` | the last status rows, and the rules on them, such as what counts as a problem |
| `overview.js`, `monitor.js`, `groups.js` | one page each |
| `chart.js` | the latency chart |
| `actions.js`, `forms.js`, `dialog.js` | what a user can change |
| `dom.js`, `format.js`, `theme.js` | helpers, how values read, and the theme |

- **Every address is relative,** so the UI works under a path prefix (`docs/TLS.md`).
- **API text becomes text nodes only,** never markup. `dom.js` makes every element.
- **The token goes in a header.** The page reads the live stream with `fetch`, because an
  `EventSource` would need the token in its address.
- **An update changes only what is different,** so it keeps the focus, the scroll position and
  an open menu.

`make test-web` runs it in a real browser, behind nginx.

## Interfaces

```go
// Probe runs one check. The caller sets the deadline through ctx.
type Probe interface {
    Type() domain.CheckType
    Check(ctx context.Context, spec domain.MonitorSpec) (domain.Observation, error)
}

// Store holds the inventory, the results and the operations data
// (internal/store/store.go has the full list). Each statement is written once;
// a small dialect holds what differs between SQLite and PostgreSQL.
type Store interface {
    Migrate(ctx context.Context) error
    InTx(ctx context.Context, fn func(Store) error) error
    ApplyObservation(ctx context.Context, obs domain.Observation) (bool, error)
    // ... inventory, pause and maintenance, results, history, tokens, incidents, notifications, status pages
}

// The spool sits before the store (internal/spool).
func (s *Spool) Accept(ctx context.Context, obs domain.Observation) error
func (s *Spool) Waiting() []Waiting // the results that are not committed, oldest first
func (s *Spool) Read(id domain.ObservationID) (domain.Observation, bool, error)
func (s *Spool) Commit(id domain.ObservationID)
func (s *Spool) SetAside(obs domain.Observation, reason error, at time.Time) error
```

`app.Service` is the only way the API, and so every client, changes or reads state.

## Trust boundaries

| Boundary | Trust | Controls |
|---|---|---|
| Unix socket | local operator | file mode 0660; a peer with the daemon's user ID is admin (`SO_PEERCRED`) |
| HTTP API | remote | loopback by default; tokens with roles; `--require-auth`; TLS modes (`docs/TLS.md`); all public pages and live streams share one read of the database a second |
| Probe traffic | untrusted targets | timeouts; no credentials or custom headers sent to another host, or in clear text, on a redirect; what a target sends is cut and cleaned |
| Import | admin | checked, with a preview |
| Spool and database files | daemon user | the owner and the group only (0640), in a directory of mode 0750 |

## Stages and decisions

What is done and what is next: `docs/ROADMAP.md`. The decisions, with their reasons:
`docs/DECISIONS.md`.
