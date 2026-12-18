# netwatch

Single-binary Linux network availability monitor: daemon, CLI, SSH TUI, and embedded web UI.

**Provisional name:** `netwatch` (rename via `Makefile` `BINARY` + `internal/buildinfo.Name`).  
**License:** Apache-2.0 (provisional).  
**Status:** M1 vertical slice — see `docs/STATUS.md`.

## Quick start (< 5 minutes)

```bash
# Go 1.26+ (toolchain auto-downloads if needed)
make build
./bin/netwatch daemon --data-dir ./data --http 127.0.0.1:19850

# another terminal
export NETWATCH_URL=http://127.0.0.1:19850
./bin/netwatch add --name local-web --type http --target http://127.0.0.1:19850/api/v1/health
./bin/netwatch status
./bin/netwatch tui          # full-screen over SSH
# open http://127.0.0.1:19850/
```

ICMP checks need `CAP_NET_RAW` or a permissive `net.ipv4.ping_group_range`. Without it, ICMP monitors record a collector-side error (distinct from target down).

## What M1 proves

- Add HTTP and ICMP monitors via CLI; immediate observation
- SQLite history; web + TUI status with interval source (monitor/group/default)
- Failure → recovery thresholds; pause/resume; maintenance; daemon restart + spool replay
- Bounded scheduler workers; minimal durable spool on the write path

## Unproven in M1 (deferred)

Spool capacity / torn-tail / crash-kill recovery tests, spread polling, SLA math, Postgres, auth, full probe/notify matrix, packaging — see milestones in `docs/ARCHITECTURE.md`.

## Build

```bash
make build          # bin/netwatch
make static         # CGO_ENABLED=0; check ldd
make test && make vet
make race           # when race detector available
./scripts/smoke.sh  # end-to-end M1 acceptance
```

## Layout

See `docs/ARCHITECTURE.md` for packages, contracts, and threat boundaries.
