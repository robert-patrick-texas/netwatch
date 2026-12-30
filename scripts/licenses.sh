#!/usr/bin/env bash
# Print the license of netwatch and those of all that is inside its executable: Go's
# own library, and each module that the program uses. The list is the one of the
# release build, on every computer.
set -euo pipefail
cd "$(dirname "$0")/.."
export GOOS=linux GOARCH=amd64 CGO_ENABLED=0 LC_ALL=C

# texts NAME DIR... prints the license files in the directories.
texts() {
  local name=$1 f; shift
  while read -r f; do
    printf '\n%s\n%s: %s\n%s\n\n' "$(printf '=%.0s' {1..80})" "$name" "$(basename "$f")" "$(printf '=%.0s' {1..80})"
    cat "$f"
  done < <(find "$@" -maxdepth 1 -type f \( -iname '*licen[sc]e*' -o -iname '*copying*' -o -iname 'notice*' -o -iname 'patents*' \) ! -name '*.go' | sort -u)
}

echo "netwatch has the license below. After it come the licenses of what is inside its executable."
texts netwatch .
texts "Go" "$(go env GOROOT)"
packages="$(go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}} {{$.Dir}}{{end}}{{end}}' ./cmd/netwatch)"
for module in $(cut -d' ' -f1 <<<"$packages" | sort -u); do
  mapfile -t dirs < <(awk -v m="$module" '$1 == m { print $2; print $3 }' <<<"$packages" | sort -u)
  found="$(texts "$module" "${dirs[@]}")"
  [[ -n "$found" ]] || { echo "licenses: no license file in $module" >&2; exit 1; }
  printf '%s\n' "$found"
done
