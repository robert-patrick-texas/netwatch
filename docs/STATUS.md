# Status record

| Field | Value |
|---|---|
| Requirements | README + docs/ARCHITECTURE.md (full product table → M4) |
| Current milestone | **M3 — Operations** |
| Implementation | M2 + auth/roles/tokens, Unix socket peer-cred admin, TLS/DNS/SSH probes, HTTP keyword/JSON-path, notify matrix + outbox, incidents, status pages (public isolation + HTML escape), SSE streams, config import, maintenance expiry + alert suppression, compact grace, spool retry |
| Tests | `go test ./...` incl. api gate tests (XSS, redaction, maint suppress, SSE snapshot, health public); smoke |
| Independent review | `53a38aa`: **PASS WITH NOTES** (prior FAILs on `14690e7` / `7afd2cd` cleared) |
| Deferred | Full SNMP/DoH/DoT/authenticated SSH, packaging/TLS modes/backup (M4), rich dashboard themes |

## M3 acceptance checklist

- [x] Probe matrix slice: HTTP(+keyword/json/body/auth), ICMP, TCP, TLS cert, DNS, SSH banner
- [x] Notify contract: webhook, ntfy, smtp, slack, discord, telegram + durable outbox
- [x] Incidents open/resolve on state transitions; **suppressed under pause/maintenance**
- [x] Auth: revocable API tokens; Unix peer-cred admin; `--require-auth`; health stays public
- [x] Secret redaction incl. `url` / `header` / credential-like keys
- [x] Status pages private-by-default; public allowlist; HTML escaped; isolation tests
- [x] SSE `/api/v1/events` with snapshot + per-interval collector stall / list-error stale
- [x] Config import YAML/JSON with preview + row feedback
- [x] Parity matrix `docs/PARITY.md`
- [x] Compact grace (≥2m); spool replay retry ticker

## M3 gate tests

- [x] Public data isolation (+ XSS escape on `/status/:slug`)
- [x] Authorization (viewer cannot write)
- [x] Secret redaction (`url`/`header`/tokens)
- [x] Stale streams (SSE snapshot + stall/healthy gate tests; race-free httptest.Server)
- [x] Maintenance expiry **and** open-suppress (resolve still allowed)

## Review must-fixes

From FAIL on `14690e7` (done in `7afd2cd`):
1. HTML-escape public status page fields
2. Maintenance/pause suppress incident open + notify
3. Real gate tests for SSE/redaction/maint suppress; honest STATUS
4. Redact `url`/`header` (and credential-like keys); DNS dial race fixed

From FAIL on `7afd2cd` (this tip):
1. Race-free SSE gate tests via `httptest.Server`
2. Per-interval collector stall (`interval * DefaultStaleMult`); never-observed ignored
3. Resolve incidents even under maintenance/pause

## Residual notes (review, non-blocking)

- Fleet-wide stall only (one stuck monitor does not emit SSE stale)
- Down-through-maintenance-end does not open an incident (no state edge)
- Outbox: no dead-letter / max-attempts; incident open + enqueue not atomic
- `?token=` / localStorage token; email header injection via monitor name CR/LF
- DNS `expect` substring; bare IPv6 fragile on TLS/SSH/DNS probes
- SQLite rollback journal (not WAL)

## Residual / M4

- SNMP, DoT/DoH, authenticated SSH with host-key policy
- Rich dashboard themes / waffle / heatmaps
- Packaging, TLS listen modes, backup/restore
- Outbox max-attempts / dead-letter; atomic incident+enqueue
- CLI unix-socket transport; avoid `?token=` in long-lived URLs when possible
