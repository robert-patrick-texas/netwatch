# Client operation parity matrix (M3)

| Operation | CLI | HTTP API | Web UI | TUI | Notes |
|---|---|---|---|---|---|
| List status | `status` | `GET /api/v1/status` | live SSE + table | yes | |
| Add monitor | `add` | `POST /api/v1/monitors` | form | add flow | types: http/icmp/tcp/tls/dns/ssh |
| Check now | `check` | `POST …/check` | after add | — | TUI: deferred (keyboard focus first) |
| History | `history` | `GET /api/v1/monitors/:id` | — | recent | Web chart via buckets API |
| Pause / resume | `pause`/`resume` | `POST …/pause\|resume` | — | yes | |
| Maintenance | `maint` | `POST …/maintenance` | — | set/clear | Auto-expiry on daemon ticker |
| Availability | `avail` | `GET …/availability` | — | — | |
| Buckets | `buckets` | `GET …/buckets` | — | — | |
| Groups | — | `GET/POST /api/v1/groups` | — | drilldown | CLI create via import |
| Tokens | `token create` | `/api/v1/tokens` | — | — | Admin; secret once |
| Import | `import` | `POST /api/v1/import` | — | — | YAML/JSON; `--preview` |
| Notify channels | — | `/api/v1/notify/channels` | — | — | Secrets redacted on read |
| Status pages | `status-page create` | `/api/v1/status-pages` + `/public/` | `/status/:slug` | — | Public isolation tested |
| Live stream | — | `GET /api/v1/events` SSE | EventSource | — | snapshot + stale events |
| Health | `health` | `GET /api/v1/health` | meta line | — | |

**Auth:** Bearer `NETWATCH_TOKEN` / `Authorization` header. Loopback bootstrap until first token; Unix socket same-UID peer = admin. `--require-auth` forces tokens on HTTP.
