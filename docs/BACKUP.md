# Backup and restore

Stop the daemon before backup for a consistent SQLite + spool snapshot.

```bash
sudo systemctl stop netwatch
netwatch backup --data-dir /var/lib/netwatch --out /var/backups/netwatch-$(date -u +%Y%m%d).tgz
sudo systemctl start netwatch
```

Restore onto an empty (or `--force`) data directory, then start the daemon:

```bash
sudo systemctl stop netwatch
netwatch restore --data-dir /var/lib/netwatch --from /var/backups/netwatch-YYYYMMDD.tgz --force
sudo systemctl start netwatch
```

Unix sockets are omitted from archives. TLS material under `data-dir/tls` and ACME cache under `data-dir/acme` are included when present.

**Rollback:** keep the previous `.tgz` and the binary `.bak` from `netwatch update --apply`. Restoring an older backup after spool reclaim cannot recover observations that were already truncated (see `docs/SPOOL.md`).
