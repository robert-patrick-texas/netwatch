# Install modes

## Standalone binary

```bash
make static
sudo install -m 755 bin/netwatch /usr/local/bin/netwatch
sudo useradd --system --home-dir /var/lib/netwatch --shell /usr/sbin/nologin netwatch || true
sudo install -d -o netwatch -g netwatch -m 0750 /var/lib/netwatch
sudo cp deploy/netwatch.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now netwatch
```

Upgrade: `netwatch update --check-only` then `sudo netwatch update --apply` (atomic replace + `.bak` rollback) and `systemctl restart netwatch`. Prefer apt when installed from a `.deb`.

## Debian package

```bash
./scripts/package-deb.sh   # needs nfpm for a real .deb; otherwise ships a layout tarball
sudo dpkg -i dist/netwatch_*.deb
sudo systemctl enable --now netwatch
```

## Container

```bash
docker compose -f deploy/docker-compose.yml up -d --build
```

Volume `netwatch-data` persists `/data`. Image runs as nonroot with `--require-auth`. Add `CAP_NET_RAW` for ICMP.

## Fresh install check

1. `curl -sf http://127.0.0.1:19850/api/v1/ready`
2. `netwatch add --name local --type http --target http://127.0.0.1:19850/api/v1/health`
3. `netwatch status`
