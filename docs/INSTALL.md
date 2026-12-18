# Install modes

## Standalone binary

The systemd unit expects the binary at `/usr/bin/netwatch` (same path as the `.deb`).

```bash
make static
sudo install -m 755 bin/netwatch /usr/bin/netwatch
sudo useradd --system --home-dir /var/lib/netwatch --shell /usr/sbin/nologin netwatch || true
sudo install -d -o netwatch -g netwatch -m 0750 /var/lib/netwatch
sudo cp deploy/netwatch.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now netwatch
```

Bootstrap the first admin token over the Unix socket (unit uses `--require-auth`):

```bash
sudo -u netwatch NETWATCH_SOCK=/var/lib/netwatch/netwatch.sock \
  netwatch token create --name admin --role admin
export NETWATCH_TOKEN=nw_…   # printed secret
netwatch status
```

Upgrade: `netwatch update --check-only` then `sudo netwatch update --apply` (atomic replace + `.bak` rollback) and `systemctl restart netwatch`. Prefer apt when installed from a `.deb`.

## Debian package

```bash
./scripts/package-deb.sh   # needs nfpm for a real .deb; otherwise ships a layout tarball
sudo dpkg -i dist/netwatch_*.deb
# or: sudo tar -C / -xzf dist/netwatch-*-linux-amd64.tgz
sudo systemctl enable --now netwatch
sudo -u netwatch NETWATCH_SOCK=/var/lib/netwatch/netwatch.sock netwatch token create --name admin --role admin
```

## Container

```bash
docker compose -f deploy/docker-compose.yml up -d --build
docker compose -f deploy/docker-compose.yml exec netwatch \
  /netwatch token create --name admin --role admin
# set NETWATCH_TOKEN from the printed secret; API is on host :19850
```

Volume `netwatch-data` persists `/data` (owned for nonroot uid 65532). Image runs with `--require-auth`. Add `CAP_NET_RAW` for ICMP.

## Fresh install check

1. `curl -sf http://127.0.0.1:19850/api/v1/ready`
2. Create a token over the socket (above), then:
   `NETWATCH_TOKEN=… netwatch add --name local --type http --target http://127.0.0.1:19850/api/v1/health`
3. `NETWATCH_TOKEN=… netwatch status`
