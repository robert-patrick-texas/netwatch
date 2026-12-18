# Status record

| Field | Value |
|---|---|
| Requirements | README + docs/ARCHITECTURE.md (full product table → M4) |
| Current milestone | **M1 — Working vertical slice** (complete after review fixes) |
| Implementation | Daemon, CLI, TUI, embedded web/API, SQLite, spool, HTTP/ICMP/TCP probes, group interval inheritance, pause/resume/maint, bounded scheduler |
| Tests | `go test ./...` (incl. schedule), asserting `./scripts/smoke.sh` (pass; blackhole ICMP + orphan group) |
| Independent review | `7457cd5`: **M1 PASS WITH NOTES** (smoke 3/3, 24-monitor cadence, raw+udp4 ICMP) |
| Deferred | Spread, SLA/rollups, spool capacity & crash-kill, Postgres, auth, full probe/notify matrix, packaging release (M2–M4) |

## M1 acceptance checklist

- [x] Daemon starts; CLI adds local HTTP fixture + ICMP target
- [x] Real observations in SQLite; visible in web + TUI
- [x] Failure, recovery, pause/resume, daemon restart
- [x] Primary-group interval inheritance (unit + integration)
- [x] Bounded scheduling + minimal spool on write path
- [x] First observation < 5 minutes; unproven durability called out

## Evidence (this environment)

- Toolchain: Go **1.26.0** (module toolchain; host package was 1.22.2)
- Static binary: `CGO_ENABLED=0` → `statically linked` / `not a dynamic executable`
- ICMP: requires `setcap cap_net_raw+ep` or root; without it, `outcome=error` + `collector_self` (not target state)
- With `cap_net_raw`: ICMP to 127.0.0.1 → `ok`; 192.0.2.1 → `timeout` even with distractor ping
- Smoke asserts: down/recover, pause, maint clear, orphan group HTTP 400, history after restart

## Review must-fixes applied

1. ICMP echo reply type/ID/seq/peer matching; IPv4 header detection
2. Scheduler per-slot `lastSlot` (no double-fire in 250ms window)
3. Group create validates parent + allowed intervals; monitor type validated
4. `RunOnce` rejects overlapping execution
5. Smoke script hard-asserts gate criteria

## Unproven durability (do not claim)

- Power-loss / kill -9 mid-fsync
- Spool 4 GiB capacity enforcement & torn-tail recovery under load
- Double-count immunity of rollups (no rollups yet)
- Postgres parity

## M1 exceptions vs full architecture

| Item | M1 behavior | Planned |
|---|---|---|
| Unix socket RPC | HTTP loopback only (`127.0.0.1:19850`) | M3 local sock + peer cred |
| Auth / roles | None (loopback trust) | M3 |
| Spread probes | Field accepted; single probe executed | M2 |
| Capacity spool | Append+sync+checkpoint only | M2 |
