# netwatch

Single-binary Linux network availability monitor: daemon, CLI, SSH TUI, and embedded web UI.

**Provisional name:** `netwatch` (rename via `Makefile` `BINARY` + `internal/buildinfo.Name`).  
**License:** Apache-2.0 (provisional).  
**Status:** M2 trustworthy collection — see `docs/STATUS.md`.

## Quick start (< 5 minutes)

```bash
# Go 1.26+ (toolchain auto-downloads if needed)
make build
./bin/netwatch daemon --data-dir ./data --http 127.0.0.1:19850

# another terminal
export NETWATCH_URL=http://127.0.0.1:19850
./bin/netwatch add --name local-web --type http --target http://127.0.0.1:19850/api/v1/health
./bin/netwatch status
./bin/netwatch avail <monitor-id> --window 24h
./bin/netwatch buckets <monitor-id> --kind 1m
./bin/netwatch tui          # full-screen over SSH
# open http://127.0.0.1:19850/
```

ICMP checks need `CAP_NET_RAW` or a permissive `net.ipv4.ping_group_range`. Without it, ICMP monitors record a collector-side error (distinct from target down).

Optional Postgres:

```bash
./bin/netwatch daemon --data-dir ./data --http 127.0.0.1:19850 \
  --pg-dsn 'postgres://netwatch:netwatch@127.0.0.1:5432/netwatch?sslmode=disable'
```

## What M2 proves

- Spread probes (`--spread-n`), RFC 3550 jitter, degraded on partial loss
- Time-weighted availability / SLA tiers (never round up); stale marking
- 1m / 15m latency rollups with histogram percentiles; retention purge
- Spool capacity, CRC frames, contiguous checkpoint, torn-tail recovery, kill -9 replay
- SQLite + PostgreSQL behind the same store contracts

## Build

```bash
make build          # bin/netwatch
make static         # CGO_ENABLED=0; check ldd
make test && make vet
make race           # when race detector available
./scripts/smoke.sh  # end-to-end acceptance
```

## Layout

See `docs/ARCHITECTURE.md` for packages, contracts, and threat boundaries.
