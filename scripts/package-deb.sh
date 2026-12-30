#!/usr/bin/env bash
# Build the install tarball, and the .deb with nfpm: the nfpm on PATH, else its
# container image (NFPM_IMAGE), run with no network.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"
# The version comes from $VERSION, else the VERSION file, else the default below.
if [[ -z "${VERSION:-}" && -f VERSION ]]; then
  VERSION="$(tr -d '[:space:]' < VERSION)"
fi
VERSION="${VERSION:-dev}"
export VERSION
make static VERSION="$VERSION"
if grep -aqF -e "$(go env GOMODCACHE)" -e "$ROOT/" bin/netwatch; then
  echo "bin/netwatch holds paths of this computer: build it with -trimpath" >&2
  exit 1
fi
chmod +x deploy/deb/postinst deploy/deb/prerm
mkdir -p dist
NFPM_IMAGE="${NFPM_IMAGE:-goreleaser/nfpm:v2.49.2}"
# Expand ${VERSION} in nfpm.yaml into a file under dist/.
sed "s/\${VERSION}/$VERSION/g" deploy/nfpm.yaml > dist/nfpm.yaml
if command -v nfpm >/dev/null 2>&1; then
  nfpm package -f dist/nfpm.yaml -p deb -t dist/
elif command -v docker >/dev/null 2>&1; then
  docker run --rm --network none --user "$(id -u):$(id -g)" -v "$ROOT:/src" -w /src \
    "$NFPM_IMAGE" package -f dist/nfpm.yaml -p deb -t dist/
else
  echo "nfpm and docker not found: no .deb, the tarball only" >&2
fi
rm -f dist/nfpm.yaml
TARBALL="dist/netwatch-${VERSION}-linux-amd64.tgz"
echo "writing $TARBALL"
rm -rf dist/stage
mkdir -p dist/stage/usr/bin dist/stage/usr/lib/systemd/system dist/stage/usr/share/doc/netwatch/examples
install -m 0755 bin/netwatch dist/stage/usr/bin/netwatch
install -m 0644 deploy/netwatch.service dist/stage/usr/lib/systemd/system/netwatch.service
install -m 0644 examples/monitors.example.yaml dist/stage/usr/share/doc/netwatch/examples/monitors.example.yaml
install -m 0644 internal/buildinfo/licenses.txt dist/stage/usr/share/doc/netwatch/copyright
# List files only, owned by root. A directory entry such as ./ or ./lib would
# make "tar -C / -x" change the mode and owner of /, or replace the /lib link.
tar -C dist/stage -czf "$TARBALL" --owner=0 --group=0 --numeric-owner \
  usr/bin/netwatch \
  usr/lib/systemd/system/netwatch.service \
  usr/share/doc/netwatch/examples/monitors.example.yaml \
  usr/share/doc/netwatch/copyright
rm -rf dist/stage
ls -la dist/
echo "Install: see docs/INSTALL.md (create the netwatch user and /var/lib/netwatch first)"
