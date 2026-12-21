# Client operation parity matrix

Each row is one operation and the way each client does it. `TestParityOperationsOverHTTP`,
`TestStatusPagesOverHTTP` and `TestAccessControlOnEveryRoute` in `internal/api` test the
HTTP API column.

| Operation | CLI | HTTP API | Web UI | TUI | Notes |
|---|---|---|---|---|---|
| List status | `status` | `GET /api/v1/status` (or `GET /api/v1/monitors`) | live SSE + table | yes | TUI: `/` filters by name or target |
| Add monitor | `add` | `POST /api/v1/monitors` | form | — | types: http/icmp/tcp/tls/dns/ssh; `interval` in nanoseconds |
| Check now | `check` | `POST /api/v1/monitors/:id/check` | after add | — | |
| History | `history` | `GET /api/v1/monitors/:id` | — | — | the newest 50 observations; `?limit=` from 1 to 1000; 404 for an unknown monitor |
| Pause / resume | `pause`/`resume` | `POST /api/v1/monitors/:id/pause|resume` | — | yes | |
| Maintenance | `maint` | `POST /api/v1/monitors/:id/maintenance?duration=30m` | — | — | default 1h; `?clear=1` ends it; a bad duration gets 400 |
| Availability | `avail` | `GET /api/v1/monitors/:id/availability` | — | — | `?window=` or `?from=&to=` (RFC 3339); default 24h |
| Buckets | `buckets` | `GET /api/v1/monitors/:id/buckets` | — | — | `?kind=1m|15m`; default the last 2h |
| Incidents | — | `GET /api/v1/monitors/:id/incidents` | — | — | the last 50 |
| Groups | — | `GET/POST /api/v1/groups` | — | — | CLI create via import |
| Tokens | `token create` | `GET/POST /api/v1/tokens`, `POST /api/v1/tokens/:id/revoke` | — | — | Admin; secret once |
| Import | `import` | `POST /api/v1/import` | — | — | YAML/JSON, at most 2 MiB; `?preview=1` |
| Notify channels | — | `GET/POST /api/v1/notify/channels` | — | — | Secrets redacted on read; POST with an `id` updates, and `***` keeps the stored secret |
| Status pages | `status-page create` | `GET/POST /api/v1/status-pages`, `DELETE /api/v1/status-pages/:id` | `/status/:slug` | — | public JSON: `GET /api/v1/public/status/:slug` |
| Live stream | — | `GET /api/v1/events` SSE | EventSource | — | snapshot + update + stale events |
| Health | `health` | `GET /api/v1/health` | meta line | — | |
| Ready | — | `GET /api/v1/ready` | — | — | 503 when the spool is full |
| Metrics | — | `GET /metrics` | — | — | Prometheus text |

No client can delete or edit a monitor, or delete a group. Import reports a `delete` row as
skipped.

## Access

- **No token:** health, ready, metrics, the public status pages (`/status/:slug`,
  `/api/v1/public/status/:slug`) and the web UI files.
- **viewer:** every `GET` under `/api/v1/` except tokens.
- **operator:** also add a monitor, check, pause, resume, maintenance, and create a group.
- **admin:** also tokens, import, notify channel writes and status page writes.

A browser write from another site (`Sec-Fetch-Site: cross-site`) gets 403.

## Auth

- Send the token as `Authorization: Bearer <token>`. The CLI reads it from `NETWATCH_TOKEN`.
- `?token=` works on `/api/v1/events` only, because a browser EventSource cannot set a header.
- **Loopback bootstrap:** until the first active token exists, a loopback HTTP client is admin
  with no token. The request must not carry `X-Forwarded-For`, `Forwarded` or `X-Real-IP`,
  and its Host must be a loopback address or `localhost`.
- **Unix socket:** a peer with the daemon's user ID is admin. Another user needs a token.
- **`--require-auth`** turns off loopback bootstrap.
