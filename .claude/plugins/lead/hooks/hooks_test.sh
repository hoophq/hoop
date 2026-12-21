#!/usr/bin/env bash
# Tests for the lead hook. Run: bash hooks/hooks_test.sh
set -u
dir="$(cd "$(dirname "$0")" && pwd)"
root="$dir/.."
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
fail=0

check() {
  if [[ $2 == "$3" ]]; then echo "ok   $1"; else echo "FAIL $1: got '$2', want '$3'"; fail=1; fi
}
contains() {
  if [[ $2 == *"$3"* ]]; then echo "ok   $1"; else echo "FAIL $1: '$3' not in '$2'"; fail=1; fi
}
event() { printf '{"tool_name":"Edit","tool_input":{"file_path":"%s"}}' "$1"; }
gate() { event "$1" | bash "$dir/gate.sh" 2>&1; }

err=$(gate "$tmp/notes.md"); check "other file: exit 0" "$?" "0"
check "other file: silent" "$err" ""
err=$(printf 'not json' | bash "$dir/gate.sh" 2>&1); check "bad stdin: exit 0" "$?" "0"

# --- a spec ---
mkdir -p "$tmp/f"
cp "$root/templates/spec.md" "$tmp/f/spec.md"
err=$(gate "$tmp/f/spec.md"); check "open template: exit 0" "$?" "0"

sed -i.bak 's/^\*\*Status\*\*: open$/**Status**: decided/' "$tmp/f/spec.md"
err=$(gate "$tmp/f/spec.md"); check "template marked decided: exit 2" "$?" "2"
contains "template marked decided: no decision line" "$err" "E-DECIDED"
contains "template marked decided: template text" "$err" "E-PLACEHOLDER"

cp "$root/templates/spec.md" "$tmp/f/spec.md"
sed -i.bak 's/absent> | E1 |/absent> | E9 |/' "$tmp/f/spec.md"
err=$(gate "$tmp/f/spec.md"); check "open spec, unknown evidence: exit 2" "$?" "2"
contains "open spec, unknown evidence: names it" "$err" "E9 is not in the Evidence table"

# --- a page ---
cp "$root/templates/spec.md" "$tmp/f/spec.md"
cp "$root/templates/page.md" "$tmp/f/page.md"
err=$(gate "$tmp/f/page.md"); check "template page: exit 2" "$?" "2"
contains "template page: no stamp" "$err" "P-STAMP"

stamp=$(python3 "$root/scripts/check_page.py" --stamp "$tmp/f/spec.md")
printf '%s\n%s\n# Feature\n\n**Not decided**: one thing is still not known\n' '<!-- lead:page -->' "$stamp" > "$tmp/f/page.md"
err=$(gate "$tmp/f/page.md"); check "stamped page of an open spec: exit 0" "$?" "0"

echo "" >> "$tmp/f/spec.md"
err=$(gate "$tmp/f/page.md"); check "page after the spec changed: exit 2" "$?" "2"
contains "page after the spec changed: stale" "$err" "P-STALE"

mkdir -p "$tmp/alone"
cp "$tmp/f/page.md" "$tmp/alone/page.md"
err=$(gate "$tmp/alone/page.md"); check "page with no spec: exit 2" "$?" "2"
contains "page with no spec: says why" "$err" "no spec.md next to"

exit $fail
