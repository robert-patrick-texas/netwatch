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

ICMP checks use unprivileged ICMP sockets where `net.ipv4.ping_group_range` lets the `netwatch`
group open them. That setting is for IPv6 too. Where it does not, uncomment the `CAP_NET_RAW` lines in the unit.

Bootstrap the first admin token over the Unix socket (unit uses `--require-auth`):

```bash
sudo -u netwatch NETWATCH_SOCK=/var/lib/netwatch/netwatch.sock \
  netwatch token create --name admin --role admin
export NETWATCH_TOKEN=nw_…   # printed secret
netwatch status
```

Upgrade: `netwatch update --check-only` then `sudo netwatch update --apply` (atomic replace + `.bak` rollback) and `systemctl restart netwatch`. Prefer apt when installed from a `.deb`: the package restarts a running service on upgrade, and stops it only on removal.

## Debian package

```bash
./scripts/package-deb.sh   # the .deb needs nfpm or Docker; the tarball is always built
sudo dpkg -i dist/netwatch_*.deb
sudo systemctl enable --now netwatch
sudo -u netwatch NETWATCH_SOCK=/var/lib/netwatch/netwatch.sock netwatch token create --name admin --role admin
```

The package creates the `netwatch` user and `/var/lib/netwatch`, and puts the unit in
`/usr/lib/systemd/system`. The version comes from `$VERSION`, else the `VERSION` file.

Without nfpm and Docker, there is no `.deb`: install from the tarball,
`dist/netwatch-<version>-linux-amd64.tgz`. It holds only the binary, the unit and the example,
owned by root. It does not create the user or the data directory, so do that first:

```bash
sudo useradd --system --home-dir /var/lib/netwatch --shell /usr/sbin/nologin netwatch || true
sudo install -d -o netwatch -g netwatch -m 0750 /var/lib/netwatch
sudo tar -C / -xzf dist/netwatch-*-linux-amd64.tgz
sudo systemctl daemon-reload && sudo systemctl enable --now netwatch
```

## Container

```bash
docker compose -f deploy/docker-compose.yml up -d --build
docker compose -f deploy/docker-compose.yml exec -e NETWATCH_SOCK=/data/netwatch.sock netwatch \
  /netwatch token create --name admin --role admin
# set NETWATCH_TOKEN from the printed secret; API is on host :19850
```

Volume `netwatch-data` persists `/data` (owned for nonroot uid 65532). Image runs with `--require-auth`, so the first token must come over the Unix socket, as above: loopback HTTP inside the container also needs a token. Add `CAP_NET_RAW` for ICMP.

## Open the web UI

The daemon serves the web UI on its HTTP address, which is loopback unless you change it.

- **From your own computer, with nothing to set up:** `ssh -L 19850:127.0.0.1:19850 HOST`, then
  open `http://127.0.0.1:19850/`.
- **For other people:** put a reverse proxy or a certificate in front of it (`docs/TLS.md`).

The page asks for a token. (A daemon without `--require-auth` asks for none on loopback, until
you make the first token.) A `viewer` token sees everything on the page and changes nothing. An
`operator` token also adds, edits, pauses and deletes monitors and groups.

## Fresh install check

1. `curl -sf http://127.0.0.1:19850/api/v1/ready`
2. Create a token over the socket (above), then:
   `NETWATCH_TOKEN=… netwatch add --name local --type http --target http://127.0.0.1:19850/api/v1/health`
3. `NETWATCH_TOKEN=… netwatch status`
