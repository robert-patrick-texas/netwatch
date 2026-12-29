#!/usr/bin/env bash
# M1/M2 smoke: daemon + HTTP fixture + ICMP + pause/resume + restart + spread/buckets/kill
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BIN="${ROOT}/bin/netwatch"
DATA="$(mktemp -d /tmp/netwatch-smoke-XXXXXX)"
# Override the ports when another run may hold them.
HTTP_PORT="${SMOKE_HTTP_PORT:-19851}"
ADDR="127.0.0.1:${HTTP_PORT}"
export NETWATCH_URL="http://${ADDR}"

cleanup() {
  if [[ -n "${DAEMON_PID:-}" ]] && kill -0 "$DAEMON_PID" 2>/dev/null; then
    kill "$DAEMON_PID" 2>/dev/null || true
    wait "$DAEMON_PID" 2>/dev/null || true
  fi
  if [[ -n "${FIXTURE_PID:-}" ]] && kill -0 "$FIXTURE_PID" 2>/dev/null; then
    kill "$FIXTURE_PID" 2>/dev/null || true
  fi
  DR="${DATA#/tmp/}"
  rm -rf "/tmp/${DR:?}"
}
trap cleanup EXIT

fail() { echo "SMOKE FAIL: $*" >&2; exit 1; }

export FIX_PORT="${SMOKE_FIX_PORT:-19852}"
python3 - <<'PY' &
from http.server import BaseHTTPRequestHandler, HTTPServer
import os
state = {"code": 200}
class H(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/fail":
            state["code"] = 500
            self.send_response(200); self.end_headers(); self.wfile.write(b"armed")
            return
        if self.path == "/ok":
            state["code"] = 200
            self.send_response(200); self.end_headers(); self.wfile.write(b"recovered")
            return
        self.send_response(state["code"]); self.end_headers(); self.wfile.write(b"fixture")
    def log_message(self, *a): pass
HTTPServer(("127.0.0.1", int(os.environ["FIX_PORT"])), H).serve_forever()
PY
FIXTURE_PID=$!
sleep 0.3

"$BIN" daemon --data-dir "$DATA" --http "$ADDR" --workers 8 &
DAEMON_PID=$!

for i in $(seq 1 50); do
  if curl -sf "$NETWATCH_URL/api/v1/health" >/dev/null; then break; fi
  sleep 0.1
done
curl -sf "$NETWATCH_URL/api/v1/health" >/dev/null || fail "health"

echo "== add HTTP monitor =="
"$BIN" add --name local-http --type http --target "http://127.0.0.1:${FIX_PORT}/" --interval 10s

echo "== add ICMP monitor =="
"$BIN" add --name local-icmp --type icmp --target 127.0.0.1 --interval 10s

HTTP_ID=$("$BIN" status --json | python3 -c 'import json,sys; rows=json.load(sys.stdin); print([r["monitor_id"] for r in rows if r["name"]=="local-http"][0])')
ICMP_ID=$("$BIN" status --json | python3 -c 'import json,sys; rows=json.load(sys.stdin); print([r["monitor_id"] for r in rows if r["name"]=="local-icmp"][0])')

python3 - <<PY
import json, urllib.request, os, sys
base=os.environ["NETWATCH_URL"]
rows=json.load(urllib.request.urlopen(base+"/api/v1/status"))
by={r["name"]:r for r in rows}
h=by["local-http"]
assert h["state"]=="healthy", h
assert h["interval_source"]=="monitor", h
ic=by["local-icmp"]
# With CAP_NET_RAW: healthy; without: unknown + collector_degraded, not down
if ic["last_outcome"]=="ok":
    assert ic["state"]=="healthy", ic
else:
    assert ic.get("collector_degraded") or ic["last_outcome"]=="error", ic
    assert ic["state"] in ("unknown","healthy"), ic
print("status asserts ok http=", h["state"], "icmp=", ic["state"], ic["last_outcome"])
PY

echo "== force failure =="
curl -sf "http://127.0.0.1:${FIX_PORT}/fail" >/dev/null
for i in 1 2 3; do "$BIN" check "$HTTP_ID" >/dev/null; done
python3 - <<PY
import json, urllib.request, os
rows=json.load(urllib.request.urlopen(os.environ["NETWATCH_URL"]+"/api/v1/status"))
h=[r for r in rows if r["name"]=="local-http"][0]
assert h["state"]=="down", h
print("down ok")
PY

echo "== recovery =="
curl -sf "http://127.0.0.1:${FIX_PORT}/ok" >/dev/null
for i in 1 2; do "$BIN" check "$HTTP_ID" >/dev/null; done
python3 - <<PY
import json, urllib.request, os
rows=json.load(urllib.request.urlopen(os.environ["NETWATCH_URL"]+"/api/v1/status"))
h=[r for r in rows if r["name"]=="local-http"][0]
assert h["state"]=="healthy", h
print("recover ok")
PY

echo "== pause / resume =="
"$BIN" pause "$HTTP_ID" >/dev/null
"$BIN" status --json | python3 -c 'import json,sys; h=[r for r in json.load(sys.stdin) if r["name"]=="local-http"][0]; assert h["paused"]'
"$BIN" resume "$HTTP_ID" >/dev/null

echo "== maint =="
"$BIN" maint "$HTTP_ID" --for 5m >/dev/null
"$BIN" status --json | python3 -c 'import json,sys; h=[r for r in json.load(sys.stdin) if r["name"]=="local-http"][0]; assert h["maintenance"]'
"$BIN" maint "$HTTP_ID" --clear >/dev/null
"$BIN" status --json | python3 -c 'import json,sys; h=[r for r in json.load(sys.stdin) if r["name"]=="local-http"][0]; assert not h["maintenance"]'

echo "== reject bad group =="
code=$(curl -s -o $DATA/nw-grp.json -w "%{http_code}" -X POST "$NETWATCH_URL/api/v1/groups" \
  -H 'Content-Type: application/json' \
  -d '{"name":"orphan","parent_id":"does-not-exist","interval":"30s"}')
[[ "$code" == "400" ]] || fail "expected 400 for orphan group, got $code"
"$BIN" status >/dev/null || fail "status broken after bad group"

echo "== restart daemon =="
kill "$DAEMON_PID"
wait "$DAEMON_PID" 2>/dev/null || true
"$BIN" daemon --data-dir "$DATA" --http "$ADDR" --workers 8 &
DAEMON_PID=$!
for i in $(seq 1 50); do
  if curl -sf "$NETWATCH_URL/api/v1/health" >/dev/null; then break; fi
  sleep 0.1
done
"$BIN" check "$HTTP_ID" >/dev/null
"$BIN" history "$HTTP_ID" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert len(d)>=1; print("observations", len(d), "latest", d[0]["outcome"])'

echo "== web UI =="
curl -sf "$NETWATCH_URL/" | grep -q netwatch
curl -sf "$NETWATCH_URL/api/v1/status" | grep -q local-http

echo "== M2 spread + buckets + avail =="
"$BIN" add --name spread-http --type http --target "http://127.0.0.1:${FIX_PORT}/" --interval 10s --spread-n 3 >$DATA/nw-spread-add.txt
SPREAD_ID=$("$BIN" status --json | python3 -c 'import json,sys; print([r["monitor_id"] for r in json.load(sys.stdin) if r["name"]=="spread-http"][0])')
# Immediate check uses spread; may take ~interval/n spacing — allow longer
out=$("$BIN" check "$SPREAD_ID") || fail "spread check failed"
echo "$out" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d.get("sent",0)>=1, d; assert d.get("outcome") in ("ok","degraded"), d; print("spread ok sent", d.get("sent"), "ok", d.get("ok"))'
"$BIN" buckets "$SPREAD_ID" --window 1h | python3 -c 'import json,sys; d=json.load(sys.stdin); assert isinstance(d,list); print("buckets", len(d))'
"$BIN" avail "$SPREAD_ID" --window 1h | python3 -c 'import json,sys; d=json.load(sys.stdin); assert "availability" in d or "sla_tier" in d; print("avail", d.get("sla_tier"), d.get("availability"))'

echo "== M2 kill -9 mid-flight + restart replay =="
# Queue a check then hard-kill; restart must still serve history
("$BIN" check "$HTTP_ID" >/dev/null &) || true
sleep 0.05
kill -9 "$DAEMON_PID" 2>/dev/null || true
wait "$DAEMON_PID" 2>/dev/null || true
"$BIN" daemon --data-dir "$DATA" --http "$ADDR" --workers 8 &
DAEMON_PID=$!
for i in $(seq 1 50); do
  if curl -sf "$NETWATCH_URL/api/v1/health" >/dev/null; then break; fi
  sleep 0.1
done
curl -sf "$NETWATCH_URL/api/v1/health" | python3 -c 'import json,sys; h=json.load(sys.stdin); assert h.get("ok"); print("health after kill", h.get("spool_checkpoint_seq"))'
"$BIN" history "$HTTP_ID" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert len(d)>=1; print("history after kill-9", len(d))'

# Optional: ICMP must not false-positive on blackhole when caps present
if getcap "$BIN" 2>/dev/null | grep -q cap_net_raw; then
  echo "== ICMP blackhole (must timeout, not ok) =="
  "$BIN" add --name blackhole --type icmp --target 192.0.2.1 --interval 15m >$DATA/nw-bh-add.txt
  BH=$("$BIN" status --json | python3 -c 'import json,sys; print([r["monitor_id"] for r in json.load(sys.stdin) if r["name"]=="blackhole"][0])')
  # add already performed one check; history must show timeout/error (not ok)
  "$BIN" history "$BH" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d and d[0]["outcome"] in ("timeout","error"), d'
  ping -c 2 -W1 127.0.0.1 >/dev/null 2>&1 || true
  out=""
  for attempt in 1 2 3; do
    if out=$("$BIN" check "$BH" 2>$DATA/nw-bh-err.txt); then
      break
    fi
    sleep 1
  done
  [[ -n "$out" ]] || fail "blackhole check failed: $(cat $DATA/nw-bh-err.txt 2>/dev/null)"
  echo "$out" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d.get("outcome") in ("timeout","error"), d'
fi

echo "== M3 auth + status page isolation =="
TOK_JSON=$("$BIN" token create --name smoke-admin --role admin)
SECRET=$(echo "$TOK_JSON" | python3 -c 'import json,sys; print(json.load(sys.stdin)["secret"])')
export NETWATCH_TOKEN="$SECRET"
VIEW_JSON=$(curl -sf -X POST "$NETWATCH_URL/api/v1/tokens" -H "Authorization: Bearer $SECRET" -H 'Content-Type: application/json' -d '{"name":"v","role":"viewer"}')
VIEW=$(echo "$VIEW_JSON" | python3 -c 'import json,sys; print(json.load(sys.stdin)["secret"])')
code=$(curl -s -o $DATA/nw-forbid.json -w "%{http_code}" -X POST "$NETWATCH_URL/api/v1/monitors" \
  -H "Authorization: Bearer $VIEW" -H 'Content-Type: application/json' \
  -d '{"name":"nope","type":"http","target":"http://127.0.0.1/"}')
[[ "$code" == "403" ]] || fail "viewer write expected 403 got $code"

"$BIN" status-page create --slug smoke --title "Smoke Public" --public --monitors "$HTTP_ID" >$DATA/nw-sp.json
curl -sf "$NETWATCH_URL/api/v1/public/status/smoke" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["title"]; assert "127.0.0.1" not in json.dumps(d); print("public ok", d["monitors"][0]["name"])'
code=$(curl -s -o /dev/null -w "%{http_code}" "$NETWATCH_URL/api/v1/public/status/does-not-exist")
[[ "$code" == "404" ]] || fail "missing public page"

echo "== M3 DNS probe =="
"$BIN" add --name dns-local --type dns --target localhost --interval 15m >$DATA/nw-dns.txt || fail "dns add"
DNS_ID=$("$BIN" status --json | python3 -c 'import json,sys; print([r["monitor_id"] for r in json.load(sys.stdin) if r["name"]=="dns-local"][0])')
"$BIN" history "$DNS_ID" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d; print("dns outcome", d[0]["outcome"])'

echo "== M3 import preview =="
cat > "$DATA/nw-import.yaml" <<YAML
version: 1
monitors:
  - name: imported-http
    type: http
    target: http://127.0.0.1:${FIX_PORT}/
    interval: 15m
YAML
"$BIN" import --preview --json "$DATA/nw-import.yaml" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d.get("preview"); assert d["results"][0]["action"]=="create"; print("import preview ok")'

echo "== M4 ready + metrics + backup/restore + sock CLI =="
curl -sf "$NETWATCH_URL/api/v1/ready" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d.get("ready") is True'
curl -sf "$NETWATCH_URL/metrics" | grep -q netwatch_probe_starts_total || fail "metrics"
ARCH="$DATA/backup-smoke.tgz"
kill "$DAEMON_PID"
wait "$DAEMON_PID" 2>/dev/null || true
DAEMON_PID=""
"$BIN" backup --data-dir "$DATA" --out "$ARCH" >/dev/null
REST="$DATA/restore-target"
"$BIN" restore --data-dir "$REST" --from "$ARCH" >/dev/null
[[ -f "$REST/netwatch.db" ]] || fail "restore missing db"
"$BIN" daemon --data-dir "$REST" --http "$ADDR" --workers 8 --tls-self-signed &
DAEMON_PID=$!
for i in $(seq 1 50); do
  curl -sk "https://${ADDR}/api/v1/health" >/dev/null && break
  sleep 0.1
done
curl -sk "https://${ADDR}/api/v1/health" | python3 -c 'import json,sys; assert json.load(sys.stdin).get("ok")'
export NETWATCH_SOCK="$REST/netwatch.sock"
unset NETWATCH_URL
"$BIN" health | python3 -c 'import json,sys; assert json.load(sys.stdin).get("ok")'
echo "M4 tls+backup+sock ok"
# Point the update check at the fixture so the smoke test stays offline.
"$BIN" update --check-only --metadata-url "http://127.0.0.1:${FIX_PORT}/" >"$DATA/nw-upd.json" || true
python3 -c 'import json,sys; json.load(open(sys.argv[1]))' "$DATA/nw-upd.json" || fail "update json"

echo "SMOKE OK"
