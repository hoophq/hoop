#!/usr/bin/env python3
"""Review map for a hoop change: what a person must read, in which order, and what they can skim.

  pr_map.py [--base origin/main]            the current branch against its base
  pr_map.py --pr <number> [--repo o/name]   a pull request, read through `gh api`
  pr_map.py --numstat <file | ->            `git diff --numstat --no-renames` output

The areas and their questions are hoop's own rules (CLAUDE.md, "Compatibility"). The minutes and the
split hint are rules of thumb, not measurements.
"""
import json
import re
import subprocess
import sys

LINES_PER_HOUR = 300      # rule of thumb for careful reading
SPLIT_READ_LINES = 800    # above this, with 3 modules or 3 risk areas, suggest a split

SKIM = [
    r"\.pb\.go$", r"^gateway/api/openapi/", r"(^|/)go\.sum$", r"(^|/)go\.work\.sum$",
    r"(^|/)package-lock\.json$", r"(^|/)bun\.lock$", r"(^|/)Cargo\.lock$", r"\.wasm$", r"\.snap$",
    r"\.(png|jpe?g|gif|svg|mp4|ico|woff2?)$", r"(^|/)dist/", r"\.min\.(js|css)$",
]
TESTS = [
    r"_test\.go$", r"_test\.sh$", r"_test\.py$", r"\.(test|spec)\.[jt]sx?$",
    r"(^|/)testdata/", r"(^|/)__tests__/", r"(^|/)e2e/",
]
# First match wins. Each area carries the question a reviewer must answer about it.
RISK = [
    ("Wire contract", [r"^common/proto/transport\.proto$", r"^common/proto/(agent|client|gateway|system)/"],
     "Can a released agent process this? New fields optional with a safe default; no packet type or spec key changed or removed."),
    ("Agent capability", [r"^gateway/broker/headers\.go$"],
     "Is the new behaviour gated on the capability, and does it fail closed when an old agent does not send it?"),
    ("Sidecar config", [r"^sidecar/daemon/", r"^sidecar/telemetry/config\.go$"],
     "Does each new config field omit its zero value and carry `cap:`? Would a released sidecar refuse the document?"),
    ("Migration", [r"^gateway/migrations/"],
     "Is the number free on main? Does `down 1` roll back? Does main's code run on the migrated schema while gateways roll?"),
    ("Auth and routes", [r"^gateway/api/server\.go$", r"^gateway/api/(apiroutes|login|mcpauth)/",
                         r"^(gateway|agent|client|sidecar)/.*(auth|middleware)[^/]*$"],
     "Who can reach this, and in which role? Middleware order and analytics tracking kept?"),
    ("Feature flag", [r"^common/featureflag/"],
     "Does the default match the blast radius, and does the else branch keep the old behaviour?"),
    ("Analytics event", [r"^gateway/analytics/events\.go$"],
     "Was an event removed or renamed? Then the PR names its dashboard and its successor."),
    ("Env and deploy", [r"^gateway/appconfig/", r"^deploy/", r"(^|/)\.env\.sample$"],
     "Does an env var change come with the Helm chart and `.env.sample` in this PR?"),
    ("Dependency pin", [r"(^|/)go\.mod$", r"^go\.work$"],
     "Is libhoop pinned to a commit on libhoop main, not on a PR branch?"),
    ("Journey", [r"^journeys/"],
     "Did a journey step or default change on purpose, and does the file give the business reason?"),
    ("Team config", [r"^\.claude/", r"(^|/)CLAUDE\.md$", r"^\.github/workflows/"],
     "This changes every engineer's agent or the CI. Is that the intent of the PR?"),
]
DOCS = [r"\.mdx?$", r"\.txt$"]


def matches(path, patterns):
    return any(re.search(p, path) for p in patterns)


def classify(path):
    """Return (bucket, area). bucket: skim, tests, risk, docs or logic."""
    if matches(path, SKIM):
        return "skim", None
    if matches(path, TESTS):
        return "tests", None
    for area, patterns, _ in RISK:
        if matches(path, patterns):
            return "risk", area
    if matches(path, DOCS):
        return "docs", None
    return "logic", None


def module(path):
    parts = path.split("/")
    if len(parts) == 1:
        return "(root)"
    if parts[0] in ("gateway", "sidecar", "webapp_v2", "client", "agent", "common") and len(parts) > 2:
        return "/".join(parts[:2])
    return parts[0]


def parse_numstat(text):
    files = []
    for line in text.splitlines():
        cols = line.split("\t")
        if len(cols) < 3:
            continue
        added = 0 if cols[0] == "-" else int(cols[0])
        deleted = 0 if cols[1] == "-" else int(cols[1])
        files.append((cols[2], added, deleted))
    return files


def run(cmd):
    r = subprocess.run(cmd, capture_output=True, text=True)
    if r.returncode != 0:
        sys.exit(f"pr_map: `{' '.join(cmd)}` failed: {r.stderr.strip()[:300]}")
    return r.stdout


def from_pr(number, repo):
    if not repo:
        url = run(["git", "remote", "get-url", "origin"]).strip()
        m = re.search(r"[:/]([^/:]+/[^/]+?)(?:\.git)?$", url)
        if not m:
            sys.exit("pr_map: cannot read owner/name from the origin remote; pass --repo.")
        repo = m.group(1)
    files, page = [], 1
    while True:
        batch = json.loads(run(["gh", "api", f"repos/{repo}/pulls/{number}/files?per_page=100&page={page}"]))
        files += [(f["filename"], f["additions"], f["deletions"]) for f in batch]
        if len(batch) < 100:
            return files
        page += 1


def fmt_files(items, cap=12):
    items = sorted(items, key=lambda f: -(f[1] + f[2]))
    out = [f"`{p}` (+{a} -{d})" for p, a, d in items[:cap]]
    if len(items) > cap:
        out.append(f"and {len(items) - cap} more")
    return ", ".join(out)


def render(files):
    buckets = {"risk": {}, "logic": {}, "tests": [], "skim": [], "docs": []}
    for f in files:
        bucket, area = classify(f[0])
        if bucket == "risk":
            buckets["risk"].setdefault(area, []).append(f)
        elif bucket == "logic":
            buckets["logic"].setdefault(module(f[0]), []).append(f)
        else:
            buckets[bucket].append(f)

    def lines(items):
        return sum(a + d for _, a, d in items)

    risk_lines = sum(lines(v) for v in buckets["risk"].values())
    logic_lines = sum(lines(v) for v in buckets["logic"].values())
    read = risk_lines + logic_lines
    out = ["## Review map", ""]
    out.append(f"{len(files)} files, +{sum(f[1] for f in files)} -{sum(f[2] for f in files)}. "
               f"Read: {read} lines (needs judgment {risk_lines}, logic {logic_lines}). "
               f"Tests: {lines(buckets['tests'])}. Skim: {lines(buckets['skim'])}. Docs: {lines(buckets['docs'])}.")
    if read:
        out.append(f"About {max(5, round(read / LINES_PER_HOUR * 60 / 5) * 5)} minutes to read, "
                   f"at {LINES_PER_HOUR} changed lines an hour (rule of thumb).")
    out.append("")

    out.append("### Needs judgment")
    if buckets["risk"]:
        out += ["", "| Area | Question to answer | Files |", "|---|---|---|"]
        for area, _, question in RISK:
            if area in buckets["risk"]:
                out.append(f"| {area} | {question} | {fmt_files(buckets['risk'][area], 6)} |")
    else:
        out += ["", "No file in a risk area."]
    out.append("")

    out.append("### Logic")
    out.append("")
    if buckets["logic"]:
        for mod, items in sorted(buckets["logic"].items(), key=lambda kv: -lines(kv[1])):
            out.append(f"- **{mod}** ({lines(items)} lines): {fmt_files(items)}")
    else:
        out.append("None.")
    out.append("")

    for title, key in (("Tests", "tests"), ("Skim (generated or mechanical)", "skim"), ("Docs", "docs")):
        if buckets[key]:
            out += [f"### {title}", "", f"{lines(buckets[key])} lines: {fmt_files(buckets[key], 8)}", ""]

    mods = len(buckets["logic"])
    areas = len(buckets["risk"])
    if read > SPLIT_READ_LINES and (mods >= 3 or areas >= 3):
        out += ["### Split?", "",
                f"{read} lines to read across {mods} modules and {areas} risk areas. Check if one complete flow can "
                "merge first, behind a flag. Cut by flow, never by layer.", ""]
    return "\n".join(out).rstrip() + "\n"


def main(argv):
    args = argv[1:]
    opt = {}
    while args:
        a = args.pop(0)
        if a in ("--base", "--pr", "--repo", "--numstat") and args:
            opt[a] = args.pop(0)
        else:
            print(__doc__, file=sys.stderr)
            return 64
    if "--numstat" in opt:
        src = opt["--numstat"]
        text = sys.stdin.read() if src == "-" else open(src, encoding="utf-8").read()
        files = parse_numstat(text)
    elif "--pr" in opt:
        files = from_pr(opt["--pr"], opt.get("--repo"))
    else:
        base = opt.get("--base", "origin/main")
        files = parse_numstat(run(["git", "diff", "--numstat", "--no-renames", f"{base}...HEAD"]))
    if not files:
        print("pr_map: no changed file.", file=sys.stderr)
        return 1
    sys.stdout.write(render(files))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
