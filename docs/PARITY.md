# Client operation parity matrix

Each row is one operation and the way each client does it. `TestParityOperationsOverHTTP`,
`TestStatusPagesOverHTTP` and `TestAccessControlOnEveryRoute` in `internal/api` test the
HTTP API of each row. `routes()` in `internal/api/server.go` lists every route and the role it
needs, and a route with no access test fails the tests.

| Operation · CLI · Web UI · TUI · HTTP API · Notes |
|---|
| **List status** · **CLI:** `status` · **Web UI:** live SSE + table · **TUI:** yes<br>**HTTP API:** `GET /api/v1/status` (or `GET /api/v1/monitors`)<br>**Notes:** TUI: `/` filters by name or target |
| **Add monitor** · **CLI:** `add` · **Web UI:** form · **TUI:** —<br>**HTTP API:** `POST /api/v1/monitors`<br>**Notes:** types: http/icmp/tcp/tls/dns/ssh; `interval` in nanoseconds |
| **Check now** · **CLI:** `check` · **Web UI:** after add · **TUI:** —<br>**HTTP API:** `POST /api/v1/monitors/:id/check` |
| **History** · **CLI:** `history` · **Web UI:** — · **TUI:** —<br>**HTTP API:** `GET /api/v1/monitors/:id`<br>**Notes:** the newest 50 observations; `?limit=` from 1 to 1000 |
| **Pause / resume** · **CLI:** `pause`/`resume` · **Web UI:** — · **TUI:** yes<br>**HTTP API:** `POST /api/v1/monitors/:id/pause\|resume` |
| **Maintenance** · **CLI:** `maint` · **Web UI:** — · **TUI:** —<br>**HTTP API:** `POST /api/v1/monitors/:id/maintenance?duration=30m`<br>**Notes:** default 1h; `?clear=1` ends it |
| **Availability** · **CLI:** `avail` · **Web UI:** — · **TUI:** —<br>**HTTP API:** `GET /api/v1/monitors/:id/availability`<br>**Notes:** `?window=24h` or `?from=&to=` (RFC 3339); default 24h |
| **Buckets** · **CLI:** `buckets` · **Web UI:** — · **TUI:** —<br>**HTTP API:** `GET /api/v1/monitors/:id/buckets`<br>**Notes:** `?kind=1m\|15m`; `?window=` or `?from=&to=`; default the last 2h |
| **Incidents** · **CLI:** — · **Web UI:** — · **TUI:** —<br>**HTTP API:** `GET /api/v1/monitors/:id/incidents`<br>**Notes:** the last 50 |
| **Groups** · **CLI:** — · **Web UI:** — · **TUI:** —<br>**HTTP API:** `GET/POST /api/v1/groups`<br>**Notes:** CLI create via import |
| **Tokens** · **CLI:** `token create` · **Web UI:** — · **TUI:** —<br>**HTTP API:** `GET/POST /api/v1/tokens`, `POST /api/v1/tokens/:id/revoke`<br>**Notes:** Admin; secret once |
| **Import** · **CLI:** `import` · **Web UI:** — · **TUI:** —<br>**HTTP API:** `POST /api/v1/import`<br>**Notes:** YAML/JSON, at most 2 MiB; `?preview=1` |
| **Notify channels** · **CLI:** — · **Web UI:** — · **TUI:** —<br>**HTTP API:** `GET/POST /api/v1/notify/channels`<br>**Notes:** Secrets redacted on read; POST with an `id` updates, and `***` keeps the stored secret |
| **Status pages** · **CLI:** `status-page create` · **Web UI:** `/status/:slug` · **TUI:** —<br>**HTTP API:** `GET/POST /api/v1/status-pages`, `DELETE /api/v1/status-pages/:id`<br>**Notes:** public JSON: `GET /api/v1/public/status/:slug`; a paused monitor shows as `unknown` |
| **Live stream** · **CLI:** — · **Web UI:** EventSource · **TUI:** —<br>**HTTP API:** `GET /api/v1/events` SSE<br>**Notes:** snapshot + update + stale events |
| **Health** · **CLI:** `health` · **Web UI:** meta line · **TUI:** —<br>**HTTP API:** `GET /api/v1/health` |
| **Ready** · **CLI:** — · **Web UI:** — · **TUI:** —<br>**HTTP API:** `GET /api/v1/ready`<br>**Notes:** 503 when the spool is full |
| **Metrics** · **CLI:** — · **Web UI:** — · **TUI:** —<br>**HTTP API:** `GET /metrics`<br>**Notes:** Prometheus text |

No client can delete or edit a monitor, or delete a group. Import reports a `delete` row as
skipped.

## Access

- **No token:** health, ready, metrics, the public status pages (`/status/:slug`,
  `/api/v1/public/status/:slug`) and the web UI files.
- **viewer:** every `GET` under `/api/v1/` except tokens.
- **operator:** also add a monitor, check, pause, resume, maintenance, and create a group.
- **admin:** also tokens, import, notify channel writes and status page writes.

A browser write from another site (`Sec-Fetch-Site: cross-site`) gets 403.

## Errors and lists

An error is JSON, `{"error": "..."}`, with one of these codes:

| Code | When |
|---|---|
| 400 | The request is wrong: a body, a time, a window or a value that the API cannot take. A database failure while the API adds or imports something gets 400 too |
| 401 | No token, or a token that does not work |
| 403 | The role is too low, or the write came from another site |
| 404 | No such path, monitor, token or public status page |
| 405 | The path has no such method; `Allow` names the ones it has |
| 409 | A check of this monitor is already running |
| 500 | The daemon failed, for example because the database did not answer |

An empty list is `[]`, never `null`.

## Auth

- Send the token as `Authorization: Bearer <token>`. The CLI reads it from `NETWATCH_TOKEN`.
- `?token=` works on `/api/v1/events` only, because a browser EventSource cannot set a header.
- **Loopback bootstrap:** until the first active token exists, a loopback HTTP client is admin
  with no token. The request must not carry `X-Forwarded-For`, `Forwarded` or `X-Real-IP`,
  and its Host must be a loopback address or `localhost`.
- **Unix socket:** a peer with the daemon's user ID is admin. Another user needs a token.
- **`--require-auth`** turns off loopback bootstrap.
