# Status record

| Field | Value |
|---|---|
| Requirements | README + docs/ARCHITECTURE.md (full product table → M4) |
| Current milestone | **M3 — Operations** |
| Implementation | M2 + auth/roles/tokens, Unix socket peer-cred admin, TLS/DNS/SSH probes, HTTP keyword/JSON-path, notify matrix + outbox, incidents, status pages (public isolation), SSE streams, config import, maintenance expiry, compact grace, spool retry |
| Tests | `go test ./...` (auth, public isolation, maint expiry, probes); smoke + M3 checks |
| Independent review | Pending after M3 commit |
| Deferred | Full SNMP/DoH/DoT/authenticated SSH, packaging/TLS modes/backup (M4), rich dashboard themes |

## M3 acceptance checklist

- [x] Probe matrix slice: HTTP(+keyword/json/body/auth), ICMP, TCP, TLS cert, DNS, SSH banner
- [x] Notify contract: webhook, ntfy, smtp, slack, discord, telegram + durable outbox
- [x] Incidents open/resolve on state transitions; maintenance auto-expiry
- [x] Auth: revocable API tokens (viewer/operator/admin); Unix peer-cred admin; `--require-auth`; non-loopback warn
- [x] Secret redaction on channel/monitor params and import preview
- [x] Status pages private-by-default; public allowlist; isolation tests
- [x] SSE `/api/v1/events` with snapshot + stale events
- [x] Config import YAML/JSON with preview + row feedback (idempotent skip)
- [x] Parity matrix `docs/PARITY.md`
- [x] Compact grace (≥2m after window end); spool replay retry ticker

## M3 gate tests

- [x] Public data isolation
- [x] Authorization (viewer cannot write)
- [x] Secret redaction
- [x] Stale streams (SSE `stale` event)
- [x] Maintenance expiry

## Prior milestones

M0–M2 complete — see git history / earlier STATUS sections. M2 review: **PASS WITH NOTES** on `453c92a`.

## Residual / M4

- SNMP, DoT/DoH, authenticated SSH with host-key policy
- Rich dashboard themes / waffle / heatmaps
- Packaging, TLS listen modes, backup/restore
- Stuck-spool retry is best-effort replay; no dedicated collector incident object yet
