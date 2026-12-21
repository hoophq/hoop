#!/usr/bin/env bash
# Fixture tests for `cargo-libhoop check-lock`. No cargo, no credentials.
#
# Usage: agentrs/cargo-libhoop_test.sh

set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

passed=0 failed=0
# run <name> <want exit> <want output, or ""> <Cargo.lock> <Cargo.libhoop.lock, or "-" for none>
run() {
  local name=$1 want=$2 grep_for=$3 dir out code
  dir=$(mktemp -d "$WORK/case.XXXX")
  cp "$HERE/cargo-libhoop" "$dir/"
  cp "$4" "$dir/Cargo.lock"
  [ "$5" = - ] || cp "$5" "$dir/Cargo.libhoop.lock"
  code=0
  out=$("$dir/cargo-libhoop" check-lock 2>&1) || code=$?
  if [ "$code" != "$want" ] || { [ -n "$grep_for" ] && ! grep -qF -- "$grep_for" <<<"$out"; }; then
    echo "FAIL: $name (exit $code, want $want)"
    echo "$out" | sed 's/^/  /'
    failed=$((failed + 1))
  else
    echo "ok: $name"
    passed=$((passed + 1))
  fi
}

run "committed locks agree" 0 "" "$HERE/Cargo.lock" "$HERE/Cargo.libhoop.lock"

# Cargo.lock moves a package the libhoop lock still pins at the old version,
# as a dependency bump to Cargo.lock alone does.
sed '/^name = "bytes"$/{n;s/^version = .*/version = "999.0.0"/;}' "$HERE/Cargo.lock" >"$WORK/bumped.lock"
run "stub lock bump not in the libhoop lock" 1 '"bytes" "999.0.0"' \
  "$WORK/bumped.lock" "$HERE/Cargo.libhoop.lock"

run "no libhoop lock" 1 "Cargo.libhoop.lock is missing" "$HERE/Cargo.lock" -

echo "$passed passed, $failed failed"
[ "$failed" = 0 ]
