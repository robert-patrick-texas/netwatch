# Roadmap

What is next, what is not done yet, and what is done.

## Next

- [ ] The first release: the review of the code and docs, the tests it calls for, and the
  packages.

## Not done yet

- [ ] SNMP checks (v1, v2c, v3).
- [ ] DNS over TLS and over HTTPS, and DNSSEC trust anchors.
- [ ] SSH checks that log in, with a host-key policy.
- [ ] Heatmaps and SLA tier views beyond the waffle strip.
- [ ] Signed releases, published from CI.
- [ ] ACME tested against a public name on port 443.

## Done

- [x] **M1, a working vertical slice:** the daemon, the CLI, HTTP and ICMP checks, SQLite
  history, the web UI, the TUI, pause and resume, intervals by group, a bounded scheduler and
  a minimal spool.
- [x] **M2, trustworthy collection:** spread probes, SLA math, retention, spool limits, crash
  recovery, and PostgreSQL.
- [x] **M3, operations:** tokens and roles, TLS, DNS and SSH checks, notifications, incidents,
  public status pages, live updates (SSE), import, and the parity matrix.
- [x] **M4, packaging:** systemd, a `.deb`, a container image, TLS modes, backup and restore,
  updates, readiness and Prometheus metrics, and a benchmark.
- [x] **Adopted** (2026-12-20): Go 1.27, the newest dependencies, `make check`.
