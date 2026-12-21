#!/usr/bin/env python3
"""Review latency of the last merged pull requests of a repository, through `gh api` (REST only).

  pr_stats.py <owner/name> [count]     default count: 100

Prints medians and tails for size, time from ready to the first human review, and time to merge.
Use it as the baseline before a change to how the team reviews, and run it again after.
A review by the author, or by a bot account, is not a human review.
"""
import concurrent.futures as cf
import json
import subprocess
import sys
from datetime import datetime

BOT_HINTS = ("qodo", "copilot", "linear", "claude", "codecov", "dependabot", "renovate")


def gh(path):
    r = subprocess.run(["gh", "api", path], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError(f"{path}: {r.stderr.strip()[:200]}")
    return json.loads(r.stdout)


def is_bot(user):
    if not user:
        return True
    login = (user.get("login") or "").lower()
    return user.get("type") == "Bot" or login.endswith("[bot]") or any(h in login for h in BOT_HINTS)


def collect(repo, want):
    merged, page = [], 1
    while len(merged) < want and page <= 8:
        batch = gh(f"repos/{repo}/pulls?state=closed&sort=updated&direction=desc&per_page=100&page={page}")
        if not batch:
            break
        merged += [p for p in batch if p.get("merged_at")]
        page += 1
    merged = sorted(merged, key=lambda p: p["merged_at"], reverse=True)[:want]

    def one(p):
        n = p["number"]
        d = gh(f"repos/{repo}/pulls/{n}")
        reviews = gh(f"repos/{repo}/pulls/{n}/reviews?per_page=100")
        timeline = gh(f"repos/{repo}/issues/{n}/timeline?per_page=100")
        ready = [e["created_at"] for e in timeline if e.get("event") == "ready_for_review"]
        author = d["user"]["login"]
        human = [r for r in reviews
                 if r.get("submitted_at") and not is_bot(r.get("user")) and r["user"]["login"] != author]
        return {
            "created": d["created_at"], "ready": ready[-1] if ready else d["created_at"],
            "merged": d["merged_at"], "size": d["additions"] + d["deletions"], "files": d["changed_files"],
            "comments": d["review_comments"],
            "first_review": min((r["submitted_at"] for r in human), default=None),
            "changes_requested": any(r["state"] == "CHANGES_REQUESTED" for r in human),
            "bot_review": any(r.get("submitted_at") and is_bot(r.get("user")) for r in reviews),
        }

    rows, failed = [], 0
    with cf.ThreadPoolExecutor(max_workers=6) as ex:
        for fut in cf.as_completed([ex.submit(one, p) for p in merged]):
            try:
                rows.append(fut.result())
            except RuntimeError as e:
                failed += 1
                print(f"pr_stats: {e}", file=sys.stderr)
    return sorted(rows, key=lambda r: r["merged"], reverse=True), failed


def hours(a, b):
    t = lambda s: datetime.fromisoformat(s.replace("Z", "+00:00"))
    return max(0.0, (t(b) - t(a)).total_seconds() / 3600)


def quantile(xs, p):
    xs = sorted(xs)
    if not xs:
        return float("nan")
    k = (len(xs) - 1) * p
    lo = int(k)
    hi = min(lo + 1, len(xs) - 1)
    return xs[lo] + (xs[hi] - xs[lo]) * (k - lo)


def report(repo, rows, failed):
    out = [f"# Review latency: {repo}", "",
           f"{len(rows)} merged pull requests, {rows[-1]['merged'][:10]} to {rows[0]['merged'][:10]}."]
    if failed:
        out.append(f"{failed} pull request(s) could not be read and are not counted.")
    reviewed = [r for r in rows if r["first_review"]]
    out += ["", "| Measure | n | p50 | p75 | p90 |", "|---|---|---|---|---|"]

    def line(name, xs, unit):
        out.append(f"| {name} | {len(xs)} | {quantile(xs, .5):.1f}{unit} | {quantile(xs, .75):.1f}{unit} | {quantile(xs, .9):.1f}{unit} |")

    line("Lines changed", [r["size"] for r in rows], "")
    line("Files changed", [r["files"] for r in rows], "")
    line("Ready to first human review", [hours(r["ready"], r["first_review"]) for r in reviewed], " h")
    line("First human review to merge", [hours(r["first_review"], r["merged"]) for r in reviewed], " h")
    line("Ready to merge", [hours(r["ready"], r["merged"]) for r in rows], " h")
    out += ["",
            f"- With a human review: {len(reviewed)} of {len(rows)}.",
            f"- With a formal change request: {sum(r['changes_requested'] for r in rows)} of {len(rows)}.",
            f"- With a bot review: {sum(r['bot_review'] for r in rows)} of {len(rows)}.",
            "", "| Lines changed | n | Ready to first review p50 | Ready to merge p50 | Review comments p50 |",
            "|---|---|---|---|---|"]
    for lo, hi, name in ((0, 50, "up to 50"), (51, 300, "51 to 300"), (301, 1000, "301 to 1000"),
                         (1001, 3000, "1001 to 3000"), (3001, 10**9, "over 3000")):
        b = [r for r in rows if lo <= r["size"] <= hi]
        if not b:
            continue
        br = [r for r in b if r["first_review"]]
        first = f"{quantile([hours(r['ready'], r['first_review']) for r in br], .5):.1f} h" if br else "none"
        out.append(f"| {name} | {len(b)} | {first} | {quantile([hours(r['ready'], r['merged']) for r in b], .5):.1f} h "
                   f"| {quantile([r['comments'] for r in b], .5):.0f} |")
    return "\n".join(out) + "\n"


def main(argv):
    if len(argv) < 2 or argv[1].startswith("-"):
        print(__doc__, file=sys.stderr)
        return 64
    want = int(argv[2]) if len(argv) > 2 else 100
    rows, failed = collect(argv[1], want)
    if not rows:
        print("pr_stats: no merged pull request could be read.", file=sys.stderr)
        return 1
    sys.stdout.write(report(argv[1], rows, failed))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
