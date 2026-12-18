# Status record

| Field | Value |
|---|---|
| Requirements | README + docs/ARCHITECTURE.md (full product table → M4) |
| Current milestone | **M2 — Trustworthy collection** (complete after review fixes) |
| Implementation | M1 + spread probes, RFC3550 jitter, time-weighted SLA, 1m/15m rollups + retention, capacity spool (CRC/seq/contiguous checkpoint/reclaim), Postgres store parity |
| Tests | `go test ./...` + race (SQLite+PG contracts); `./scripts/smoke.sh` (spread/buckets/avail + kill -9; with/without `cap_net_raw`) |
| Independent review | `453c92a`: **PASS WITH NOTES** (after FAIL on `281e627` + must-fixes) |
| Deferred | Auth/roles, Unix socket peer cred, full probe/notify matrix, packaging release (M3–M4) |

## M2 acceptance checklist

- [x] Spread polling (N probes / window); partial window `never_attempted`; degraded on partial loss
- [x] RFC 3550 interarrival jitter in nanoseconds on successful RTTs
- [x] Time-weighted availability; paused/maint excluded; degraded=up; SLA tiers never round up
- [x] MarkStale on status (2× interval)
- [x] 1m / 15m latency buckets with mergeable log2 hist → P50/P90/P95; retention purge; Compact15m overwrite-idempotent
- [x] Spool capacity (default 4 GiB), CRC frames, contiguous checkpoint, torn-tail / zero-tail truncate, reclaim, nextSeq ≥ checkpoint
- [x] Postgres adapter + shared store contract tests (`NETWATCH_TEST_PG`)
- [x] Daemon `--pg-dsn`, `--spool-dir`, `--spool-capacity`; CLI `--spread-n`, `avail`, `buckets`
- [x] Smoke: spread check, buckets, avail, kill -9 + restart history
- [x] Availability JSON encodes empty eligible as `null` (not empty body)

## Review trail

1. `281e627` — **FAIL** (nextSeq after reclaim; Compact15m double-count + skipped windows; NaN JSON empty body; zero torn-tail Open fail)
2. `453c92a` — must-fixes; **PASS WITH NOTES**
3. Follow-ups after PASS WITH NOTES: all-zero log at offset 0 opens as empty; retention compact is data-driven from existing 1m buckets (survives multi-day downtime)

## Residual notes (non-blocking)

- Stuck spool checkpoint if DB apply fails mid-stream (no background retry)
- Replay does not rebuild rollups/alert state from spool alone
- Availability reads at most 10k observations
- Coarse log2 midpoint percentiles; tiny tier float epsilon edge cases
- `Reclaim` does not fsync before rename
- Compact15m only runs for completed windows missing a 15m bucket (skips already compacted)
- Rare race: observation finishing at a 15m boundary may land in 1m after that 15m bucket was built (grace period → M3)

## Unproven durability (do not claim)

- Power-loss mid-fsync (hardware)
- Sustained 4 GiB spool fill under production load

## M2 vs full architecture

| Item | M2 behavior | Planned |
|---|---|---|
| Unix socket RPC | HTTP loopback only | M3 local sock + peer cred |
| Auth / roles | None (loopback trust) | M3 |
| Notify / multi-probe matrix | HTTP/ICMP/TCP only | M3–M4 |
