#!/usr/bin/env bash
# Build every release file into dist/, from a clean tree:
#   netwatch_linux_amd64             the static binary ("netwatch update --apply" takes it)
#   netwatch_VERSION_amd64.deb       the Debian package
#   netwatch-VERSION-linux-amd64.tgz the install tarball
#   netwatch-VERSION.tar.gz          the source, from git
#   SHA256SUMS                       the checksums of the four above
set -euo pipefail
cd "$(dirname "$0")/.."
if [[ -n "$(git status --porcelain)" ]]; then
  echo "dist: the tree has changes; commit them first" >&2
  git status --short >&2
  exit 1
fi
VERSION="$(tr -d '[:space:]' < VERSION)"
rm -rf ./dist
mkdir -p ./dist
VERSION="$VERSION" ./scripts/package-deb.sh
cp bin/netwatch "dist/netwatch_linux_amd64"
git archive --format=tar.gz --prefix="netwatch-$VERSION/" -o "dist/netwatch-$VERSION.tar.gz" HEAD
(
  cd dist
  sha256sum netwatch_linux_amd64 "netwatch_${VERSION}_amd64.deb" \
    "netwatch-$VERSION-linux-amd64.tgz" "netwatch-$VERSION.tar.gz" > SHA256SUMS
)
ls -l dist
cat dist/SHA256SUMS
