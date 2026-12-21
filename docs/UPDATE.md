# Updates

## Check only

```bash
netwatch update --check-only
```

This reads the latest release from the GitHub Releases API (`api.github.com/.../releases/latest`
by default). Use `--metadata-url` to read another URL that answers in the same format.

- GitHub answers 404 when the repository is private or has no published release. The command
  then says so and names `--metadata-url`.
- The version compare is numeric (`0.10.0` is newer than `0.9.0`). It ignores a suffix after
  `-`, so `0.4.0` does not count as newer than `0.4.0-m4`.

## Standalone apply

```bash
sudo netwatch update --apply
sudo systemctl restart netwatch
```

1. The command picks the release asset named `netwatch_<os>_<arch>`. It skips `.tar.gz`,
   `.tgz` and `.deb` assets.
2. It downloads the asset next to the running binary. The download stops at 256 MiB or after
   10 minutes.
3. If the release has a checksum file, the command checks the SHA-256 against it. A checksum
   file is an asset whose name starts with `sha256sums`, ends in `.sha256`, or holds
   `checksum`. A mismatch, or an asset that the file does not list, stops the update.
4. It copies the running binary to `netwatch.bak`, then renames the new binary over the old
   one. The rename is atomic: the path always holds a binary.

**A release with no checksum file installs without a check.** Publish `SHA256SUMS` with each
release.

To roll back: `mv netwatch.bak netwatch`, then restart.

## apt-managed

Use `apt upgrade netwatch` and do **not** `--apply` over package-owned paths.

## Container

Replace the image tag / digest and recreate the container; data volume is preserved. The process reports the new binary version via `/api/v1/health` → `version` after restart (`netwatch_info` on `/metrics`).
