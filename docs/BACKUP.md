# Backup and restore

Stop the daemon before a backup or a restore. Both commands refuse while the
daemon answers on `<data-dir>/netwatch.sock`. A daemon started with `--sock`
at another path is not detected, so stop it first in any case.

```bash
sudo systemctl stop netwatch
netwatch backup --data-dir /var/lib/netwatch --out /var/backups/netwatch-$(date -u +%Y%m%d).tgz
sudo systemctl start netwatch
```

`backup` writes `OUT.tmp`, then renames it to `OUT` when the archive is
complete. A failed backup leaves an older archive with the same name as it was.
When `OUT` is inside the data directory, the archive leaves itself out.

Restore onto an empty data directory, or pass `--force`:

```bash
sudo systemctl stop netwatch
netwatch restore --data-dir /var/lib/netwatch --from /var/backups/netwatch-YYYYMMDD.tgz --force
sudo systemctl start netwatch
```

`restore` reads the whole archive before it changes anything. It refuses an
archive that is damaged, that has no `BACKUP.txt` from `netwatch backup`, or
that is missing. With `--force` it then removes `netwatch.db`, the `*.db-wal`
and `*.db-shm` files and `spool/`, and extracts the archive. Other files in the
data directory stay, unless the archive has a file with the same name. Entry
names cannot point outside the data directory.

**What the archive holds:** every regular file and directory in the data
directory: the SQLite database, the spool, TLS material under `tls/` and the
ACME cache under `acme/`. Unix sockets and `*.pid` files are left out. With the
PostgreSQL store, the database is not in the archive: back it up with
`pg_dump`.

**Rollback:** keep the previous `.tgz` and the binary `.bak` from
`netwatch update --apply`. Restoring an older backup after spool reclaim cannot
recover observations that were already truncated (see `docs/SPOOL.md`).
