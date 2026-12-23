#!/usr/bin/env bash
# Fixture tests for `cargo-libhoop check-lock` and `lock`. No cargo, no
# credentials: `lock` runs against a fake cargo.
#
# Usage: agentrs/cargo-libhoop_test.sh

set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

passed=0 failed=0
# report <name> <ok: 0 or 1> <details>
report() {
  if [ "$2" = 1 ]; then
    echo "ok: $1"
    passed=$((passed + 1))
  else
    echo "FAIL: $1"
    echo "$3" | sed 's/^/  /'
    failed=$((failed + 1))
  fi
}

# matches <exit> <want exit> <output> <want output, or "">
matches() {
  [ "$1" = "$2" ] && { [ -z "$4" ] || grep -qF -- "$4" <<<"$3"; }
}

# case_dir <Cargo.lock> <Cargo.libhoop.lock, or "-" for none>: prints a new
# agentrs-like directory holding the script and the locks.
case_dir() {
  local dir
  dir=$(mktemp -d "$WORK/case.XXXX")
  cp "$HERE/cargo-libhoop" "$dir/"
  cp "$1" "$dir/Cargo.lock"
  [ "$2" = - ] || cp "$2" "$dir/Cargo.libhoop.lock"
  echo "$dir"
}

# run <name> <want exit> <want output, or ""> <Cargo.lock> <Cargo.libhoop.lock, or "-">
run() {
  local dir out code=0 ok=0
  dir=$(case_dir "$4" "$5")
  out=$("$dir/cargo-libhoop" check-lock 2>&1) || code=$?
  matches "$code" "$2" "$out" "$3" && ok=1
  report "$1" "$ok" "exit $code, want $2"$'\n'"$out"
}

# run_lock <name> <want exit> <want output, or ""> <Cargo.lock> <Cargo.libhoop.lock> <lock cargo resolves>
# On success Cargo.libhoop.lock must hold the resolved lock; on failure it
# must be unchanged. Cargo.lock must be restored either way.
run_lock() {
  local dir out code=0 ok=0 want_libhoop
  dir=$(case_dir "$4" "$5")
  mkdir "$dir/bin"
  printf '#!/bin/sh\ncp "%s" Cargo.lock\n' "$6" >"$dir/bin/cargo"
  chmod +x "$dir/bin/cargo"
  out=$(PATH="$dir/bin:$PATH" "$dir/cargo-libhoop" lock 2>&1) || code=$?
  if [ "$code" = 0 ]; then want_libhoop=$6; else want_libhoop=$5; fi
  matches "$code" "$2" "$out" "$3" &&
    cmp -s "$dir/Cargo.libhoop.lock" "$want_libhoop" &&
    cmp -s "$dir/Cargo.lock" "$4" && ok=1
  report "$1" "$ok" "exit $code, want $2; or wrong lock contents"$'\n'"$out"
}

run "committed locks agree" 0 "" "$HERE/Cargo.lock" "$HERE/Cargo.libhoop.lock"

# Cargo.lock moves a package the libhoop lock still pins at the old version,
# as a dependency bump to Cargo.lock alone does.
sed '/^name = "bytes"$/{n;s/^version = .*/version = "999.0.0"/;}' "$HERE/Cargo.lock" >"$WORK/bumped.lock"
run "stub lock bump not in the libhoop lock" 1 '"bytes" "999.0.0"' \
  "$WORK/bumped.lock" "$HERE/Cargo.libhoop.lock"

run "no libhoop lock" 1 "Cargo.libhoop.lock is missing" "$HERE/Cargo.lock" -

# A LIBHOOP_RDP_GUARD_REV bump without `lock`: the libhoop lock still holds
# the old guard commit.
rev=$(sed -n 's/^LIBHOOP_RDP_GUARD_REV=//p' "$HERE/cargo-libhoop")
other=0000000000000000000000000000000000000000
sed "s/$rev/$other/g" "$HERE/Cargo.libhoop.lock" >"$WORK/other-rev.lock"
run "libhoop lock pins another guard commit" 1 "does not lock hoop-rdp-guard at LIBHOOP_RDP_GUARD_REV" \
  "$HERE/Cargo.lock" "$WORK/other-rev.lock"

run_lock "lock writes a valid resolved lock" 0 "" \
  "$HERE/Cargo.lock" "$WORK/other-rev.lock" "$HERE/Cargo.libhoop.lock"
run_lock "lock keeps the old lock when the resolved one pins another commit" 1 \
  "the resolved lock does not lock hoop-rdp-guard" \
  "$HERE/Cargo.lock" "$HERE/Cargo.libhoop.lock" "$WORK/other-rev.lock"
run_lock "lock keeps the old lock when the resolved one drops a package" 1 \
  '"bytes" "999.0.0"' \
  "$WORK/bumped.lock" "$HERE/Cargo.libhoop.lock" "$HERE/Cargo.libhoop.lock"

echo "$passed passed, $failed failed"
[ "$failed" = 0 ]
