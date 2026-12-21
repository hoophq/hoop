#!/usr/bin/env bash
# PostToolUse hook (Edit|Write): a lead spec marked ready or approved must pass the gate.
# Exit 2 sends the errors to Claude. A draft passes, unless it carries an approval.
input=$(cat)
case "$input" in
  *spec.md*) ;;
  *) exit 0 ;;
esac
if ! command -v python3 >/dev/null 2>&1; then
  echo "lead: python3 not found. The spec gate did not run on this edit." >&2
  exit 1
fi
root="$(cd "$(dirname "$0")/.." && pwd)"
printf '%s' "$input" | python3 "$root/scripts/validate_spec.py" --hook
