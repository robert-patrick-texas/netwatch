# Status record

| Field | Value |
|---|---|
| Requirements | README + docs/ARCHITECTURE.md (full product table → M4) |
| Current milestone | **M2 — Trustworthy collection** |
| Implementation | M1 + spread probes, RFC3550 jitter, time-weighted SLA, 1m/15m rollups + retention, capacity spool (CRC/seq/contiguous checkpoint/reclaim), Postgres store parity |
| Tests | `go test ./...` (avail, rollup, spool, store contracts SQLite+PG, spread); `./scripts/smoke.sh` (incl. spread/buckets/avail + kill -9 replay) |
| Independent review | Pending after M2 commit |
| Deferred | Auth/roles, Unix socket peer cred, full probe/notify matrix, packaging release (M3–M4) |

## M2 acceptance checklist

- [x] Spread polling (N probes / window); partial window `never_attempted`; degraded on partial loss
- [x] RFC 3550 interarrival jitter in nanoseconds on successful RTTs
- [x] Time-weighted availability; paused/maint excluded; degraded=up; SLA tiers never round up
- [x] MarkStale on status (2× interval)
- [x] 1m / 15m latency buckets with mergeable log2 hist → P50/P90/P95; retention purge
- [x] Spool capacity (default 4 GiB), CRC frames, contiguous checkpoint, torn-tail truncate, reclaim
- [x] Postgres adapter + shared store contract tests (`NETWATCH_TEST_PG`)
- [x] Daemon `--pg-dsn`, `--spool-dir`, `--spool-capacity`; CLI `--spread-n`, `avail`, `buckets`
- [x] Smoke: spread check, buckets, avail, kill -9 + restart history

## M1 acceptance checklist

- [x] Daemon starts; CLI adds local HTTP fixture + ICMP target
- [x] Real observations in SQLite; visible in web + TUI
- [x] Failure, recovery, pause/resume, daemon restart
- [x] Primary-group interval inheritance (unit + integration)
- [x] Bounded scheduling + minimal spool on write path
- [x] First observation < 5 minutes; unproven durability called out

## Evidence (this environment)

- Toolchain: Go **1.26.0**
- Static binary: `CGO_ENABLED=0`
- ICMP: requires `setcap cap_net_raw+ep` or root
- Postgres: local `postgres://netwatch:netwatch@127.0.0.1:5432/netwatch?sslmode=disable`

## Unproven durability (do not claim)

- Power-loss mid-fsync (hardware)
- Sustained 4 GiB spool fill under production load
- Full maint/pause timeline history across restarts (approx. from current flags)

## M2 vs full architecture

| Item | M2 behavior | Planned |
|---|---|---|
| Unix socket RPC | HTTP loopback only | M3 local sock + peer cred |
| Auth / roles | None (loopback trust) | M3 |
| Notify / multi-probe matrix | HTTP/ICMP/TCP only | M3–M4 |
