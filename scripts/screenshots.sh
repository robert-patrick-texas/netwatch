#!/usr/bin/env bash
# Takes the pictures in docs/images from a running netwatch that holds
# examples/public-services.yaml and has a public status page:
#   NETWATCH_URL=http://127.0.0.1:19850 NETWATCH_TOKEN=nw_... scripts/screenshots.sh [DIR]
# The token needs the role operator, for the edit form. The script changes nothing in netwatch.
# It writes no picture when a page has an error, or shows a name or an address of this computer.
# net::ERR_NETWORK_CHANGED means that a container started or stopped meanwhile: run it again.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
source "${ROOT}/scripts/playwright.sh"
export NETWATCH_URL="${NETWATCH_URL:-http://127.0.0.1:19850}"
export NETWATCH_TOKEN="${NETWATCH_TOKEN:-}"
mkdir -p "${1:-$ROOT/docs/images}"
OUT="$(cd "${1:-$ROOT/docs/images}" && pwd)"
# The words that no picture may show.
PRIVATE_WORDS="$(hostname -s) $(hostname -I) $(id -un)"
export PRIVATE_WORDS

docker run --rm --init --network host --ipc=host --user "$(id -u):$(id -g)" -e HOME=/tmp \
  -e NETWATCH_URL -e NETWATCH_TOKEN -e PRIVATE_WORDS \
  -v "$ROOT/scripts/screenshots.mjs:/w/screenshots.mjs:ro" -v "$NODE_MODULES:/w/node_modules:ro" \
  -v "$OUT:/out" -w /w "$BROWSERS" node screenshots.mjs
