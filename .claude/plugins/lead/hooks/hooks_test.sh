#!/usr/bin/env bash
# Tests for the lead hooks. Run: bash hooks/hooks_test.sh
set -u
dir="$(cd "$(dirname "$0")" && pwd)"
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
fail=0

check() {
  if [[ $2 == "$3" ]]; then echo "ok   $1"; else echo "FAIL $1: got '$2', want '$3'"; fail=1; fi
}
contains() {
  if [[ $2 == *"$3"* ]]; then echo "ok   $1"; else echo "FAIL $1: '$3' not in '$2'"; fail=1; fi
}

# --- session-status.sh ---
out=$(LEAD_HOME="$tmp/none" bash "$dir/session-status.sh"); check "no home: no output" "$out" ""
mkdir -p "$tmp/lead/empty"
out=$(LEAD_HOME="$tmp/lead" bash "$dir/session-status.sh"); check "no dossier: no output" "$out" ""

mkdir -p "$tmp/lead/listener-health" "$tmp/lead/old-one" "$tmp/lead/bare"
cat > "$tmp/lead/listener-health/STATE.md" <<'EOF'
# Listener health

- **Linear**: P-ENG-1
- **Phase**: propose
- **Next step**: Send the spec page to the design lead
- **Waiting on**: Design lead - Q2 - since 2026-12-18
EOF
cat > "$tmp/lead/old-one/STATE.md" <<'EOF'
# Old one

- **Phase**: closed
- **Next step**: none
EOF
cat > "$tmp/lead/bare/STATE.md" <<'EOF'
# Bare

- **Phase**: discover
- **Waiting on**: none
EOF
out=$(LEAD_HOME="$tmp/lead" bash "$dir/session-status.sh")
contains "open dossier: listed" "$out" "- Listener health [propose] next: Send the spec page to the design lead | waiting on: Design lead - Q2 - since 2026-12-18"
contains "no next step: says so" "$out" "- Bare [discover] next: not set"
if [[ $out == *"Old one"* ]]; then echo "FAIL closed dossier: listed"; fail=1; else echo "ok   closed dossier: not listed"; fi
check "waiting none: not printed" "$(grep '^- Bare' <<<"$out")" "- Bare [discover] next: not set"

# --- spec-gate.sh ---
event() { printf '{"tool_name":"Edit","tool_input":{"file_path":"%s"}}' "$1"; }

err=$(event "$tmp/notes.md" | bash "$dir/spec-gate.sh" 2>&1); check "other file: exit 0" "$?" "0"
check "other file: silent" "$err" ""

mkdir -p "$tmp/p"
cp "$dir/../templates/spec.md" "$tmp/p/spec.md"
err=$(event "$tmp/p/spec.md" | bash "$dir/spec-gate.sh" 2>&1); check "draft template: exit 0" "$?" "0"

sed -i.bak 's/^\*\*Status\*\*: draft$/**Status**: ready/' "$tmp/p/spec.md"
err=$(event "$tmp/p/spec.md" | bash "$dir/spec-gate.sh" 2>&1); check "ready template: exit 2" "$?" "2"
contains "ready template: names the problem" "$err" "E-PLACEHOLDER"

cp "$dir/../templates/spec.md" "$tmp/p/spec.md"
printf '\n**Approved**: 2026-12-20 - Someone: "looks fine"\n' > "$tmp/p/extra"
awk -v extra="$(cat "$tmp/p/extra")" '{ print } /^\*\*Status\*\*: draft$/ { print extra }' \
  "$dir/../templates/spec.md" > "$tmp/p/spec.md"
err=$(event "$tmp/p/spec.md" | bash "$dir/spec-gate.sh" 2>&1); check "approval on a draft: exit 2" "$?" "2"
contains "approval on a draft: says why" "$err" "E-APPROVED"

err=$(printf 'not json' | bash "$dir/spec-gate.sh" 2>&1); check "bad stdin: exit 0" "$?" "0"

exit $fail
