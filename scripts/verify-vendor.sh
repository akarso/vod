#!/usr/bin/env bash
# Verifies vendored JS files against the SHA256 table in VENDOR.md.
# Usage: verify-vendor.sh [dir]   (default: web/vendor)
set -u
dir=${1:-"$(cd "$(dirname "$0")/.." && pwd)/web/vendor"}
manifest="$dir/VENDOR.md"
[ -f "$manifest" ] || { echo "missing $manifest"; exit 1; }
rc=0
declare -A listed

# Table rows: | file | version | source | sha256 |
while IFS='|' read -r _ file _ _ sha _; do
  file=$(echo "$file" | xargs); sha=$(echo "$sha" | xargs)
  case "$file" in ""|plik|---*) continue;; esac
  listed["$file"]=1
  if [ ! -f "$dir/$file" ]; then echo "MISSING: $file listed in VENDOR.md but not found"; rc=1; continue; fi
  actual=$(sha256sum "$dir/$file" | cut -d' ' -f1)
  if [ "$actual" != "$sha" ]; then echo "MISMATCH: $file (expected $sha, got $actual)"; rc=1; fi
done < "$manifest"

for f in "$dir"/*; do
  name=$(basename "$f")
  case "$name" in VENDOR.md|embed.go) continue;; esac
  if [ -z "${listed[$name]:-}" ]; then echo "UNLISTED: $name has no entry in VENDOR.md"; rc=1; fi
done
exit $rc
