#!/usr/bin/env python3
"""Fixture tests for check-cljs-routes.py. A check that cannot fail passes
forever, so each case writes one reference and expects the check to pass or
to name it.

Usage: scripts/dev/check-cljs-routes_test.py   (from the repo root)
"""

import os
import subprocess
import sys
import tempfile

CHECK = os.path.join(os.path.dirname(os.path.abspath(__file__)), "check-cljs-routes.py")

ROUTES = """(ns webapp.routes)
(def base-route "")
(def routes
  (atom
   [base-route
    {"" :home
     "/agents" [["" :agents]
                [["/" :agent-id "/edit"] :edit-agent]]
     ["/roles/" :connection-name "/configure"] :configure-role
     "/settings" {"/license" :license}}]))
(defn url-for [& args] nil)
"""

# (name, source of a file that uses routes, the route it must name or None)
CASES = [
    ("url-for a route", '(routes/url-for :agents)', None),
    ("url-for a nested route", '(url-for :edit-agent :agent-id "a")', None),
    ("url-for a map route", '(url-for :license)', None),
    ("url-for a pair route", '(url-for :configure-role :connection-name "x")', None),
    ("navigate a route", '(rf/dispatch [:navigate :home])', None),
    ("map key", '{:label "Agents" :navigate :agents}', None),
    ("activation journey keys", '{:route-list :agents :route-create :edit-agent}', None),
    ("navigate as a value", '{:action :navigate :route (:navigate r)}', None),
    ("text in a string", '"(url-for :gone)"', None),
    ("text in a comment", ';; (url-for :gone)\n(url-for :home)', None),
    ("discarded form", '#_{:navigate :gone :uri (url-for :gone)}\n(url-for :home)', None),
    ("dynamic name", '(rf/dispatch [:navigate destiny])', None),
    ("url-for a missing route", '(routes/url-for :gone)', "gone"),
    ("navigate a missing route", '(rf/dispatch [:navigate :gone {} :id 1])', "gone"),
    ("missing map key", '{:label "Gone" :uri "/x" :navigate :gone}', "gone"),
    ("missing journey key", '{:route-list :agents :route-create :gone}', "gone"),
    ("a param is not a route", '(url-for :agent-id)', "agent-id"),
    ("after a deref", '{:a @(rf/subscribe [:x]) :navigate :gone}', "gone"),
    ("in an anonymous fn", '#(rf/dispatch [:navigate :gone])', "gone"),
    ("after a delimiter character", '(let [c \\)] (url-for :gone))', "gone"),
    ("after a quote character", '(str \\" (url-for :gone))', "gone"),
    ("after a tagged value", '{:id #uuid "00000000-0000-0000-0000-000000000000" :navigate :gone}', "gone"),
    ("after a namespaced map", '{:a #:x{:b 1} :navigate :gone}', "gone"),
]

# Sources the reader cannot parse: the check must stop, not pass or hang.
UNREADABLE = [
    ("a stray closer", '(url-for :home))'),
    ("an unclosed form", '(url-for :home'),
]


def run(source):
    with tempfile.TemporaryDirectory() as src:
        os.makedirs(os.path.join(src, "webapp"))
        with open(os.path.join(src, "webapp", "routes.cljs"), "w") as f:
            f.write(ROUTES)
        with open(os.path.join(src, "webapp", "page.cljs"), "w") as f:
            f.write("(ns webapp.page)\n" + source + "\n")
        try:
            return subprocess.run([sys.executable, CHECK, src], capture_output=True, text=True, timeout=10)
        except subprocess.TimeoutExpired:
            return subprocess.CompletedProcess([], -1, "", "timed out\n")


def main():
    failed = 0
    for name, source, missing in CASES:
        got = run(source)
        if missing is None:
            ok = got.returncode == 0
        else:
            ok = got.returncode == 1 and f"no bidi route :{missing}\n" in got.stdout
        if not ok:
            failed += 1
            print(f"FAIL: {name}\n    exit {got.returncode}\n    {got.stdout}{got.stderr}")
    for name, source in UNREADABLE:
        got = run(source)
        if not (got.returncode == 2 and "page.cljs:2: cannot read" in got.stderr):
            failed += 1
            print(f"FAIL: {name}\n    exit {got.returncode}\n    {got.stdout}{got.stderr}")
    total = len(CASES) + len(UNREADABLE)
    print(f"{total - failed} passed, {failed} failed")
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()
