#!/usr/bin/env bash
# SNMP checks and pings through the whole program, against Net-SNMP, over IPv4 and IPv6.
# The container has no network. The first run downloads its image and snmpd.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
IMAGE="netwatch-snmpd:$$"
WORK="$(mktemp -d /tmp/netwatch-snmp-XXXXXX)"

cleanup() {
  docker rmi "$IMAGE" >/dev/null 2>&1 || true
  W="${WORK#/tmp/}"
  rm -rf "/tmp/${W:?}"
}
trap cleanup EXIT

CGO_ENABLED=0 go build -C "$ROOT" -o "$WORK/netwatch" ./cmd/netwatch
# netwatch-snmpd:latest stays, as the next build's cache.
docker build -q --network host -t "$IMAGE" -t netwatch-snmpd:latest - >/dev/null <<'EOF'
FROM ubuntu:26.04
RUN apt-get update -qq && apt-get install -qqy --no-install-recommends snmpd && rm -rf /var/lib/apt/lists/*
EOF

cat >"$WORK/inside.sh" <<'EOF'
set -euo pipefail
AUTHS="MD5 SHA SHA-224 SHA-256 SHA-384 SHA-512"
PRIVS="DES AES AES-192 AES-256 AES-192-C AES-256-C"
{
  echo "agentaddress udp:127.0.0.1:161,udp6:[::1]:161"
  echo "sysName core-1"
  echo "rocommunity s3cret-one"
  echo "rocommunity6 s3cret-one"
  echo "createUser open"
  echo "rouser open noauth"
  for a in $AUTHS; do echo "createUser user-$a $a sign-pass-1"; echo "rouser user-$a auth"; done
  for p in $PRIVS; do echo "createUser user-$p SHA sign-pass-1 $p hide-pass-1"; echo "rouser user-$p priv"; done
} >/tmp/snmpd.conf
snmpd -f -Lo -C -c /tmp/snmpd.conf >/tmp/snmpd.log 2>&1 &
netwatch daemon --data-dir /tmp/data >/tmp/daemon.log 2>&1 &
export NETWATCH_SOCK=/tmp/data/netwatch.sock
for _ in $(seq 100); do netwatch health >/dev/null 2>&1 && break; sleep 0.1; done
for _ in $(seq 100); do snmpd_up=$(grep -c "NET-SNMP version" /tmp/snmpd.log || true); [ "$snmpd_up" -gt 0 ] && break; sleep 0.1; done

n=0 failed=0
# try WANTED_OUTCOME WANTED_TEXT FLAGS... adds a monitor, which checks it once.
try() {
  local outcome=$1 text=$2 got; shift 2
  n=$((n + 1))
  got=$(netwatch add --name "m$n" --interval 15m --timeout 2s "$@" 2>&1 | grep -v '^created') || true
  got="outcome=${got#*outcome=}"
  if [[ "$got" == "outcome=$outcome "*"msg="*"$text"* ]]; then echo "ok    $* -> $got"; else echo "WRONG $* -> $got (want $outcome $text)"; failed=1; fi
}
snmp() { local o=$1 t=$2 host=$3; shift 3; local p=(); for kv in "$@"; do p+=(--param "$kv"); done; try "$o" "$t" --type snmp --target "$host" "${p[@]}"; }

NAME=oid=1.3.6.1.2.1.1.5.0
for host in 127.0.0.1 ::1; do
  try ok "" --type icmp --target "$host"
  snmp ok "= core-1" "$host" version=1 community=s3cret-one $NAME
  snmp ok "= core-1" "$host" version=2c community=s3cret-one $NAME expect=core-1
  snmp fail "expected core-2" "$host" community=s3cret-one $NAME expect=core-2
  snmp timeout "the community" "$host" community=not-the-one
  snmp fail "no value" "$host" community=s3cret-one oid=1.3.6.1.2.1.1.99.0
  snmp ok "1.3.6.1.2.1.1.3.0 = " "$host" version=3 username=open
done
for a in $AUTHS; do snmp ok "= core-1" 127.0.0.1 version=3 username=user-$a auth_protocol=$a auth_password=sign-pass-1 $NAME; done
# With SHA, a key for AES-192 and AES-256 must be made longer, and Cisco does that in its own way.
for p in $PRIVS; do
  snmp ok "= core-1" ::1 version=3 username=user-$p auth_protocol=SHA auth_password=sign-pass-1 priv_protocol=$p priv_password=hide-pass-1 $NAME
done
snmp fail "refuses the user" 127.0.0.1 version=3 username=user-SHA-256 auth_protocol=SHA-256 auth_password=not-the-pass
# The two ways to make a key longer are not the same.
snmp timeout "the encryption" 127.0.0.1 version=3 username=user-AES-256-C auth_protocol=SHA auth_password=sign-pass-1 priv_protocol=AES-256 priv_password=hide-pass-1
snmp fail "refuses the user" 127.0.0.1 version=3 username=user-SHA-256 auth_protocol=SHA-256 auth_password=sign-pass-1 priv_protocol=AES priv_password=hide-pass-1
snmp timeout "the context" 127.0.0.1 version=3 username=open context=elsewhere
snmp fail "refuses the user" 127.0.0.1 version=3 username=nobody auth_protocol=SHA auth_password=sign-pass-1
snmp timeout "the encryption" 127.0.0.1 version=3 username=user-AES auth_protocol=SHA auth_password=sign-pass-1 priv_protocol=AES priv_password=not-the-pass

if netwatch status --json | grep -E 's3cret|sign-pass|hide-pass|not-the'; then echo "WRONG: the status holds a secret"; failed=1; fi
if grep -E 's3cret|sign-pass|hide-pass|not-the' /tmp/daemon.log; then echo "WRONG: the log holds a secret"; failed=1; fi
echo "$n checks"
[ $failed = 0 ] || tail -5 /tmp/snmpd.log
exit $failed
EOF
docker run --rm --name "netwatch-snmp-test-$$" --network none --sysctl net.ipv6.conf.all.disable_ipv6=0 --sysctl net.ipv6.conf.lo.disable_ipv6=0 \
  -v "$WORK/netwatch:/usr/local/bin/netwatch:ro" -v "$WORK/inside.sh:/inside.sh:ro" "$IMAGE" bash /inside.sh
