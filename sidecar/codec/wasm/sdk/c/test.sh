#!/usr/bin/env bash
# Compiles arena_test.c and json_test.c against hoop_codec.h with the
# native C compiler and runs them. The arena and hoop_json_string are plain
# C99 with nothing wasm in their logic, so the rules their callers rely on
# are proven without a wasm target; the wasm-only attributes on the import
# and export declarations are ignored by a native compiler with a warning.
# `make test-sidecar-plugins` runs this.
#
# Environment:
#   CC   the C compiler; default cc
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
CC="${CC:-cc}"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

for t in arena_test json_test; do
  "$CC" -std=c99 -O1 -Wall -Wextra -Wno-unknown-attributes -Wno-attributes -Wno-ignored-attributes \
    -I"$here" -o "$tmp/$t" "$here/$t.c"
  "$tmp/$t"
done
