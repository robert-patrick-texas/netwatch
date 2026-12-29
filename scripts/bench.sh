#!/usr/bin/env bash
# Provisional M4 benchmark profile (scaled; set BENCH_N=1000 for full profile).
# Reports hardware, lag, RSS, probe starts. SQLite local disk.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BIN="${ROOT}/bin/netwatch"
N="${BENCH_N:-50}"
DURATION="${BENCH_DURATION:-45}"
DATA="$(mktemp -d /var/tmp/netwatch-bench-XXXXXX)" # a disk: /tmp is often in memory
ADDR="${BENCH_ADDR:-127.0.0.1:19861}"
export NETWATCH_URL="http://${ADDR}"

cleanup() {
  [[ -n "${DAEMON_PID:-}" ]] && kill "$DAEMON_PID" 2>/dev/null || true
  [[ -n "${DAEMON_PID:-}" ]] && wait "$DAEMON_PID" 2>/dev/null || true
  DR="${DATA#/var/tmp/}"
  rm -rf "/var/tmp/${DR:?}"
}
trap cleanup EXIT

make -C "$ROOT" build VERSION=bench >/dev/null
"$BIN" daemon --data-dir "$DATA" --http "$ADDR" --workers 64 &
DAEMON_PID=$!
for i in $(seq 1 40); do
  curl -sf "$NETWATCH_URL/api/v1/health" >/dev/null && break
  sleep 0.1
done

echo "== hardware =="
uname -a
nproc
grep -m1 'model name' /proc/cpuinfo || true
df -h "$DATA" | tail -1

SPREAD_N=$(( N * 20 / 100 ))
echo "== adding ${N} monitors (20% spread-n=5) =="
# An import: "add" would wait for the first check of each monitor.
# Point at local health — cheap, exercises scheduler not network variance.
{
  echo "monitors:"
  for i in $(seq 1 "$N"); do
    spread=1
    [[ "$i" -le "$SPREAD_N" ]] && spread=5
    echo "  - {name: b$i, type: http, target: 'http://${ADDR}/api/v1/health', interval: 10s, spread_n: $spread}"
  done
} > "$DATA/bench.yaml"
"$BIN" import "$DATA/bench.yaml" >/dev/null
sleep 11 # each monitor waits for its first slot

START=$(date +%s)
START_PROBES=$(curl -sf "$NETWATCH_URL/api/v1/health" | python3 -c 'import sys,json; print(json.load(sys.stdin).get("probe_starts",0))')
sleep "$DURATION"
END=$(date +%s)
H=$(curl -sf "$NETWATCH_URL/api/v1/health")
END_PROBES=$(echo "$H" | python3 -c 'import sys,json; print(json.load(sys.stdin).get("probe_starts",0))')
MISS=$(echo "$H" | python3 -c 'import sys,json; print(json.load(sys.stdin).get("missed_work",0))')
WAITING=$(echo "$H" | python3 -c 'import sys,json; print(json.load(sys.stdin).get("spool_waiting",0))')
STORAGE=$(df -T "$DATA" | awk 'NR==2{print $2}')
RSS=$(ps -o rss= -p "$DAEMON_PID" | tr -d ' ')
ASSIGNED=$(( N * DURATION / 10 )) # 10s interval → expected starts ≈ N*duration/10
ACTUAL=$(( END_PROBES - START_PROBES ))

cat <<EOF
== results ==
db_mode: sqlite
storage: $STORAGE
duration_s: $((END-START))
monitors: $N
spread_5_count: $SPREAD_N
interval: 10s
assigned_probe_starts_est: $ASSIGNED
actual_probe_starts: $ACTUAL
missed_work: $MISS
results_waiting: $WAITING
rss_kib: $RSS
spool_size: $(echo "$H" | python3 -c 'import sys,json; print(json.load(sys.stdin).get("spool_size",0))')
metrics: $NETWATCH_URL/metrics
EOF

# Persist a short note for docs/BENCH.md consumers
mkdir -p "$ROOT/docs"
{
  echo "# Bench snapshot (generated)"
  echo
  echo "- When: $(date -u +%Y-%m-%dT%H:%MZ)"
  # No host name: this file is committed.
  echo "- Arch: $(uname -m), $(nproc) CPUs"
  echo "- N=$N duration=${DURATION}s interval=10s workers=64 sqlite on $STORAGE"
  echo "- assigned≈$ASSIGNED actual=$ACTUAL missed=$MISS waiting=$WAITING rss_kib=$RSS"
  echo "- Full 1000@1m profile: \`BENCH_N=1000 BENCH_DURATION=120 ./scripts/bench.sh\` (agree limits before capacity claims)"
} > "$ROOT/docs/BENCH.md"
echo "wrote docs/BENCH.md"
