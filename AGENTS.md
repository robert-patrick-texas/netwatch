# Working on netwatch

Instructions for anyone, person or agent, changing this project.

## What this is

netwatch is a network availability monitor in one Go executable. The daemon runs checks
(HTTP, ICMP, TCP, TLS, DNS, SSH, SNMP), keeps the results in SQLite or PostgreSQL through a spool on
disk, and serves a REST API, live updates (SSE) and a web UI. The same executable is the
command line and the terminal UI. It is a project of its own (`docs/DECISIONS.md`, D9).

## Where things are

| Path | What it holds |
|---|---|
| `cmd/netwatch` | The entry point: `daemon`, `tui`, and the CLI commands |
| `internal/` | The packages; [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) maps them |
| [`docs/MEASUREMENT.md`](docs/MEASUREMENT.md) | Intervals, probes and their parameters, states, availability, history |
| [`docs/SPOOL.md`](docs/SPOOL.md) | How a result reaches the database, and what happens when it can't |
| [`docs/PARITY.md`](docs/PARITY.md) | Each operation in each client, and the role each route needs |
| `docs/INSTALL.md`, `BACKUP.md`, `TLS.md`, `UPDATE.md` | Running it |
| [`docs/DECISIONS.md`](docs/DECISIONS.md) | The decisions, with their reasons |
| [`docs/ROADMAP.md`](docs/ROADMAP.md) | What is next, what is not done yet, and what is done |
| [`CHANGELOG.md`](CHANGELOG.md) | Every release; `## Unreleased` holds what is not released yet |
| `VERSION` | The version, in one place: the Makefile, the scripts and the Dockerfile read it |
| `deploy/` | The systemd unit, the nfpm config, the package scripts, the Dockerfile, Compose |
| `scripts/` | The smoke test, the browser test, the SNMP test, the pictures, the benchmark, the package and release builds |
| `docs/images/` | The pictures in the README |
| `tools/md2html/` | The website builder, shared with other projects; `.github/workflows/pages.yml` publishes with it |
| `examples/` | Import files: one with example names, one with well-known public services |

## Commands

| Task | Command |
|---|---|
| What every change runs: gofmt, go vet, every test with the race detector | `make check` |
| The store's tests on SQLite and a local PostgreSQL (a role with CREATEDB; `PG_DSN` to change) | `make test-pg` |
| Run the daemon, then the CLI and API against it | `make smoke` |
| The web UI in a real browser, behind the nginx example of `docs/TLS.md` (Docker) | `make test-web` |
| SNMP checks and pings through the whole program, against Net-SNMP (Docker) | `make test-snmp` |
| The pictures in `docs/images/`, from a running netwatch that holds `examples/public-services.yaml` (Docker) | `make screenshots` |
| The .deb and the install tarball in `dist/` (nfpm, or its container image with no network) | `make deb` |
| Every release file in `dist/` with `SHA256SUMS`, from a clean tree | `make dist` |
| The [website](https://robert-patrick-texas.github.io/netwatch/) in `_site/`, a page for each Markdown file; it stops at a broken link or picture (uv) | `make docs` |
| Modules with a newer release; take them | `make outdated`; `make upgrade` |
| The licenses of the modules in the executable, after a change of `go.mod` (`make check` compares them) | `make licenses` |
| List the targets | `make help` |

## Rules

- **Nothing real is committed:** no real host name, address, site, person or credential.
  Examples and tests use `example.com`, `example.net` and the documentation ranges
  `192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24` and `2001:db8::/32`. One exception:
  `examples/public-services.yaml`, and the pictures made from it, name well-known public services.
- **Every change runs `make check`.** A change to the store also runs `make test-pg`. A change
  of behavior comes with a test that fails without it.
- **Tests are fast and deterministic:** the fake clock in `internal/clock`, loopback listeners
  on port 0, channels or polling with a deadline, never a sleep to wait, never the Internet.
- **The docs say what the code does.** A limit or a missing feature is written in its doc and in
  `docs/ROADMAP.md`, not left for a user to find.
- **Missing data is never zero and never down.** Unknown and excluded time stay out of
  availability. A check stopped by a shutdown is not a timeout.
- **Text order never depends on the database's collation:** `COLLATE "C"` in PostgreSQL, and
  the same order in SQLite.
- **The version lives only in `VERSION`.**
- **Commit and push only when the maintainer says so.** No AI attribution in commits or pull
  requests. Never force-push or rewrite pushed history.

## Releasing

1. Set `VERSION`. In `CHANGELOG.md`, turn `## Unreleased` into `## X.Y.Z - DATE`.
2. `make check`, `make test-pg` and `make smoke` pass.
3. Commit the release, then `make dist` on the clean tree.
4. `git tag -a vX.Y.Z -m "Release X.Y.Z"`, push `main` and the tag, then
   `gh release create vX.Y.Z --verify-tag --title X.Y.Z` with the five files in `dist/`. The
   notes are the CHANGELOG section with each paragraph and list item on one line: GitHub shows
   each newline in release notes as a line break.
5. `netwatch update` takes the asset `netwatch_linux_amd64` and checks it against
   `SHA256SUMS`, so keep those two names.
