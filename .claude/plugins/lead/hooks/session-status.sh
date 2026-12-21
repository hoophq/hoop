#!/usr/bin/env bash
# SessionStart hook: one line for each open project dossier, so a new session knows where each
# project stands. Prints nothing when there is no dossier.
home="${LEAD_HOME:-$HOME/lead}"
[ -d "$home" ] || exit 0
out=""
count=0
for f in "$home"/*/STATE.md; do
  [ -f "$f" ] || continue
  line=$(awk '
    function field(label) { sub("^- \\*\\*" label "\\*\\*:[ \t]*", ""); return $0 }
    /^# / && name == "" { name = substr($0, 3) }
    /^- \*\*Phase\*\*:/ { phase = field("Phase") }
    /^- \*\*Next step\*\*:/ { step = field("Next step") }
    /^- \*\*Waiting on\*\*:/ { waiting = field("Waiting on") }
    END {
      if (name == "" || phase == "closed") exit
      line = sprintf("- %s [%s] next: %s", name, (phase == "" ? "no phase" : phase), (step == "" ? "not set" : step))
      if (waiting != "" && waiting != "none") line = line " | waiting on: " waiting
      print substr(line, 1, 240)
    }' "$f")
  [ -n "$line" ] || continue
  out+="$line"$'\n'
  count=$((count + 1))
  [ "$count" -ge 12 ] && break
done
[ -n "$out" ] || exit 0
printf 'Open lead dossiers in %s. Each line is a note from STATE.md: check Linear and git before you trust it.\n%s' "$home" "$out"
