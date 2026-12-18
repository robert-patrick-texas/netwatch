# TLS listen modes

| Mode | Flags | Notes |
|---|---|---|
| Plain HTTP | (default) | Loopback `127.0.0.1:19850`; use behind a reverse proxy |
| Reverse proxy | `--trusted-proxies=CIDR,…` | Honors `X-Forwarded-For` / `X-Forwarded-Proto` **only** from listed peers |
| File cert | `--tls-cert CERT --tls-key KEY` | Existing PEM; reload by restart |
| Self-signed | `--tls-self-signed` | Persists under `<data-dir>/tls/{cert,key}.pem` |
| ACME | `--acme-domain HOST [--acme-email E] [--acme-cache DIR]` | Let's Encrypt via `autocert`; prefers `:443` if still on the default loopback addr |

Unix socket stays plain HTTP with same-UID peer-cred admin (no TLS).

Examples:

```bash
netwatch daemon --tls-self-signed --http 0.0.0.0:8443 --require-auth
netwatch daemon --tls-cert /etc/certs/fullchain.pem --tls-key /etc/certs/privkey.pem --http :443
netwatch daemon --http 127.0.0.1:19850 --trusted-proxies 10.0.0.0/8
```
