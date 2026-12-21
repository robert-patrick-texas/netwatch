# TLS listen modes

| Mode | Flags | Notes |
|---|---|---|
| Plain HTTP | (default) | Loopback `127.0.0.1:19850`; use behind a reverse proxy |
| Reverse proxy | `--trusted-proxies=CIDR,…` | Honors `X-Forwarded-For` / `X-Forwarded-Proto` **only** from listed peers |
| File cert | `--tls-cert CERT --tls-key KEY` | Existing PEM; reload by restart |
| Self-signed | `--tls-self-signed` | Persists under `<data-dir>/tls/{cert,key}.pem` |
| ACME | `--acme-domain HOST [--acme-email E] [--acme-cache DIR]` | Let's Encrypt via `autocert`; prefers `:443` if still on the default loopback addr |

Unix socket stays plain HTTP with same-UID peer-cred admin (no TLS).

TLS needs TLS 1.2 or newer. The self-signed certificate names `netwatch.local`, `localhost`,
`127.0.0.1` and `::1`, and lasts one year. Delete the two files and restart to make a new one.

## Behind a reverse proxy

- With `--trusted-proxies`, the daemon takes the client address from `X-Forwarded-For`: the
  first address from the right that is not a trusted proxy.
- Loopback bootstrap (admin with no token) never applies to a request that carries
  `X-Forwarded-For`, `Forwarded` or `X-Real-IP`. A proxy on the same host that sends one of
  these headers does not pass admin to remote clients.
- A proxy that sends none of them makes every client look local. Create a token, or start the
  daemon with `--require-auth`, before you put a proxy in front of it.

Examples:

```bash
netwatch daemon --tls-self-signed --http 0.0.0.0:8443 --require-auth
netwatch daemon --tls-cert /etc/certs/fullchain.pem --tls-key /etc/certs/privkey.pem --http :443
netwatch daemon --http 127.0.0.1:19850 --trusted-proxies 10.0.0.0/8
```
