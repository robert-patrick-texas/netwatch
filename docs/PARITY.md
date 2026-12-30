# Client operation parity matrix

Each row is one operation and the way each client does it. The tests in `internal/api` call the
HTTP API of each row, in `ops_test.go`, `edit_test.go` and `access_test.go`. `routes()` in `internal/api/server.go` lists every route and the role it
needs, and a route with no access test fails the tests.

| Operation · CLI · Web UI · TUI · HTTP API · Notes |
|---|
| **List status** · **CLI:** `status` · **Web UI:** live SSE + table · **TUI:** yes<br>**HTTP API:** `GET /api/v1/status` (or `GET /api/v1/monitors`)<br>**Notes:** TUI: `/` filters by name or target. Each row has the monitor's `group`, its `tags` with those of its groups, and `recent`: the outcomes of its last 30 checks, oldest first. `not_run` is a check that netwatch itself could not run: it says nothing about the target |
| **Add monitor** · **CLI:** `add` · **Web UI:** form · **TUI:** —<br>**HTTP API:** `POST /api/v1/monitors`<br>**Notes:** types: http/icmp/tcp/tls/dns/ssh/snmp; `interval` and `timeout` in nanoseconds. What is left out gets its default. The answer names some fields otherwise: `interval_ns`, `timeout_ns` and `primary_group_id`. `/config` gives the names that `PATCH` takes |
| **Show settings** · **CLI:** `show` · **Web UI:** monitor page · **TUI:** —<br>**HTTP API:** `GET /api/v1/monitors/:id/config`<br>**Notes:** `interval` 0 is the group's, `timeout` 0 is the default; secrets read `***` |
| **Edit monitor** · **CLI:** `edit` · **Web UI:** form · **TUI:** —<br>**HTTP API:** `PATCH /api/v1/monitors/:id`<br>**Notes:** only the fields sent change, from the next check on. `params` replaces every parameter, and `***` keeps the stored value; the CLI changes only the parameters given. The type cannot change. When the target moves to another server, the secrets must be entered again: see "Secrets" |
| **Delete monitor** · **CLI:** `delete --yes` · **Web UI:** yes · **TUI:** —<br>**HTTP API:** `DELETE /api/v1/monitors/:id`<br>**Notes:** its history, incidents and waiting notifications go too, and no channel is told. Without `--yes`, the CLI says what would go and exits with 2 |
| **Check now** · **CLI:** `check` · **Web UI:** yes, and after add · **TUI:** —<br>**HTTP API:** `POST /api/v1/monitors/:id/check`<br>**Notes:** the check goes on when the client leaves, and its result counts |
| **History** · **CLI:** `history` · **Web UI:** monitor page · **TUI:** —<br>**HTTP API:** `GET /api/v1/monitors/:id`<br>**Notes:** the newest 50 observations; `?limit=` from 1 to 1000 |
| **Pause / resume** · **CLI:** `pause`/`resume` · **Web UI:** yes · **TUI:** yes<br>**HTTP API:** `POST /api/v1/monitors/:id/pause\|resume` |
| **Maintenance** · **CLI:** `maint` · **Web UI:** yes · **TUI:** —<br>**HTTP API:** `POST /api/v1/monitors/:id/maintenance?duration=30m`<br>**Notes:** default 1h; `?clear=1` ends it |
| **Availability** · **CLI:** `avail` · **Web UI:** monitor page · **TUI:** —<br>**HTTP API:** `GET /api/v1/monitors/:id/availability`<br>**Notes:** `?window=24h` or `?from=&to=` (RFC 3339); default 24h. It covers the last 7 days in full; older time is unknown (`docs/MEASUREMENT.md`) |
| **Buckets** · **CLI:** `buckets` · **Web UI:** latency chart · **TUI:** —<br>**HTTP API:** `GET /api/v1/monitors/:id/buckets`<br>**Notes:** `?kind=1m\|15m`; `?window=` or `?from=&to=`; default the last 2h |
| **Incidents** · **CLI:** — · **Web UI:** monitor page · **TUI:** —<br>**HTTP API:** `GET /api/v1/monitors/:id/incidents`<br>**Notes:** the last 50 |
| **Groups** · **CLI:** `group list`, `group add` · **Web UI:** page and form · **TUI:** —<br>**HTTP API:** `GET/POST /api/v1/groups`<br>**Notes:** send `interval` as text, such as `"30s"`; `""` takes the parent's. The answer has `interval_ns`, a number of nanoseconds, in its place |
| **Edit group** · **CLI:** `group edit` · **Web UI:** form · **TUI:** —<br>**HTTP API:** `PATCH /api/v1/groups/:id`<br>**Notes:** only the fields sent change; `parent_id` `""` makes it a top group. The root group keeps its name and has no parent |
| **Delete group** · **CLI:** `group delete` · **Web UI:** yes · **TUI:** —<br>**HTTP API:** `DELETE /api/v1/groups/:id`<br>**Notes:** 409 while it holds a monitor or a group, and for the root group |
| **Tokens** · **CLI:** `token create` · **Web UI:** — · **TUI:** —<br>**HTTP API:** `GET/POST /api/v1/tokens`, `POST /api/v1/tokens/:id/revoke`<br>**Notes:** Admin; secret once |
| **Import** · **CLI:** `import` · **Web UI:** — · **TUI:** —<br>**HTTP API:** `POST /api/v1/import`<br>**Notes:** YAML/JSON, at most 2 MiB; `?preview=1` gives the same results and changes nothing. The CLI prints a line for each row, or the whole answer with `--json`. See "Import" |
| **Notify channels** · **CLI:** — · **Web UI:** — · **TUI:** —<br>**HTTP API:** `GET/POST /api/v1/notify/channels`<br>**Notes:** Secrets redacted on read, the ntfy topic too; POST with an `id` updates, and `***` keeps the stored secret |
| **Status pages** · **CLI:** `status-page create` · **Web UI:** `/status/:slug` · **TUI:** —<br>**HTTP API:** `GET/POST /api/v1/status-pages`, `DELETE /api/v1/status-pages/:id`<br>**Notes:** public JSON: `GET /api/v1/public/status/:slug`; a paused monitor shows as `unknown` |
| **Live stream** · **CLI:** — · **Web UI:** yes · **TUI:** —<br>**HTTP API:** `GET /api/v1/events` SSE<br>**Notes:** snapshot + update + stale events. It ends when its token is revoked |
| **Who am I** · **CLI:** — · **Web UI:** the sign-in form · **TUI:** —<br>**HTTP API:** `GET /api/v1/me`<br>**Notes:** the role of the caller: `{"role":"viewer"}` |
| **Health** · **CLI:** `health` · **Web UI:** banners and footer · **TUI:** —<br>**HTTP API:** `GET /api/v1/health`<br>**Notes:** `ok` is true while the daemon runs. `database_down`, `spool_full` and `spool_degraded` say what is wrong |
| **Ready** · **CLI:** — · **Web UI:** — · **TUI:** —<br>**HTTP API:** `GET /api/v1/ready`<br>**Notes:** 503 when the database is down or the spool is full. The checks go on all the same |
| **Metrics** · **CLI:** — · **Web UI:** — · **TUI:** —<br>**HTTP API:** `GET /metrics`<br>**Notes:** Prometheus text |

## Settings

Add, edit and import use the same rules, so a value that one refuses, all refuse:

- **Interval:** 10s, 30s, 1m, 5m, 10m or 15m, or 0 to take the group's.
- **Timeout:** from 1ms to the interval, or 0 for the default. The interval of a group cannot go
  below the timeout of a monitor that takes it.
- **Target:** an `http` target is an http or https URL with no user name or password in it, and a
  `tcp` target has a host and a port.
- **`snmp` parameters** are checked when you save them, such as a missing community.
- **`spread_n`, `fail_threshold`, `recover_threshold`:** from 1 to 1000. 0 is the default. The
  web form fills in the default as a number, and takes no 0.
- **`ip_family`:** `any`, `ipv4` or `ipv6`.
- **Tags:** no tag holds a comma. Empty and repeated tags are dropped.
- **Names, targets and tags** hold no control character.

## Secrets

- **Secret parameters read `***`,** for every role: `authorization`, `header`, `body`, `community`,
  and names that hold `token`, `password`, `secret` or `api_key`.
- **A secret stays with its server.** An edit that moves an `http` target to another scheme, host
  or port, or an `snmp` target to another host or port, gets 400 while the monitor keeps a secret. Send the secret parameters again, or leave
  them out of `params`. A new path on the same server keeps them.
- **Everyone with a token sees what an `snmp` check reads.** An operator can change its `oid` and keep
  the sign-in. So give netwatch a community or a user that may read only what you monitor.
- **Everyone with a token sees the target,** its query too. Put no key in it: use `authorization`
  or `header`. A target with a sign-in from 0.1.0 keeps working and shows as `http://***@host/`.

## Import

A monitor row takes `name`, `type`, `target`, `group` (a name), `interval`, `timeout`,
`ip_family`, `spread_n`, `fail_threshold`, `recover_threshold`, `params` and `tags`. A group row
takes `name`, `parent` (a name) and `interval`. Times are text, such as `30s`.

A row that names something that is there already changes nothing: a group is matched by its name,
a monitor by its name, type and target. `delete: true` deletes the match, with its history:

```yaml
groups:
  - {name: old-site, delete: true}
monitors:
  - {name: old-web, type: http, target: https://old.example.com/, delete: true}
```

New groups come first, then the monitor rows in their order, then the groups to delete, so a
group and all that is in it can go in one document. When two monitors or two groups match a
row, the row is an error and nothing goes: delete the right one by its ID.

## Access

- **No token:** health, ready, metrics, the public status pages (`/status/:slug`,
  `/api/v1/public/status/:slug`) and the web UI files.
- **viewer:** every `GET` under `/api/v1/` except tokens.
- **operator:** also add, edit and delete monitors and groups, check, pause, resume and
  maintenance.
- **admin:** also tokens, import, notify channel writes and status page writes.

A write that a browser sends for a page at another address gets 403, also when that page is on the
same domain (`Sec-Fetch-Site` is `cross-site` or `same-site`). A browser that does not send
`Sec-Fetch-Site`, as over plain HTTP, sends `Origin`, which must have the host and port of `Host`.

## Errors and lists

An error is JSON, `{"error": "..."}`, with one of these codes:

| Code | When |
|---|---|
| 400 | The request is wrong: a body, a time, a window or a value that the API cannot take. A `PATCH` with a field that the API does not know is wrong too |
| 401 | No token, or a token that does not work |
| 403 | The role is too low, or a browser sent the write for a page at another address |
| 404 | No such path, monitor, group, token or public status page |
| 405 | The path has no such method; `Allow` names the ones it has |
| 409 | A check of this monitor is already running, or the group to delete is in use or is the root group |
| 500 | The daemon failed, for example because the database did not answer. The daemon's log has the cause |
| 503 | Check now: the check is done, but its result still waits in the spool |

An empty list is `[]`, never `null`.

The CLI prints the error on standard error. Its exit code is 2 for a wrong command line, 3 when
the daemon does not answer, and 4 when the daemon refuses or fails.

## Auth

- Send the token as `Authorization: Bearer <token>`. The CLI reads it from `NETWATCH_TOKEN`.
- `NETWATCH_URL` can hold a path, for a daemon behind a reverse proxy:
  `https://example.com/netwatch`.
- `?token=` works on `/api/v1/events` only, because a browser EventSource cannot set a header.
  The web UI does not use it: a proxy can log an address.
- **Loopback bootstrap:** until the first active token exists, a loopback HTTP client is admin
  with no token. The request must not carry `X-Forwarded-For`, `Forwarded` or `X-Real-IP`,
  and its Host must be a loopback address or `localhost`.
- **Unix socket:** a peer with the daemon's user ID is admin. Another user needs a token.
- **`--require-auth`** turns off loopback bootstrap.
