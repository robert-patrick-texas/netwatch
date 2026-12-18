# netwatch

Single-binary Linux network availability monitor: daemon, CLI, SSH TUI, and embedded web UI.

**Provisional name:** `netwatch` (rename via `Makefile` `BINARY` + `internal/buildinfo.Name`).  
**License:** Apache-2.0 (provisional).  
**Status:** M3 operations — see `docs/STATUS.md` and `docs/PARITY.md`.

## Quick start

```bash
make build
./bin/netwatch daemon --data-dir ./data --http 127.0.0.1:19850
# also listens on ./data/netwatch.sock (same-UID peer = admin)

export NETWATCH_URL=http://127.0.0.1:19850
./bin/netwatch add --name local-web --type http --target http://127.0.0.1:19850/api/v1/health
./bin/netwatch status
./bin/netwatch token create --name admin --role admin   # after first token, HTTP needs auth
export NETWATCH_TOKEN=nw_…
```

Probe types: `http`, `icmp`, `tcp`, `tls`, `dns`, `ssh`.  
Public status pages: `status-page create --slug ops --title Ops --public --monitors <id>` → `/status/ops`.

## Build

```bash
make build && make test && make vet
./scripts/smoke.sh
```

## Docs

- `docs/ARCHITECTURE.md` — packages and boundaries  
- `docs/MEASUREMENT.md` — SLA / rollups  
- `docs/PARITY.md` — CLI / API / web / TUI matrix  
- `docs/STATUS.md` — milestone gate record  
