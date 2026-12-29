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

The web UI and the API work at the root of a name, and under a path such as
`https://example.com/netwatch/`. Every address in the web UI is relative to its page.

Start the daemon on loopback. Ask for a token on every request, and name the proxy:

```bash
netwatch daemon --http 127.0.0.1:19850 --require-auth --trusted-proxies 127.0.0.1/32
```

Then give nginx (1.25.1 or newer) this server. `make test-web` runs the web UI through it.

```nginx
server {
    listen 443 ssl;
    listen [::]:443 ssl;
    http2 on;
    server_name example.com;
    ssl_certificate     /etc/nginx/certs/example.com.pem;
    ssl_certificate_key /etc/nginx/certs/example.com.key;

    # Without the last slash, a browser would look for the files one level too high.
    location = /netwatch {
        return 301 /netwatch/;
    }

    location /netwatch/ {
        # The slash after the port takes /netwatch off the path.
        proxy_pass http://127.0.0.1:19850/;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $host;
        # Only the address that nginx sees. A client can write its own X-Forwarded-For.
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;

        # The live stream: pass on each event at once, and keep a quiet stream open.
        proxy_buffering off;
        proxy_read_timeout 1h;
    }
}
```

To serve netwatch at the root of a name, use `location / { … }` with the same lines, and
leave out the first `location`. Keep `http2 on`: with HTTP/1.1, a browser opens only six
connections to a name, and each open netwatch page holds one for the live stream.

- **Sign-in:** the web UI asks for a token. It keeps the token in the browser's
  `localStorage` and sends it in the `Authorization` header, never in an address, so it
  does not reach the proxy's access log. Every page of the same name, under any path, can
  read `localStorage`: give netwatch a name of its own when you do not trust the others.
- **On another port than 443,** pass the port on: `proxy_set_header Host $http_host;`. Without it,
  the daemon can take a write from a browser for one from another site, and answers 403.
- With `--trusted-proxies`, the daemon takes the client address from `X-Forwarded-For`: the
  first address from the right that is not a trusted proxy.
- Loopback bootstrap (admin with no token) never applies to a request that carries
  `X-Forwarded-For`, `Forwarded` or `X-Real-IP`. A proxy on the same host that sends one of
  these headers does not pass admin to remote clients.
- A proxy that sends none of them makes every client look local. Create a token, or start the
  daemon with `--require-auth`, before you put a proxy in front of it.
- Public status pages work under the path too: `https://example.com/netwatch/status/ops`.

## Without a proxy

The daemon drops a client that takes more than 10 seconds for its headers or 30 seconds for its
body, and a connection that is idle for 2 minutes.

```bash
netwatch daemon --tls-self-signed --http 0.0.0.0:8443 --require-auth
netwatch daemon --tls-cert /etc/certs/fullchain.pem --tls-key /etc/certs/privkey.pem --http :443
```
