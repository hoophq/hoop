#!/usr/bin/env python3
"""Check for a lead page.md: the one-page version of a spec, for people.

  check_page.py <spec.md> <page.md>   exit 1 lists what to change
  check_page.py --stamp <spec.md>     print the line that ties a page to this version of the spec
  check_page.py --hook                PostToolUse hook: the hook JSON comes on stdin; exit 2 sends the
                                      errors to Claude

The page is generated from the spec and says nothing the spec does not hold. The checks do not read
its language: they read its size, its IDs, its images and its stamp.
"""
import hashlib
import os
import re
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import validate_spec as v  # noqa: E402

MARKER = "<!-- lead:page -->"
MAX_WORDS = 400
STAMP_RE = re.compile(r"<!--\s*spec:\s*([0-9a-f]{12})\s*-->")
IMAGE_RE = re.compile(r"!\[[^\]]*\]\(([^)\s]+)")
CITE_RE = re.compile(r"\[(E\d+)\]")


def stamp(spec_text):
    return hashlib.sha256(spec_text.encode("utf-8")).hexdigest()[:12]


def words(page):
    text = re.sub(r"<!--.*?-->", " ", page, flags=re.S)
    text = re.sub(r"\]\([^)]*\)", "]", text)
    text = re.sub(r"\[E\d+\]", " ", text)
    return len(re.findall(r"[^\W_][\w'’-]*", text))


def decision_line(page):
    """The first line of text under the title: it states the decision, or what blocks it."""
    seen_title = False
    for line in re.sub(r"<!--.*?-->", "", page, flags=re.S).splitlines():
        line = line.strip()
        if not line:
            continue
        if not seen_title:
            seen_title = line.startswith("# ")
            continue
        return line
    return ""


def check(spec_text, page, page_dir=None):
    errors = []
    spec = v.parse(spec_text)
    if MARKER not in "\n".join(page.splitlines()[:5]):
        return ["P-MARKER not a lead page: the first line must be `<!-- lead:page -->`."]

    m = STAMP_RE.search(page)
    if not m:
        errors.append("P-STAMP no stamp. Put the line that `check_page.py --stamp <spec.md>` prints under the first line.")
    elif m.group(1) != stamp(spec_text):
        errors.append("P-STALE the spec changed after this page was made. Make the page again from the spec; never edit it by hand.")

    for p in v.PLACEHOLDER_RE.findall(page)[:6]:
        errors.append(f"P-PLACEHOLDER template text left: {p[:60]}")

    n = words(page)
    if n > MAX_WORDS:
        errors.append(f"P-LONG {n} words; the page holds {MAX_WORDS}. Cut what a reader can lose, and link the spec for the rest.")

    for eid in sorted(set(CITE_RE.findall(page))):
        if eid not in spec["evidence"]:
            errors.append(f"P-REF [{eid}] is not in the spec's Evidence table. The page says nothing the spec does not hold.")

    first = decision_line(page)
    if spec["status"] in ("decided", "ready"):
        if f"({spec['chosen']})" not in first:
            errors.append(f"P-DECISION the first line under the title must state the decision and name ({spec['chosen']}).")
    else:
        gaps = {g["id"] for g in v.open_gaps(spec, {"decision"})}
        named = set(re.findall(r"\bG\d+\b", first))
        if re.search(r"\(P\d+\)", first):
            errors.append("P-DECISION the spec is open: the page must not present a decision.")
        elif gaps and not (named & gaps):
            errors.append(f"P-DECISION the spec is open: the first line under the title must say what blocks the decision and name it ({', '.join(sorted(gaps))}).")

    known = {
        "P": set(spec["proposals"]), "G": {g["id"] for g in spec["gaps"]},
        "D": {d["id"] for d in spec["deliveries"]},
    }
    body = re.sub(r"<!--.*?-->", "", page, flags=re.S)
    # A proposal is P1 to P9; "P99" in a sentence is a percentile, not a proposal.
    for token in sorted(set(re.findall(r"(?<![\w-])(P\d|[GD]\d{1,2})(?![\w-])", body))):
        if token not in known[token[0]]:
            errors.append(f"P-REF {token} is not in the spec.")

    for item in v.items(body):
        if not CITE_RE.search(item) and not re.match(r"^\**[GD]\d+\b", item):
            errors.append(f"P-CLAIM `{item[:50]}`: a line of a list cites its evidence, as [E1], or starts with a gap or a delivery ID.")

    if page_dir:
        for path in IMAGE_RE.findall(page):
            if not re.match(r"^[a-z]+://", path) and not os.path.exists(os.path.join(page_dir, path)):
                errors.append(f"P-IMAGE {path} does not exist next to the page.")
    return errors


def main(argv):
    if len(argv) == 2 and argv[1] == "--hook":
        path, page = v.read_hook_path("page.md", MARKER)
        if path is None:
            return 0
        spec_path = os.path.join(os.path.dirname(path), "spec.md")
        try:
            with open(spec_path, encoding="utf-8") as f:
                spec_text = f.read()
        except OSError:
            print(f"lead page check: no spec.md next to {path}. A page is made from a spec.", file=sys.stderr)
            return 2
        errors = check(spec_text, page, os.path.dirname(path))
        if not errors:
            return 0
        print(f"lead page check: {path} does not pass. Fix each line, then save again.", file=sys.stderr)
        for e in errors:
            print(f"  {e}", file=sys.stderr)
        return 2
    if len(argv) == 3 and argv[1] == "--stamp":
        with open(argv[2], encoding="utf-8") as f:
            print(f"<!-- spec: {stamp(f.read())} -->")
        return 0
    if len(argv) != 3 or argv[1].startswith("-"):
        print(__doc__, file=sys.stderr)
        return 64
    with open(argv[1], encoding="utf-8") as f:
        spec_text = f.read()
    with open(argv[2], encoding="utf-8") as f:
        page = f.read()
    errors = check(spec_text, page, os.path.dirname(os.path.abspath(argv[2])))
    for e in errors:
        print(f"{argv[2]}: {e}")
    if errors:
        print(f"{len(errors)} problem(s).")
        return 1
    print(f"{argv[2]}: ok, {words(page)} words")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
