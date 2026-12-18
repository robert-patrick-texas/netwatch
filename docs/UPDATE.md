# Updates

## Check only

```bash
netwatch update --check-only
```

Queries GitHub Releases metadata (`api.github.com/.../releases/latest` by default). Override with `--metadata-url`.

## Standalone apply

```bash
sudo netwatch update --apply
sudo systemctl restart netwatch
```

Downloads the matching `linux_*` asset when published, verifies `sha256sums` when present, replaces the running binary atomically, and keeps `netwatch.bak` for rollback (`mv netwatch.bak netwatch`).

## apt-managed

Use `apt upgrade netwatch` and do **not** `--apply` over package-owned paths.

## Container

Replace the image tag / digest and recreate the container; data volume is preserved. The process reports the new binary version via `/api/v1/health` → `version` after restart (`netwatch_info` on `/metrics`).
