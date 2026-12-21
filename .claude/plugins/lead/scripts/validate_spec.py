#!/usr/bin/env python3
"""Gate for a lead spec.md: the one document every decision of a feature stands on.

  validate_spec.py <spec.md>          check the spec against its own Status; exit 1 lists what to change
  validate_spec.py --next <spec.md>   what stands between the spec and its next Status, and the open gaps
  validate_spec.py --hook             PostToolUse hook: the hook JSON comes on stdin; exit 2 sends the
                                      errors to Claude

Status: open (gaps remain), decided (evidence holds the decision), ready (the build can start).
"""
import json
import os
import re
import sys

MARKER = "<!-- lead:spec -->"
LEVELS = ["open", "decided", "ready"]
SECTIONS = [
    "Problem", "Market", "Our product", "Proposals", "Decision",
    "Requirements", "Constraints", "Deliveries", "Open", "Evidence",
]
BUILD_SECTIONS = ("Requirements", "Constraints", "Deliveries")
DIMENSIONS = [
    "Sidecar or gateway", "Old sidecars", "Old agents", "Deploy window", "Feature flag",
    "Migration", "Env var", "API", "Analytics event", "License", "Roles", "Journeys", "ADR", "Docs",
]
PRODUCT_ROWS = ["Have", "Missing", "Allows", "Prevents"]
PROPOSAL_FIELDS = ["What", "Differs in", "Prototype", "Cost"]
KINDS = {"source", "code", "capture", "measure", "words"}
BLOCKS = {"decision", "build", "nothing"}

REQ_ID_RE = re.compile(r"[A-Z][A-Z0-9]{1,7}-\d{2,}")
ITEM_RE = re.compile(r"^\s*(?:[-*]|\d+\.)\s+(.*)$")
REQ_HEAD_RE = re.compile(r"^\*\*(" + REQ_ID_RE.pattern + r")\*\*\s+(.*)$")
DECIDED_RE = re.compile(r'^\*\*Decided\*\*:\s*(\d{4}-\d{2}-\d{2})\s+-\s+([^:"]{2,}):\s*"([^"]{2,})"\s*$')
DATE_RE = re.compile(r"\d{4}-\d{2}-\d{2}")
QUOTE_RE = re.compile(r'"[^"]{2,}"')
PLACEHOLDER_RE = re.compile(r"<(?!!--)[A-Za-z][^<>\n]*>")
EVIDENCE_RE = re.compile(r"\bE\d+\b")
FILE_RE = re.compile(r"\bevidence/[\w./-]*\w")
VAGUE = [
    "quickly", "fast", "slow", "gracefully", "properly", "correctly", "appropriately",
    "user-friendly", "intuitive", "easy", "simple", "seamless", "seamlessly", "robust",
    "efficient", "efficiently", "reasonable", "as needed", "if possible", "and/or", "etc",
]
VAGUE_RE = re.compile(r"(?<![\w-])(" + "|".join(re.escape(w) for w in VAGUE) + r")(?![\w-])", re.I)


def split_sections(text):
    """Return (preamble, {heading: body}) for the `## ` headings."""
    pre, sections, current = [], {}, None
    for line in text.splitlines():
        m = re.match(r"^##\s+(.+?)\s*$", line)
        if m:
            current = m.group(1)
            sections[current] = []
        elif current is None:
            pre.append(line)
        else:
            sections[current].append(line)
    return "\n".join(pre), {k: "\n".join(v) for k, v in sections.items()}


def table_rows(body):
    """Data rows of the markdown table in body, as lists of cells."""
    rows = []
    for line in body.splitlines():
        line = line.strip()
        if not line.startswith("|"):
            continue
        cells = [c.strip() for c in line.strip("|").split("|")]
        if any(cells) and all(re.fullmatch(r":?-{3,}:?", c) for c in cells if c):
            continue
        rows.append(cells)
    return rows[1:] if rows else []


def cell(row, i):
    return row[i] if len(row) > i else ""


def items(body):
    return [m.group(1).strip() for m in (ITEM_RE.match(l) for l in body.splitlines()) if m]


def blank(text):
    """True when a cell or a field is empty or still holds template text."""
    return not text.strip() or bool(PLACEHOLDER_RE.search(text))


def tail(text):
    """The part of a list item after its last ' - ': where it cites its evidence."""
    return text.rsplit(" - ", 1)[1] if " - " in text else ""


def requirements(body):
    """Return [(id or None, text, raw)] for each list item of the Requirements section."""
    out = []
    for item in items(body):
        h = REQ_HEAD_RE.match(item)
        out.append((h.group(1), h.group(2).strip(), item) if h else (None, item, item))
    return out


def ears_error(text):
    """Return what is wrong with the EARS shape of a requirement text, or None."""
    if "SHALL" not in text:
        return 'no SHALL. Write the response as "THE <system> SHALL <response>".'
    if len(re.findall(r"\bSHALL\b", text)) > 1:
        return "two SHALL in one requirement. Give each behaviour its own ID."
    first = text.split(None, 1)[0].upper().rstrip(",")
    if first == "IF":
        if not re.search(r"\bTHEN\b", text):
            return "IF without THEN. Write: IF <unwanted condition> THEN THE <system> SHALL <response>."
    elif first not in ("WHEN", "WHILE", "WHERE", "THE"):
        return "no EARS pattern. Start with WHEN, WHILE, WHERE, IF ... THEN, or THE <system> SHALL."
    return None


def parse(text):
    """Read a spec into a dict. It never fails: what is missing stays empty."""
    pre, sec = split_sections(text)
    m = re.search(r"^\*\*Status\*\*:\s*(\S+)\s*$", pre, re.M)
    spec = {
        "pre": pre, "sec": sec,
        "status": m.group(1).lower() if m else None,
        "decided": [l.strip() for l in pre.splitlines() if l.strip().startswith("**Decided**")],
        "evidence": {}, "proposals": {}, "gaps": [], "deliveries": [], "dups": [],
    }

    def note_dup(key, seen):
        if key in seen:
            spec["dups"].append(key)

    for row in table_rows(sec.get("Evidence", "")):
        if re.fullmatch(r"E\d+", cell(row, 0)):
            note_dup(row[0], spec["evidence"])
            spec["evidence"][row[0]] = {"shows": cell(row, 1), "kind": cell(row, 2).lower(), "where": cell(row, 3)}

    current = None
    for line in sec.get("Proposals", "").splitlines():
        h = re.match(r"^###\s+(P\d+)\s*:\s*(.*)$", line)
        f = re.match(r"^\s*[-*]\s+\*\*(.+?)\*\*\s*:\s*(.*)$", line)
        if h:
            note_dup(h.group(1), spec["proposals"])
            current = spec["proposals"].setdefault(h.group(1), {"name": h.group(2).strip(), "fields": {}})
        elif f and current is not None:
            current["fields"][f.group(1).strip().lower()] = f.group(2).strip()

    decision = sec.get("Decision", "")
    m = re.search(r"^\*\*Chosen\*\*:\s*(P\d+)\b", decision, re.M)
    spec["chosen"] = m.group(1) if m else None
    spec["arguments"], spec["rejected"] = [], {}
    for item in items(decision):
        a = re.match(r"^(A\d+)\s+(.*)$", item)
        r = re.match(r"^(P\d+)\s*:\s*(.*)$", item)
        if a:
            note_dup(a.group(1), [x[0] for x in spec["arguments"]])
            spec["arguments"].append((a.group(1), a.group(2)))
        elif r:
            spec["rejected"][r.group(1)] = r.group(2).strip()

    spec["requirements"] = requirements(sec.get("Requirements", ""))
    seen = []
    for rid, _, _ in spec["requirements"]:
        if rid:
            note_dup(rid, seen)
            seen.append(rid)

    for row in table_rows(sec.get("Deliveries", "")):
        if re.fullmatch(r"D\d+", cell(row, 0)):
            note_dup(row[0], [d["id"] for d in spec["deliveries"]])
            spec["deliveries"].append({"id": row[0], "name": cell(row, 1), "reqs": cell(row, 2), "flag": cell(row, 3)})

    for row in table_rows(sec.get("Open", "")):
        if re.fullmatch(r"G\d+", cell(row, 0)):
            note_dup(row[0], [g["id"] for g in spec["gaps"]])
            spec["gaps"].append({"id": row[0], "gap": cell(row, 1), "by": cell(row, 2),
                                 "blocks": cell(row, 3).lower(), "status": cell(row, 4)})
    return spec


def open_gaps(spec, blocking):
    return [g for g in spec["gaps"] if g["status"].lower().startswith("open") and g["blocks"] in blocking]


def check(text, base_dir=None, level=None):
    """Return the problems of a spec at a level: 0 open, 1 decided, 2 ready. Default: its own Status."""
    errors = []
    spec = parse(text)
    sec = spec["sec"]
    known = set(spec["evidence"])

    if spec["status"] not in LEVELS:
        errors.append("E-STATUS no `**Status**: open | decided | ready` line under the title.")
    claimed = LEVELS.index(spec["status"]) if spec["status"] in LEVELS else 0
    if level is None:
        level = claimed

    def cites(where, text_with_ids, need=False):
        """Check the evidence IDs a cell or a tail names. need: at least one is required."""
        ids = EVIDENCE_RE.findall(text_with_ids)
        for i in ids:
            if i not in known:
                errors.append(f"E-REF {where}: {i} is not in the Evidence table.")
        if need and not ids:
            errors.append(f"E-NOEVIDENCE {where}: no evidence. Name the evidence ID that shows it.")

    # Level 0: the document holds together, whatever its Status.
    for name in SECTIONS:
        if name not in sec:
            errors.append(f"E-SECTION missing section `## {name}`.")
    for key in spec["dups"]:
        errors.append(f"E-DUP {key} is used twice. An ID is permanent and names one thing.")

    for line in spec["decided"]:
        if not DECIDED_RE.match(line):
            errors.append('E-DECIDED malformed line. Write: **Decided**: YYYY-MM-DD - <name>: "<their words>".')
    if spec["decided"] and claimed == 0:
        errors.append("E-DECIDED a decision line on a spec whose Status is open. Set Status to decided, then pass the gate.")
    if level >= 1 and not spec["decided"]:
        errors.append("E-DECIDED no `**Decided**` line. The decision is the person's: write it only with the words they said.")

    for eid, e in spec["evidence"].items():
        if blank(e["kind"]) and blank(e["where"]):
            continue
        if e["kind"] not in KINDS:
            errors.append(f"E-EVIDENCE {eid}: Kind must be one of {', '.join(sorted(KINDS))}.")
        if blank(e["shows"]) or blank(e["where"]):
            errors.append(f"E-EVIDENCE {eid}: say what it shows and where it is.")
        if e["kind"] == "words" and not (QUOTE_RE.search(e["where"]) and DATE_RE.search(e["where"])):
            errors.append(f'E-EVIDENCE {eid}: a person\'s words need the quote, the name and the date: "words" - name, YYYY-MM-DD.')
        if e["kind"] == "source" and not DATE_RE.search(e["where"]):
            errors.append(f"E-EVIDENCE {eid}: a source needs the date it was read (YYYY-MM-DD). Docs change.")
        if base_dir:
            for path in FILE_RE.findall(e["where"]):
                if not os.path.exists(os.path.join(base_dir, path)):
                    errors.append(f"E-EVIDENCE {eid}: {path} does not exist next to the spec.")

    for row in table_rows(sec.get("Market", "")):
        cites(f"Market `{cell(row, 0)[:30]}`", cell(row, 3))
    for row in table_rows(sec.get("Our product", "")):
        cites(f"Our product `{cell(row, 0)}`", cell(row, 2))
    for pid, p in spec["proposals"].items():
        cites(f"{pid} Prototype", p["fields"].get("prototype", ""))
    for aid, body in spec["arguments"]:
        cites(aid, tail(body))
    for g in spec["gaps"]:
        if blank(g["blocks"]):
            continue
        if g["blocks"] not in BLOCKS:
            errors.append(f"E-GAP {g['id']}: Blocks must be decision, build or nothing.")
        status = g["status"].lower()
        if status.startswith("closed"):
            cites(f"{g['id']} closed", g["status"], need=True)
        elif not status.startswith("open"):
            errors.append(f"E-GAP {g['id']}: Status must be `open` or `closed - <evidence ID>`.")

    if level < 1:
        return errors

    # Level 1: evidence holds the decision.
    def placeholders(names, pre=False):
        text_parts = ([spec["pre"]] if pre else []) + [sec.get(n, "") for n in names]
        found = PLACEHOLDER_RE.findall("\n".join(text_parts))
        for p in found[:6]:
            errors.append(f"E-PLACEHOLDER template text left: {p[:60]}")
        if len(found) > 6:
            errors.append(f"E-PLACEHOLDER and {len(found) - 6} more.")

    placeholders([n for n in SECTIONS if n not in BUILD_SECTIONS], pre=True)

    m = re.search(r"^\*\*Number\*\*:\s*(.*)$", sec.get("Problem", ""), re.M)
    if not m or not re.search(r"\d", m.group(1)):
        errors.append("E-NUMBER `## Problem` has no `**Number**:` line with a number. State what is counted, the target and where it is read.")

    market_rows = table_rows(sec.get("Market", ""))
    market_text = [l.strip() for l in sec.get("Market", "").splitlines() if l.strip() and not l.strip().startswith("|")]
    if not market_text:
        errors.append("E-MARKET no line that says if the feature exists in the market.")
    if not market_rows:
        if not (market_text and re.match(r"^None found\b", market_text[-1]) and EVIDENCE_RE.search(market_text[-1])):
            errors.append("E-MARKET no row. Name who does it and how, or write `None found - <where you searched> - <evidence ID>`.")
    for row in market_rows:
        cites(f"Market `{cell(row, 0)[:30]}`", cell(row, 3), need=True)
        if blank(cell(row, 1)):
            errors.append(f"E-MARKET `{cell(row, 0)[:30]}`: say how they do it. The mechanism, not the marketing.")

    product = {cell(r, 0).lower(): r for r in table_rows(sec.get("Our product", ""))}
    for name in PRODUCT_ROWS:
        row = product.get(name.lower())
        if row is None or blank(cell(row, 1)):
            errors.append(f"E-PRODUCT `{name}` is empty. Write `nothing` when there is nothing.")
        elif name in ("Have", "Missing") and not EVIDENCE_RE.search(cell(row, 2)) \
                and not re.match(r"^nothing\b", cell(row, 1), re.I):
            errors.append(f"E-PRODUCT `{name}` cites no evidence. Point at the code that shows it.")

    if len(spec["proposals"]) < 2:
        errors.append("E-PROPOSALS fewer than two proposals. A decision needs something to choose between.")
    for pid, p in spec["proposals"].items():
        for field in PROPOSAL_FIELDS:
            if blank(p["fields"].get(field.lower(), "")):
                errors.append(f"E-PROPOSALS {pid}: `{field}` is empty.")
        proto = p["fields"].get("prototype", "")
        if not blank(proto) and not EVIDENCE_RE.search(proto) and not re.match(r"^not built\s+-\s+\S", proto, re.I):
            errors.append(f"E-PROPOSALS {pid}: Prototype is an evidence ID, or `not built - <reason>`.")

    if spec["chosen"] is None:
        errors.append("E-DECISION no `**Chosen**: P<n>` line.")
    elif spec["chosen"] not in spec["proposals"]:
        errors.append(f"E-DECISION {spec['chosen']} is not a proposal of this spec.")
    if not spec["arguments"]:
        errors.append("E-DECISION no argument. Write `- A1 <argument> - <evidence IDs>`.")
    for aid, body in spec["arguments"]:
        if not EVIDENCE_RE.search(tail(body)):
            errors.append(f"E-DECISION {aid} cites no evidence. An argument with no evidence is an opinion.")
    for pid in spec["proposals"]:
        if pid != spec["chosen"] and blank(spec["rejected"].get(pid, "")):
            errors.append(f"E-DECISION {pid} is neither chosen nor rejected. Say why not, under `**Rejected**:`.")

    for g in open_gaps(spec, {"decision"}):
        errors.append(f"E-OPEN {g['id']} blocks the decision and is open: {g['gap'][:70]}")

    if level < 2:
        return errors

    # Level 2: the build can start.
    placeholders(BUILD_SECTIONS)

    ids = [rid for rid, _, _ in spec["requirements"] if rid]
    if not spec["requirements"]:
        errors.append("E-REQ `## Requirements` has no requirement.")
    for rid, body, raw in spec["requirements"]:
        if rid is None:
            errors.append(f"E-REQ requirement without an ID: `{raw[:60]}`. Start it with **ABC-01**.")
            continue
        problem = ears_error(body)
        if problem:
            errors.append(f"E-REQ {rid}: {problem}")
        if re.search(r"\bshould\b", body, re.I):
            errors.append(f"E-REQ {rid}: `should`. A requirement uses SHALL.")
        for word in sorted({w.lower() for w in VAGUE_RE.findall(body)}):
            errors.append(f"E-REQ {rid}: `{word}`. Give a value a test can assert.")

    rows = {cell(r, 0).lower(): r for r in table_rows(sec.get("Constraints", ""))}
    for dim in DIMENSIONS:
        row = rows.get(dim.lower())
        answer = cell(row, 1) if row else ""
        if not answer:
            errors.append(f"E-CONSTRAINT `{dim}` has no answer. Answer it, or write `n/a - <reason>`.")
        elif re.match(r"^n/?a\b", answer, re.I) and not re.match(r"^n/?a\s+-\s+\S", answer, re.I):
            errors.append(f"E-CONSTRAINT `{dim}`: n/a needs its reason: `n/a - <reason>`.")
        for i in REQ_ID_RE.findall(cell(row, 2) if row else ""):
            if i not in ids:
                errors.append(f"E-CONSTRAINT `{dim}`: {i} is not a requirement of this spec.")

    if not spec["deliveries"]:
        errors.append("E-DELIVERY `## Deliveries` has no row. Cut the work into small deliveries, the thinnest complete flow first.")
    covered = {}
    for d in spec["deliveries"]:
        named = REQ_ID_RE.findall(d["reqs"])
        if not named:
            errors.append(f"E-DELIVERY {d['id']} closes no requirement.")
        if blank(d["flag"]):
            errors.append(f"E-DELIVERY {d['id']}: name its feature flag, or write `none`.")
        for i in named:
            if i not in ids:
                errors.append(f"E-DELIVERY {d['id']}: {i} is not a requirement of this spec.")
            covered.setdefault(i, []).append(d["id"])
    for i in ids:
        if i not in covered:
            errors.append(f"E-DELIVERY {i} is in no delivery. Nobody will build it.")
        elif len(covered[i]) > 1:
            errors.append(f"E-DELIVERY {i} is in {', '.join(covered[i])}. A requirement is closed by one delivery.")

    for g in open_gaps(spec, {"decision", "build"}):
        errors.append(f"E-OPEN {g['id']} blocks the build and is open: {g['gap'][:70]}")
    return errors


def report_next(text, base_dir):
    spec = parse(text)
    claimed = LEVELS.index(spec["status"]) if spec["status"] in LEVELS else 0
    out = [f"Status: {LEVELS[claimed]}"]
    now = check(text, base_dir)
    if now:
        out.append("Broken now:")
        out += [f"  {e}" for e in now]
    if claimed < 2:
        ahead = [e for e in check(text, base_dir, claimed + 1) if e not in now]
        out.append(f"To reach {LEVELS[claimed + 1]}:" if ahead else f"Nothing stands before {LEVELS[claimed + 1]}.")
        out += [f"  {e}" for e in ahead]
    gaps = [g for g in spec["gaps"] if g["status"].lower().startswith("open")]
    if gaps:
        out.append("Open gaps:")
        order = {"decision": 0, "build": 1}
        for g in sorted(gaps, key=lambda g: order.get(g["blocks"], 2)):
            out.append(f"  {g['id']} [blocks {g['blocks'] or '?'}] {g['gap']} -> {g['by']}")
    return "\n".join(out)


def read_hook_path(suffix, marker):
    """Return (path, text) when the hook event names one of our files, else (None, None)."""
    try:
        event = json.load(sys.stdin)
    except ValueError:
        return None, None
    path = (event.get("tool_input") or {}).get("file_path") or ""
    if not path.replace("\\", "/").endswith("/" + suffix):
        return None, None
    try:
        with open(path, encoding="utf-8") as f:
            text = f.read()
    except OSError:
        return None, None
    if marker not in "\n".join(text.splitlines()[:5]):
        return None, None
    return path, text


def main(argv):
    if len(argv) == 2 and argv[1] == "--hook":
        path, text = read_hook_path("spec.md", MARKER)
        if path is None:
            return 0
        errors = check(text, os.path.dirname(path))
        if not errors:
            return 0
        print(f"lead spec gate: {path} does not hold. Fix each line, then save again.", file=sys.stderr)
        for e in errors:
            print(f"  {e}", file=sys.stderr)
        return 2
    if len(argv) == 3 and argv[1] == "--next":
        with open(argv[2], encoding="utf-8") as f:
            print(report_next(f.read(), os.path.dirname(os.path.abspath(argv[2]))))
        return 0
    if len(argv) != 2 or argv[1].startswith("-"):
        print(__doc__, file=sys.stderr)
        return 64
    with open(argv[1], encoding="utf-8") as f:
        errors = check(f.read(), os.path.dirname(os.path.abspath(argv[1])))
    for e in errors:
        print(f"{argv[1]}: {e}")
    if errors:
        print(f"{len(errors)} problem(s).")
        return 1
    print(f"{argv[1]}: ok")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
