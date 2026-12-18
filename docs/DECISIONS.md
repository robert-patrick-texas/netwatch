# Decision log

## D1 — Provisional binary name `netwatch`

- **Rationale:** Short, descriptive, unused in this empty repo; easy to rename via `BINARY` / `buildinfo.Name`.
- **Alternatives:** `availmon`, `pulsecheck`, `nwmon`.
- **Reversal cost:** Low (Makefile, docs, install paths).

## D2 — Apache-2.0 provisional license

- **Rationale:** OSI, patent grant, common for infra tools. Owner may replace before publishing.
- **Reversal cost:** Low until external contributions arrive.

## D3 — Go 1.22.2 + modernc.org/sqlite

- **Rationale:** Host stable toolchain; pure-Go SQLite enables static builds without CGO.
- **Alternatives:** mattn/go-sqlite3 (CGO), embed postgres-only.
- **Reversal cost:** Medium (driver swap behind `store.Store`).

## D4 — Default ports/socket

- Unix: `$XDG_RUNTIME_DIR/netwatch.sock` or `/tmp/netwatch-$UID.sock`.
- HTTP: `127.0.0.1:19850` (uncommon high port).
- **Reversal cost:** Low (flags).

## D5 — Paused time excluded from availability; maintenance excluded; degraded counts as up

- **Rationale:** Matches operator mental model for M1 SLA preview.
- **Reversal cost:** Medium (compat of historical reports) — version the formula in M2.

## D6 — Build host Ubuntu 24.04 vs stated 26.04 target

- **Rationale:** Environment provides 24.04.5; package for noble and document 26.04 as forward target.
- **Reversal cost:** None for M1.

## Implementation notes

| Topic | Choice |
|---|---|
| Postgres driver | `jackc/pgx/v5` stdlib adapter; same SQL shape as SQLite with `$n` placeholders |
| Rollup hist | log2 ns buckets (64); mergeable; percentiles from successful RTTs only |

## D7 — Go toolchain 1.26 via `go.mod`

- **Rationale:** `golang.org/x/net` and `modernc.org/sqlite` pulled Go ≥1.26; `GOTOOLCHAIN` downloaded `go1.26.0`.
- **Alternatives:** Pin older x/net for host 1.22.2.
- **Reversal cost:** Low if we pin older deps before release.

## D8 — M4 TLS / packaging

- **Rationale:** ACME via `golang.org/x/crypto/acme/autocert`; nfpm config with tarball fallback when nfpm is absent; outbox dead-letter after 8 attempts.
- **Alternatives:** Full debian/ source tree; Caddy-style cert UI; infinite outbox retry.
- **Reversal cost:** Low for packaging; ACME cache is local under `data-dir/acme`.
