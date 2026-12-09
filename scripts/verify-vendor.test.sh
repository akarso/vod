#!/usr/bin/env bash
# Tests for verify-vendor.sh. Run: scripts/verify-vendor.test.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
script="$here/verify-vendor.sh"
fail=0
check() { # name expected_exit actual_exit
  if [ "$2" != "$3" ]; then echo "FAIL: $1 (want exit $2, got $3)"; fail=1; else echo "ok: $1"; fi
}

tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
cp "$here/../web/vendor/"* "$tmp/"

"$script" "$tmp" >/dev/null 2>&1; check "clean copy passes" 0 $?

echo "x" >> "$tmp/alpine.min.js"
out=$("$script" "$tmp" 2>&1); rc=$?
check "modified file fails" 1 $rc
case "$out" in *alpine.min.js*) echo "ok: error names file";; *) echo "FAIL: error does not name file"; fail=1;; esac

cp "$here/../web/vendor/alpine.min.js" "$tmp/alpine.min.js"
echo "// extra" > "$tmp/unlisted.js"
out=$("$script" "$tmp" 2>&1); rc=$?
check "file without entry fails" 1 $rc
case "$out" in *unlisted.js*) echo "ok: error names unlisted file";; *) echo "FAIL: unlisted not named"; fail=1;; esac

rm "$tmp/unlisted.js" "$tmp/alpine.min.js"
"$script" "$tmp" >/dev/null 2>&1; check "listed file missing fails" 1 $?

exit $fail
