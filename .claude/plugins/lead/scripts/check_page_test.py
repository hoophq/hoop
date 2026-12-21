#!/usr/bin/env python3
"""Tests for check_page.py. Run: python3 scripts/check_page_test.py"""
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import check_page as c  # noqa: E402
from validate_spec_test import DECIDED, OPEN  # noqa: E402

PAGE = """<!-- lead:page -->
<!-- spec: STAMP -->
# Listener health

**Decision**: the control plane shows the state of each listener from the heartbeat it already gets (P1)

## Why

- The heartbeat already names each listener, so no sidecar changes [E2]
- An admin found the stopped listener in the prototype without help [E3] [E4]

## Market

Product A shows a status for each proxy; none shows it for each listener. [E1]

| Who | How |
|---|---|
| Product A | Heartbeat every 30 s, green or red in the console |

## Proposals

| | P1 (chosen) | P2 |
|---|---|---|
| What | The plane keeps the last heartbeat | The sidecar reports its state |
| Seen | ![P1](evidence/p1-view.png) | not built |
| Cost | S, no wire change | M, a sidecar config change |

## Built first

D1: the route and the view for one sidecar. An admin sees each listener and its last heartbeat.

## Open

- G3: do admins want an email alert too? - the design lead
"""


def page_for(spec, page=PAGE):
    return page.replace("STAMP", c.stamp(spec))


def codes(spec, page, page_dir=None):
    return sorted({e.split()[0] for e in c.check(spec, page, page_dir)})


class PageTest(unittest.TestCase):
    def test_good_page(self):
        self.assertEqual(c.check(DECIDED, page_for(DECIDED)), [])

    def test_template_is_not_a_finished_page(self):
        path = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "templates", "page.md")
        with open(path, encoding="utf-8") as f:
            self.assertIn("P-PLACEHOLDER", codes(DECIDED, f.read()))

    def test_not_a_page(self):
        self.assertEqual(codes(DECIDED, "# Notes\n"), ["P-MARKER"])

    def test_stale_when_the_spec_changes(self):
        page = page_for(DECIDED)
        self.assertEqual(codes(DECIDED.replace("90 seconds", "60 seconds"), page), ["P-STALE"])
        self.assertIn("P-STAMP", codes(DECIDED, page.replace("<!-- spec: " + c.stamp(DECIDED) + " -->\n", "")))

    def test_too_long(self):
        page = page_for(DECIDED).replace("## Open", "word " * 400 + "\n\n## Open")
        self.assertIn("P-LONG", codes(DECIDED, page))

    def test_cites_only_what_the_spec_holds(self):
        self.assertIn("P-REF", codes(DECIDED, page_for(DECIDED).replace("[E2]", "[E9]")))
        self.assertIn("P-REF", codes(DECIDED, page_for(DECIDED).replace("- G3:", "- G8:")))
        self.assertIn("P-REF", codes(DECIDED, page_for(DECIDED).replace("D1: the route", "D7: the route")))
        self.assertIn("P-REF", codes(DECIDED, page_for(DECIDED).replace("| P2 |", "| P3 |")))

    def test_p99_is_not_a_proposal(self):
        page = page_for(DECIDED).replace("no sidecar changes [E2]", "no sidecar changes and P99 stays at 2 ms [E2]")
        self.assertEqual(c.check(DECIDED, page), [])

    def test_a_list_line_cites_its_evidence(self):
        self.assertIn("P-CLAIM", codes(DECIDED, page_for(DECIDED).replace("no sidecar changes [E2]", "no sidecar changes")))

    def test_decision_matches_the_spec(self):
        self.assertIn("P-DECISION", codes(DECIDED, page_for(DECIDED).replace("it already gets (P1)", "it already gets (P2)")))
        self.assertIn("P-DECISION", codes(DECIDED, page_for(DECIDED).replace("it already gets (P1)", "it already gets")))

    def test_open_spec_presents_no_decision(self):
        blocked = OPEN.replace("| decision | closed - E2 |", "| decision | open |")
        self.assertIn("P-DECISION", codes(blocked, page_for(blocked)))
        waiting = page_for(blocked).replace(
            "**Decision**: the control plane shows the state of each listener from the heartbeat it already gets (P1)",
            "**Not decided**: we do not know yet if the heartbeat names each listener (G2)")
        self.assertEqual(c.check(blocked, waiting), [])
        self.assertIn("P-DECISION", codes(blocked, waiting.replace("(G2)", "")))

    def test_image_must_exist(self):
        with tempfile.TemporaryDirectory() as d:
            self.assertIn("P-IMAGE", codes(DECIDED, page_for(DECIDED), d))
            os.mkdir(os.path.join(d, "evidence"))
            open(os.path.join(d, "evidence", "p1-view.png"), "w").close()
            self.assertEqual(c.check(DECIDED, page_for(DECIDED), d), [])


if __name__ == "__main__":
    unittest.main()
