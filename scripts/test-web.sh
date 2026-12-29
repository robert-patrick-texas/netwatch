#!/usr/bin/env bash
# The web UI in a real browser: the daemon, behind the nginx server of docs/TLS.md.
# Two containers share one network that has no way out, so nothing here needs the Internet.
# The first run downloads the images, and Playwright into bin/web-test.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
source "${ROOT}/scripts/playwright.sh"
NGINX=nginx:stable-alpine
# WEB_TEST_SHOTS=DIR keeps the screenshots.
WORK="$(mktemp -d /tmp/netwatch-web-XXXXXX)"
PROXY="netwatch-ui-proxy-$$"

cleanup() {
  docker rm -f "$PROXY" >/dev/null 2>&1 || true
  W="${WORK#/tmp/}"
  rm -rf "/tmp/${W:?}"
}
trap cleanup EXIT

CGO_ENABLED=0 go build -C "$ROOT" -o "$WORK/netwatch" ./cmd/netwatch
mkdir "$WORK/certs" "$WORK/shots"
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj /CN=example.com -addext subjectAltName=DNS:example.com \
  -keyout "$WORK/certs/example.com.key" -out "$WORK/certs/example.com.pem" 2>/dev/null
awk '/^```nginx$/ { on = 1; next } /^```$/ { on = 0 } on' "$ROOT/docs/TLS.md" >"$WORK/default.conf"

docker run -d --name "$PROXY" --network none \
  -v "$WORK/default.conf:/etc/nginx/conf.d/default.conf:ro" -v "$WORK/certs:/etc/nginx/certs:ro" "$NGINX" >/dev/null
docker run --rm --name "netwatch-ui-test-$$" --network "container:$PROXY" --ipc=host \
  --user "$(id -u):$(id -g)" -e HOME=/tmp \
  -v "$WORK/netwatch:/usr/local/bin/netwatch:ro" -v "$ROOT/scripts/test-web.mjs:/w/test-web.mjs:ro" \
  -v "$NODE_MODULES:/w/node_modules:ro" -v "${WEB_TEST_SHOTS:-$WORK/shots}:/shots" -w /w \
  "$BROWSERS" node --test --test-reporter=spec test-web.mjs
