# shellcheck shell=bash
# Sourced by the scripts that use a browser. It sets BROWSERS, the image with Chromium,
# and NODE_MODULES, which holds the Playwright package of the same version. The first
# run downloads both.
PLAYWRIGHT=1.66.1
BROWSERS="mcr.microsoft.com/playwright:v${PLAYWRIGHT}"
PLAYWRIGHT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/bin/web-test"
NODE_MODULES="${PLAYWRIGHT_DIR}/node_modules"

if ! grep -qs "\"version\": \"$PLAYWRIGHT\"" "$NODE_MODULES/playwright/package.json"; then
  mkdir -p "$PLAYWRIGHT_DIR"
  docker run --rm --user "$(id -u):$(id -g)" -e HOME=/tmp -v "$PLAYWRIGHT_DIR:/w" -w /w "$BROWSERS" \
    npm install --no-save --no-package-lock --no-audit --no-fund "playwright@$PLAYWRIGHT"
fi
