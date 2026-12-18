#!/usr/bin/env bash
# Build a .deb via nfpm when available; otherwise produce a tarball install layout.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"
VERSION="${VERSION:-0.4.0-m4}"
export VERSION
make static VERSION="$VERSION"
chmod +x deploy/deb/postinst deploy/deb/prerm
if command -v nfpm >/dev/null 2>&1; then
  mkdir -p dist
  # Expand ${VERSION} in nfpm.yaml
  sed "s/\${VERSION}/$VERSION/g" deploy/nfpm.yaml > /tmp/netwatch-nfpm.yaml
  nfpm package -f /tmp/netwatch-nfpm.yaml -p deb -t dist/
  ls -la dist/*.deb
  echo "deb package written under dist/"
  exit 0
fi
echo "nfpm not installed; writing dist/netwatch-${VERSION}-linux-amd64.tgz"
mkdir -p dist/stage/usr/bin dist/stage/lib/systemd/system dist/stage/usr/share/doc/netwatch/examples
cp bin/netwatch dist/stage/usr/bin/
cp deploy/netwatch.service dist/stage/lib/systemd/system/
cp examples/monitors.example.yaml dist/stage/usr/share/doc/netwatch/examples/
tar -C dist/stage -czf "dist/netwatch-${VERSION}-linux-amd64.tgz" .
rm -rf dist/stage
ls -la dist/
echo "Install: tar -C / -xzf dist/netwatch-${VERSION}-linux-amd64.tgz && systemctl enable --now netwatch"
