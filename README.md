# netwatch

Single-binary Linux network availability monitor: daemon, CLI, terminal UI (it works over SSH), and embedded web UI.

**License:** Apache-2.0.  
**Status:** 0.1.0, the first release. See `CHANGELOG.md`, `docs/ROADMAP.md`, `docs/INSTALL.md` and `docs/PARITY.md`.

## Quick start

```bash
make build
./bin/netwatch daemon --data-dir ./data --http 127.0.0.1:19850
# also listens on ./data/netwatch.sock (same-UID peer = admin)

export NETWATCH_URL=http://127.0.0.1:19850
# or: export NETWATCH_SOCK=./data/netwatch.sock
./bin/netwatch add --name local-web --type http --target http://127.0.0.1:19850/api/v1/health
./bin/netwatch status
./bin/netwatch token create --name admin --role admin
export NETWATCH_TOKEN=nw_…
```

TLS: `--tls-self-signed` / `--tls-cert`+`--tls-key` / `--acme-domain`.  
Change a monitor: `netwatch show|edit|delete <monitor-id>`; its groups: `netwatch group list|add|edit|delete`.  
Backup: `netwatch backup --data-dir ./data --out backup.tgz`.  
Update: `netwatch update --check-only`.

Probe types: `http`, `icmp`, `tcp`, `tls`, `dns`, `ssh`.  
Public status pages: `status-page create --slug ops --title Ops --public --monitors <id>` → `/status/ops`.

## Build

```bash
make check      # gofmt, go vet, every test with the race detector
make test-pg    # the store's tests on a local PostgreSQL too
make smoke      # the daemon, then the CLI and API against it
make dist       # the release files in dist/, with SHA256SUMS
make help       # every target
./scripts/bench.sh    # scaled profile; BENCH_N=1000 for full
```

The rules for changing it are in `AGENTS.md`.

## Docs

- `docs/ARCHITECTURE.md` — packages and boundaries  
- `docs/INSTALL.md` / `docs/BACKUP.md` / `docs/TLS.md` / `docs/UPDATE.md`  
- `docs/MEASUREMENT.md` — probes, states, SLA and rollups  
- `docs/SPOOL.md` — the spool and its failure modes  
- `docs/PARITY.md` — CLI / API / web / TUI matrix  
- `docs/ROADMAP.md` — next, not done yet, and done  
- `docs/DECISIONS.md` — the decisions, with their reasons  
- `docs/BENCH.md` — latest local bench snapshot (generated)  
