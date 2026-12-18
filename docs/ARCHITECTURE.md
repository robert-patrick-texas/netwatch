# Netwatch — Architecture (M0)

**Provisional binary name:** `netwatch` (change via `Makefile` `BINARY` and module path comment in `go.mod`).  
**License:** Apache-2.0 (provisional; change before public release if the owner prefers otherwise).  
**Toolchain:** Go 1.22.2 (pinned to host stable). Target was Ubuntu 26.04 LTS; build host is Ubuntu 24.04.5 — same packaging assumptions apply.

## One-sentence product

A single static Linux binary that runs a local collector daemon, stores observations durably, and exposes the same operations over a Unix-socket CLI, SSH TUI, and embedded web/API for NOC and outage triage.

## Process model

```
┌─────────────────────────────────────────────────────────────┐
│                     netwatch (one process)                    │
│  scheduler ──► probes ──► spool (append) ──► store (SQLite) │
│       ▲                         │                             │
│       │                    checkpoint/replay                  │
│  app.Service (authorize + mutate + query)                     │
│       ▲──────────┬──────────┬──────────┐                      │
│      CLI        TUI        REST/SSE   Web (embedded)         │
│   (unix sock) (unix sock) (loopback HTTPS / sock)             │
└─────────────────────────────────────────────────────────────┘
```

- **Daemon owns** scheduling, durable writes, authorization, and config state.
- **Clients** are thin: they call `app.Service` over the local Unix socket (default) or authenticated HTTP.
- **Context:** every probe and DB op takes a `context.Context`. Scheduler cancels in-flight work on pause/shutdown. Probe deadlines are independent of interval. Transactions are owned by the store layer; spool owns append durability.

## Entity relationships

```
Group (tree) 1──* Group
Group 1──* Monitor (primary policy group)
Group *──* Monitor (display memberships)
Host 1──* Endpoint
Endpoint 1──* Monitor
Monitor 1──* Observation
Monitor 1──* Incident
Monitor has AlertState, Pause, Maintenance (independent of collector health)
```

- **Host** = identity (name, tags). **Endpoint** = resolvable address/URL + IP family preference. **Monitor** = one endpoint + one check type + parameters + primary group.
- Stable ULIDs survive renames/moves.
- Policy scalars: monitor override → nearest configured ancestor → global default. Tags: union. Notification destinations: merge with explicit disable/replace (M3). Cycles rejected.

## Measurement (summary)

| Interval | 10s, 30s, 1m (default), 5m, 10m, 15m |
| Spread | N probes/window; store sent/ok/timeout + successful RTTs only |
| States | healthy, degraded, down, unknown, stale; pause / maintenance / collector health separate |
| Availability | time-weighted over eligible observed states; report coverage, unknown, excluded |
| History | 1m × 30d; 15m buckets to 400d; mergeable latency dist for P50/P90/P95 |

Worked timeline (loss / downtime / maintenance / unknown): see `docs/MEASUREMENT.md`.

## Spool contract (summary)

Append → durable accept (fdatasync group ≥1/s) → DB commit → checkpoint → reclaim committed only. Default capacity 4 GiB. Unsynced tail at risk. At capacity: preserve backlog, refuse new durable accept, surface gap. See `docs/SPOOL.md`.

## Package layout

```
cmd/netwatch/           main (daemon|cli|tui|version)
internal/
  buildinfo/            BINARY name, version
  domain/               entities, IDs, states, observation schema
  policy/               group tree + effective settings
  app/                  application API (shared ops)
  schedule/             bounded workers, phase offsets, no overlap
  probe/                MonitorProbe interface + http/icmp/tcp
  spool/                append log + checkpoint
  store/                Store interface; sqlite (default); postgres stub
  api/                  versioned REST + SSE
  cli/                  cobra-style commands, JSON, exit codes
  tui/                  bubbletea SSH-friendly UI
  web/                  embedded static UI
  health/               liveness, readiness, collector degradation
  clock/                injectable wall + monotonic
testdata/               fixtures
docs/                   architecture, status, decisions, contracts
```

## Interface boundaries

```go
// Probe runs one check. Caller owns deadline via ctx.
type Probe interface {
    Check(ctx context.Context, spec domain.MonitorSpec) (domain.Observation, error)
}

// Store is the acknowledgment boundary after spool durable accept.
type Store interface {
    ApplyObservation(ctx context.Context, obs domain.Observation) error
    // ... CRUD for hosts/endpoints/monitors/groups
}

// Spool is ahead of Store. Accept is durable; Commit marks DB-acked IDs.
type Spool interface {
    Accept(ctx context.Context, obs domain.Observation) (domain.ObservationID, error)
    Commit(ctx context.Context, ids []domain.ObservationID) error
    Replay(ctx context.Context, from domain.Checkpoint) (<-chan domain.Observation, error)
}

// Service is the only mutation/query surface for CLI/TUI/API/web.
type Service interface {
    AddMonitor(ctx context.Context, req AddMonitorRequest) (MonitorView, error)
    ListStatus(ctx context.Context, q StatusQuery) ([]StatusRow, error)
    Pause/Resume/SetMaintenance/...
}
```

**Transaction ownership:** `Service` starts logical ops; `Spool.Accept` owns fsync; `Store` owns SQL transactions; scheduler never holds DB transactions across probes.

## Threat boundaries (M0 sketch)

| Boundary | Trust | Controls (M1 minimal → M3/M4 full) |
|---|---|---|
| Unix socket | local operator | filesystem mode 0660, optional peer cred |
| HTTP API | remote | loopback default; auth tokens M3 |
| Probe egress | untrusted targets | timeouts, no credential forward on redirect (M3) |
| Config import | operator | validated txn + preview (M3) |
| Spool/DB files | daemon user | directory perms; no world-writable |

## Milestone backlog

| Gate | Focus |
|---|---|
| **M0** | This document + contracts + shared types |
| **M1** | Daemon + CLI add HTTP/ICMP + SQLite history + web + TUI + pause/resume/restart + group interval + bounded scheduler + minimal spool |
| **M2** | Spread, SLA math, retention, spool limits, crash recovery, Postgres parity ✅ |
| **M3** | Probe/notify matrices, auth, status pages, SSE, import, parity matrix ✅ |
| **M4** | Packaging, TLS modes, backup/restore, benchmarks, hardening ✅ |

## Open decisions (assumptions locked for M1)

1. **Binary name** `netwatch` — reversible (rename cost: Makefile + imports + docs).
2. **SQLite via `modernc.org/sqlite`** — pure Go, static-friendly; Postgres via `pgx` (`--pg-dsn`) shares the same store contracts (M2).
3. **ICMP** requires `CAP_NET_RAW` or root when `ping_group_range` excludes the user — document; M1 smoke uses HTTP fixture + ICMP when permitted.
4. **Default listen:** Unix socket `$XDG_RUNTIME_DIR/netwatch.sock` + HTTP `127.0.0.1:19850`.
5. **License Apache-2.0** until owner says otherwise.
