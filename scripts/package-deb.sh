#!/usr/bin/env bash
# Build a .deb via nfpm when available; otherwise produce a tarball install layout.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"
# The version comes from $VERSION, else the VERSION file, else the default below.
if [[ -z "${VERSION:-}" && -f VERSION ]]; then
  VERSION="$(tr -d '[:space:]' < VERSION)"
fi
VERSION="${VERSION:-0.4.0-m4}"
export VERSION
make static VERSION="$VERSION"
chmod +x deploy/deb/postinst deploy/deb/prerm
if command -v nfpm >/dev/null 2>&1; then
  mkdir -p dist
  # Expand ${VERSION} in nfpm.yaml into a file under dist/.
  sed "s/\${VERSION}/$VERSION/g" deploy/nfpm.yaml > dist/nfpm.yaml
  nfpm package -f dist/nfpm.yaml -p deb -t dist/
  rm -f dist/nfpm.yaml
  ls -la dist/*.deb
  echo "deb package written under dist/"
  exit 0
fi
TARBALL="dist/netwatch-${VERSION}-linux-amd64.tgz"
echo "nfpm not installed; writing $TARBALL"
rm -rf dist/stage
mkdir -p dist/stage/usr/bin dist/stage/usr/lib/systemd/system dist/stage/usr/share/doc/netwatch/examples
install -m 0755 bin/netwatch dist/stage/usr/bin/netwatch
install -m 0644 deploy/netwatch.service dist/stage/usr/lib/systemd/system/netwatch.service
install -m 0644 examples/monitors.example.yaml dist/stage/usr/share/doc/netwatch/examples/monitors.example.yaml
# List files only, owned by root. A directory entry such as ./ or ./lib would
# make "tar -C / -x" change the mode and owner of /, or replace the /lib link.
tar -C dist/stage -czf "$TARBALL" --owner=0 --group=0 --numeric-owner \
  usr/bin/netwatch \
  usr/lib/systemd/system/netwatch.service \
  usr/share/doc/netwatch/examples/monitors.example.yaml
rm -rf dist/stage
ls -la dist/
echo "Install: see docs/INSTALL.md (create the netwatch user and /var/lib/netwatch first)"
