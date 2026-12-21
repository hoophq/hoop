#!/usr/bin/env python3
"""Gate for a lead spec.md. Exit 0: the spec can go to a person. Exit 1: each line says what to change.

  validate_spec.py <spec.md>         full gate (a draft is checked as if it were ready)
  validate_spec.py --ids <spec.md>   print the requirement IDs, one per line
  validate_spec.py --hook            PostToolUse hook: the hook JSON comes on stdin; exit 2 sends
                                     the errors to Claude. A draft passes unless it carries an approval.

Status: draft (work in progress), ready (the gate passes; blocking questions may be open),
approved (no blocking question left, and one approval line for each approver).
"""
import json
import re
import sys

MARKER = "<!-- lead:spec -->"
SECTIONS = [
    "Problem", "Success metric", "Out of scope", "Must never", "External behavior",
    "Hoop constraints", "Requirements", "Open questions", "Answers", "Sources",
]
DIMENSIONS = [
    "Sidecar or gateway", "Old sidecars", "Old agents", "Deploy window", "Feature flag",
    "Migration", "Env var", "API", "Analytics event", "License", "Roles", "Journeys", "ADR", "Docs",
]
VERIFIED_BY = {"sandbox", "test", "production", "doc", "vendor support", "assumed"}
ID_RE = re.compile(r"[A-Z][A-Z0-9]{1,7}-\d{2,}")
REQ_RE = re.compile(r"^\s*(?:[-*]|\d+\.)\s+(.*)$")
REQ_HEAD_RE = re.compile(r"^\*\*(" + ID_RE.pattern + r")\*\*\s+(.*)$")
APPROVED_RE = re.compile(r'^\*\*Approved\*\*:\s*(\d{4}-\d{2}-\d{2})\s+-\s+([^:"]{2,}):\s*"([^"]{2,})"\s*$')
DATE_RE = re.compile(r"\d{4}-\d{2}-\d{2}")
QUOTE_RE = re.compile(r'"[^"]{2,}"')
PLACEHOLDER_RE = re.compile(r"<(?!!--)[A-Za-z][^<>\n]*>")
VAGUE = [
    "quickly", "fast", "slow", "gracefully", "properly", "correctly", "appropriately",
    "user-friendly", "intuitive", "easy", "simple", "seamless", "seamlessly", "robust",
    "efficient", "efficiently", "reasonable", "as needed", "if possible", "and/or", "etc",
]
VAGUE_RE = re.compile(r"(?<![\w-])(" + "|".join(re.escape(w) for w in VAGUE) + r")(?![\w-])", re.I)
ANSWER_TARGETS = ("out of scope", "hoop constraints", "must never", "decision")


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
    """Data rows of the first markdown table in body, as lists of cells."""
    rows = []
    for line in body.splitlines():
        line = line.strip()
        if not line.startswith("|"):
            continue
        cells = [c.strip() for c in line.strip("|").split("|")]
        if all(re.fullmatch(r":?-{3,}:?", c) for c in cells if c) and any(cells):
            continue
        rows.append(cells)
    return rows[1:] if rows else []


def is_none(body):
    """True when the section says there is nothing, with a reason: `None - <reason>`."""
    for line in body.splitlines():
        line = line.strip()
        if line:
            return bool(re.match(r"^None\b", line)), line
    return False, ""


def requirements(body):
    """Return [(id or None, text, raw)] for every list item in the Requirements section."""
    out = []
    for line in body.splitlines():
        m = REQ_RE.match(line)
        if not m:
            continue
        item = m.group(1).strip()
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


def check(text, strict=True):
    """Return the list of problems. strict=False is a draft seen by the hook: approval rules only."""
    errors = []
    pre, sec = split_sections(text)

    m = re.search(r"^\*\*Status\*\*:\s*(\S+)\s*$", pre, re.M)
    status = m.group(1).lower() if m else None
    if status not in ("draft", "ready", "approved"):
        errors.append("E-STATUS no `**Status**: draft | ready | approved` line under the title.")
        status = "draft"

    approvals = [l.strip() for l in pre.splitlines() if l.strip().startswith("**Approved**")]
    for line in approvals:
        if not APPROVED_RE.match(line):
            errors.append('E-APPROVED malformed approval. Write: **Approved**: YYYY-MM-DD - <name>: "<their words>".')
    if approvals and status != "approved":
        errors.append("E-APPROVED an approval line on a spec whose Status is not approved. Set Status, then pass the gate.")
    if status == "approved" and not approvals:
        errors.append("E-APPROVED Status is approved and no person's approval is written. Never write one nobody gave.")

    if not strict and status == "draft":
        return errors

    for name in SECTIONS:
        if name not in sec:
            errors.append(f"E-SECTION missing section `## {name}`.")

    for m in PLACEHOLDER_RE.finditer(text):
        errors.append(f"E-PLACEHOLDER template text left: {m.group(0)[:60]}")
        if sum(1 for e in errors if e.startswith("E-PLACEHOLDER")) >= 8:
            errors.append("E-PLACEHOLDER more template text follows; fill the template first.")
            break

    if "Success metric" in sec and not re.search(r"\d", sec["Success metric"]):
        errors.append("E-METRIC `## Success metric` has no number. State the number, its target and where it is read.")

    reqs = requirements(sec.get("Requirements", ""))
    ids = []
    if "Requirements" in sec and not reqs:
        errors.append("E-REQ-NONE `## Requirements` has no requirement.")
    for rid, body, raw in reqs:
        if rid is None:
            errors.append(f"E-REQ-ID requirement without an ID: `{raw[:60]}`. Start it with **ABC-01**.")
            continue
        if rid in ids:
            errors.append(f"E-REQ-DUP {rid} is used twice. An ID is permanent and names one behaviour.")
        ids.append(rid)
        problem = ears_error(body)
        if problem:
            errors.append(f"E-REQ-EARS {rid}: {problem}")
        if re.search(r"\bshould\b", body, re.I):
            errors.append(f"E-REQ-VAGUE {rid}: `should`. A requirement uses SHALL.")
        for word in sorted({w.lower() for w in VAGUE_RE.findall(body)}):
            errors.append(f"E-REQ-VAGUE {rid}: `{word}`. Give a value a test can assert.")
    known = set(ids)

    def unknown_ids(cell):
        return [i for i in ID_RE.findall(cell) if i not in known]

    if "Must never" in sec:
        none, first = is_none(sec["Must never"])
        rows = table_rows(sec["Must never"])
        if none:
            if not QUOTE_RE.search(first):
                errors.append('E-NEVER `None` needs the person\'s words: None - <name>: "<their words>".')
        elif not rows:
            errors.append("E-NEVER `## Must never` is empty. Ask what must never happen, or write None with the person's words.")
        for row in rows:
            cited = ID_RE.findall(row[2]) if len(row) > 2 else []
            label = row[0] if row and row[0] else "row"
            if not cited:
                errors.append(f"E-NEVER {label}: no requirement proves it. Name the ID whose test fails if it happens.")
            for i in unknown_ids(row[2] if len(row) > 2 else ""):
                errors.append(f"E-NEVER {label}: {i} is not a requirement of this spec.")

    if "External behavior" in sec:
        none, first = is_none(sec["External behavior"])
        rows = table_rows(sec["External behavior"])
        if none:
            if not re.match(r"^None\s+-\s+\S", first):
                errors.append("E-EXT `None` needs its reason: None - <why no third party is touched>.")
        elif not rows:
            errors.append("E-EXT `## External behavior` is empty. List each third-party behaviour relied on, or write None with the reason.")
        for row in rows:
            what = row[0][:50] if row else "row"
            how = row[1].lower() if len(row) > 1 else ""
            if how not in VERIFIED_BY:
                errors.append(f"E-EXT `{what}`: Verified by must be one of {', '.join(sorted(VERIFIED_BY))}.")
            elif how == "assumed":
                errors.append(f"E-EXT `{what}`: assumed. Verify it (sandbox, test, doc) or move it to Open questions with Blocks yes.")
            if len(row) < 3 or not row[2]:
                errors.append(f"E-EXT `{what}`: no evidence. Give the date and command, the link, or the quote.")

    if "Hoop constraints" in sec:
        rows = {r[0].lower(): r for r in table_rows(sec["Hoop constraints"]) if r and r[0]}
        for dim in DIMENSIONS:
            row = rows.get(dim.lower())
            if row is None:
                errors.append(f"E-HOOP no row for `{dim}`. Answer it, or write `n/a - <reason>`.")
                continue
            answer = row[1] if len(row) > 1 else ""
            if not answer:
                errors.append(f"E-HOOP `{dim}` has no answer.")
            elif re.match(r"^n/?a\b", answer, re.I) and not re.match(r"^n/?a\s+-\s+\S", answer, re.I):
                errors.append(f"E-HOOP `{dim}`: n/a needs its reason: `n/a - <reason>`.")
            for i in unknown_ids(row[2] if len(row) > 2 else ""):
                errors.append(f"E-HOOP `{dim}`: {i} is not a requirement of this spec.")

    if "Open questions" in sec and status == "approved":
        for row in table_rows(sec["Open questions"]):
            if len(row) > 4 and row[4].lower().startswith("y"):
                errors.append(f"E-OPEN {row[0]} still blocks. An approved spec has no blocking question: record the answer, or move it out of scope.")

    if "Answers" in sec:
        none, _ = is_none(sec["Answers"])
        items = [m.group(1) for m in (REQ_RE.match(l) for l in sec["Answers"].splitlines()) if m]
        if not none and not items:
            errors.append("E-ANSWERS `## Answers` is empty. Write each answer, or `None - no question was asked`.")
        for item in items:
            label = item[:40]
            if not QUOTE_RE.search(item):
                errors.append(f'E-ANSWERS `{label}`: no quoted words. An answer is the person\'s words, verbatim, in "quotes".')
            if not DATE_RE.search(item):
                errors.append(f"E-ANSWERS `{label}`: no date (YYYY-MM-DD).")
            tail = QUOTE_RE.sub("", item)
            if not ID_RE.search(tail) and not any(t in tail.lower() for t in ANSWER_TARGETS):
                errors.append(f"E-ANSWERS `{label}`: names no requirement it changes. End with the ID, or Out of scope / Hoop constraints / Must never / Decision.")
            for i in [x for x in ID_RE.findall(tail) if x not in known]:
                errors.append(f"E-ANSWERS `{label}`: {i} is not a requirement of this spec.")

    return errors


def run_hook():
    try:
        event = json.load(sys.stdin)
    except ValueError:
        return 0
    path = (event.get("tool_input") or {}).get("file_path") or ""
    if not path.replace("\\", "/").endswith("/spec.md"):
        return 0
    try:
        with open(path, encoding="utf-8") as f:
            text = f.read()
    except OSError:
        return 0
    if MARKER not in "\n".join(text.splitlines()[:5]):
        return 0
    errors = check(text, strict=False)
    if not errors:
        return 0
    print(f"lead spec gate: {path} does not pass. Fix each line, then save again.", file=sys.stderr)
    for e in errors:
        print(f"  {e}", file=sys.stderr)
    return 2


def main(argv):
    if len(argv) == 2 and argv[1] == "--hook":
        return run_hook()
    if len(argv) == 3 and argv[1] == "--ids":
        with open(argv[2], encoding="utf-8") as f:
            _, sec = split_sections(f.read())
        for rid, _, _ in requirements(sec.get("Requirements", "")):
            if rid:
                print(rid)
        return 0
    if len(argv) != 2 or argv[1].startswith("-"):
        print(__doc__, file=sys.stderr)
        return 64
    with open(argv[1], encoding="utf-8") as f:
        errors = check(f.read(), strict=True)
    for e in errors:
        print(f"{argv[1]}: {e}")
    if errors:
        print(f"{len(errors)} problem(s). The spec cannot go to a person yet.")
        return 1
    print(f"{argv[1]}: ok")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
