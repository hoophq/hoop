#!/usr/bin/env bash
# PostToolUse hook (Edit|Write): a lead spec.md must hold at its own Status, and a lead page.md
# must match its spec. Exit 2 sends the errors to Claude.
input=$(cat)
case "$input" in
  *spec.md*|*page.md*) ;;
  *) exit 0 ;;
esac
if ! command -v python3 >/dev/null 2>&1; then
  echo "lead: python3 not found. The gate did not run on this edit." >&2
  exit 1
fi
root="$(cd "$(dirname "$0")/.." && pwd)"
printf '%s' "$input" | python3 "$root/scripts/validate_spec.py" --hook || exit $?
printf '%s' "$input" | python3 "$root/scripts/check_page.py" --hook
