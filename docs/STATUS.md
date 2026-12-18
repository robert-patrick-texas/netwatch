# Status record

| Field | Value |
|---|---|
| Requirements | README + docs/ARCHITECTURE.md (full product table → M4) |
| Current milestone | **M4 — Release** |
| Implementation | M3 + packaging (systemd/deb/Docker/Compose), TLS modes (files/self-signed/ACME/trusted-proxies), backup/restore, update --check-only/--apply, ready+Prometheus metrics, SQLite WAL, outbox dead-letter, CLI Unix sock, themes/waffle, bench script, IPv6 host:port + SMTP header sanitize |
| Tests | `go test ./...`; race on api/app; smoke incl. TLS self-signed, backup/restore, sock CLI, metrics |
| Independent review | `aff90e6`: **PASS WITH NOTES** (cleared FAIL on `5410e9c`) |
| Optional / deferred | Full SNMP v1/v2c/v3, DoT/DoH+DNSSEC trust anchors, authenticated SSH+host-key policy, rich heatmaps/SLA tier chrome, signed release publishing CI |

## M4 acceptance checklist

- [x] Packaging: systemd unit, `.deb`/nfpm + tarball fallback, non-root Dockerfile, Compose volume
- [x] Install / backup / TLS / update docs + YAML example
- [x] TLS listen: self-signed, cert/key, ACME autocert, reverse-proxy trusted CIDRs
- [x] Backup/restore CLI (daemon stopped)
- [x] `update --check-only` / `--apply` (standalone atomic replace + checksum when present)
- [x] `/api/v1/ready` + `/metrics` (bounded cardinality)
- [x] Hardening: WAL, outbox max-attempts→dead-letter, NETWATCH_SOCK CLI, IPv6 join, SMTP CRLF sanitize
- [x] Dashboard themes (light/dark/cool/retro/neon/NOC) + waffle strip
- [x] Bench script + `docs/BENCH.md` snapshot path
- [x] Optional items recorded explicitly above

## M4 gate tests

- [x] Backup/restore round-trip (unit + smoke)
- [x] Trusted-proxy header honor/ignore
- [x] Self-signed TLS listen (smoke)
- [x] Ready + metrics public
- [x] CLI via Unix socket

## Residual notes (review, non-blocking)

- ACME untested (needs public :443)
- `update --apply` brief no-binary window; download has no size/timeout cap; needs published assets
- `backup` does not refuse a live daemon (docs say stop first)
- Docker `/data` ownership verified by Dockerfile review only (no Docker on review host)
- Heatmaps / SLA tier chrome beyond waffle strip; SNMP / DoT/DoH / auth SSH remain optional
