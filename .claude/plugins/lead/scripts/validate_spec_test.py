#!/usr/bin/env python3
"""Tests for validate_spec.py. Run: python3 scripts/validate_spec_test.py"""
import io
import json
import os
import sys
import tempfile
import unittest
from contextlib import redirect_stderr

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import validate_spec as v  # noqa: E402

READY = """<!-- lead:spec -->
# Listener health: spec

**Status**: ready
**Decided**: 2026-12-20 - Ana: "P1, we already have the heartbeat"

## Problem

An admin cannot see that a sidecar listener stopped. Two customers found out from their users.

**Number**: 8 of the 10 design partners open the health view in the 30 days after release, read at
the `hoop-view-listener-health` event.

## Market

The feature exists in the market, as a status page for each proxy.

| Who | How they do it | Standard or differentiator | Evidence |
|---|---|---|---|
| Product A | The proxy sends a heartbeat every 30 s; the console shows green or red | standard | E1 |

## Our product

| | What | Evidence |
|---|---|---|
| Have | Each sidecar already sends a heartbeat to the control plane | E2 |
| Missing | The control plane does not store the time of the last heartbeat for each listener | E2 |
| Allows | The sidecar knows the state of each listener, not only of the process | E2 |
| Prevents | nothing | |

## Proposals

### P1: Reuse the heartbeat

- **What**: The control plane keeps the last heartbeat of each listener and shows one row for each.
- **Differs in**: where the state is computed: in the control plane
- **Prototype**: E3
- **Cost**: S; gateway and webapp_v2; no wire change
- **Proves**: the admin finds the stopped listener in one look
- **Does not prove**: the load of 1,000 sidecars

### P2: The sidecar reports its own state

- **What**: The sidecar computes the state and sends it as a new config field.
- **Differs in**: where the state is computed: in the sidecar
- **Prototype**: not built - it needs a new field every released sidecar would refuse
- **Cost**: M; sidecar, gateway and webapp_v2; a sidecar config change

## Decision

**Chosen**: P1

- A1 The heartbeat already carries what the view needs - E2
- A2 The admin found the stopped listener in the prototype without help - E3, E4

**Rejected**:

- P2: a released sidecar refuses a document with a key it cannot decode - E2

## Requirements

- **LSH-01** WHEN an admin opens a sidecar THE control plane SHALL show one row for each listener with its state and the time of its last heartbeat
- **LSH-02** IF a listener sent no heartbeat for 90 seconds THEN THE control plane SHALL show its state as `down`
- **LSH-03** WHEN the health view renders THE gateway SHALL emit the `hoop-view-listener-health` event
- **LSH-04** IF a user with the standard role requests the health route THEN THE gateway SHALL answer 403

## Constraints

| Dimension | Answer | Requirement |
|---|---|---|
| Sidecar or gateway | Sidecar, shown by the control plane | LSH-01 |
| Old sidecars | n/a - the plane reads a field every released sidecar sends | |
| Old agents | n/a - no agent in this path | |
| Deploy window | n/a - no schema change | |
| Feature flag | no | |
| Migration | no | |
| Env var | no | |
| API | GET /api/sidecars/:id/health, admin and auditor | LSH-01 |
| Analytics event | hoop-view-listener-health, new | LSH-03 |
| License | both | |
| Roles | admin and auditor read; standard gets 403 | LSH-04 |
| Journeys | none | |
| ADR | n/a - one module, cheap to reverse | |
| Docs | one section in the sidecar reference | |

## Deliveries

| # | Delivery | Requirements | Flag |
|---|---|---|---|
| D1 | The route and the view for one sidecar | LSH-01, LSH-04 | none |
| D2 | The `down` state and the event | LSH-02, LSH-03 | none |

## Open

| # | Gap | Filled by | Blocks | Status |
|---|---|---|---|---|
| G1 | Does the market show listener state? | market | decision | closed - E1 |
| G2 | Does the heartbeat carry the listener? | code | decision | closed - E2 |
| G3 | Do admins want an email alert too? | ask the design lead | nothing | open |

## Evidence

| # | Shows | Kind | Where |
|---|---|---|---|
| E1 | Product A shows a status for each proxy | source | https://example.com/docs/status, read 2026-12-18 |
| E2 | The heartbeat names each listener | code | sidecar/daemon/grpc.go:120 |
| E3 | The view with one stopped listener | capture | evidence/p1-view.png |
| E4 | The admin's reaction to the prototype | words | "I saw it at once" - Design lead, 2026-12-19 |
"""

DECIDED = READY.replace("**Status**: ready", "**Status**: decided")
OPEN = (READY.replace("**Status**: ready", "**Status**: open")
        .replace('**Decided**: 2026-12-20 - Ana: "P1, we already have the heartbeat"\n', ""))


def codes(text, level=None):
    return sorted({e.split()[0] for e in v.check(text, level=level)})


class ReadyTest(unittest.TestCase):
    def test_good_spec_holds_at_every_status(self):
        self.assertEqual(v.check(READY), [])
        self.assertEqual(v.check(DECIDED), [])
        self.assertEqual(v.check(OPEN), [])

    def test_requirement_shape(self):
        self.assertIn("E-REQ", codes(READY.replace("- **LSH-04** IF", "- IF")))
        self.assertIn("E-REQ", codes(READY.replace("THE gateway SHALL answer 403", "the gateway answers 403")))
        self.assertIn("E-REQ", codes(READY.replace("route THEN THE gateway", "route THE gateway")))
        self.assertIn("E-REQ", codes(READY.replace("SHALL answer 403", "SHALL answer 403 and SHALL log it")))
        self.assertIn("E-REQ", codes(READY.replace("WHEN the health view renders THE", "On render the")))
        self.assertIn("E-REQ", codes(READY.replace("SHALL answer 403", "SHALL answer quickly")))

    def test_duplicate_id(self):
        self.assertIn("E-DUP", codes(READY.replace("**LSH-04**", "**LSH-03**")))

    def test_constraints(self):
        self.assertIn("E-CONSTRAINT", codes(READY.replace("| Feature flag | no | |\n", "")))
        self.assertIn("E-CONSTRAINT", codes(READY.replace("n/a - no agent in this path", "n/a")))
        self.assertIn("E-CONSTRAINT", codes(READY.replace("gets 403 | LSH-04 |", "gets 403 | LSH-44 |")))

    def test_every_requirement_is_in_one_delivery(self):
        self.assertIn("E-DELIVERY", codes(READY.replace("| LSH-02, LSH-03 |", "| LSH-02 |")))
        self.assertIn("E-DELIVERY", codes(READY.replace("| LSH-02, LSH-03 |", "| LSH-01, LSH-02, LSH-03 |")))
        self.assertIn("E-DELIVERY", codes(READY.replace("| LSH-02, LSH-03 |", "| LSH-02, LSH-03, LSH-09 |")))
        no_table = READY[:READY.index("| D1 |")] + READY[READY.index("## Open"):]
        self.assertIn("E-DELIVERY", codes(no_table))

    def test_gap_that_blocks_the_build(self):
        bad = READY.replace("| nothing | open |", "| build | open |")
        self.assertEqual(codes(bad), ["E-OPEN"])
        self.assertEqual(v.check(bad.replace("**Status**: ready", "**Status**: decided")), [])

    def test_template_text_in_the_build_sections(self):
        bad = READY.replace("| D1 | The route and the view for one sidecar |", "| D1 | <the thinnest complete flow> |")
        self.assertIn("E-PLACEHOLDER", codes(bad))
        self.assertEqual(v.check(bad.replace("**Status**: ready", "**Status**: decided")), [])


class DecidedTest(unittest.TestCase):
    def test_needs_the_persons_words(self):
        bad = DECIDED.replace('**Decided**: 2026-12-20 - Ana: "P1, we already have the heartbeat"\n', "")
        self.assertIn("E-DECIDED", codes(bad))
        self.assertIn("E-DECIDED", codes(DECIDED.replace(': "P1, we already have the heartbeat"', "")))

    def test_decision_line_on_an_open_spec(self):
        self.assertIn("E-DECIDED", codes(DECIDED.replace("**Status**: decided", "**Status**: open")))

    def test_number(self):
        bad = DECIDED.replace("8 of the 10 design partners open the health view in the 30 days after release",
                              "Admins open the health view")
        self.assertIn("E-NUMBER", codes(bad))

    def test_market(self):
        row = "| Product A | The proxy sends a heartbeat every 30 s; the console shows green or red | standard | E1 |\n"
        self.assertIn("E-MARKET", codes(DECIDED.replace(row, "")))
        none = DECIDED.replace(row, "").replace(
            "The feature exists in the market, as a status page for each proxy.",
            "The feature does not exist in the market.\n\nNone found - the docs of five products - E1")
        self.assertEqual(v.check(none), [])
        self.assertIn("E-NOEVIDENCE", codes(DECIDED.replace("| standard | E1 |", "| standard | |")))

    def test_our_product(self):
        self.assertIn("E-PRODUCT", codes(DECIDED.replace("| Prevents | nothing | |\n", "")))
        self.assertIn("E-PRODUCT", codes(DECIDED.replace("to the control plane | E2 |", "to the control plane | |")))

    def test_two_proposals_with_their_fields(self):
        p2 = DECIDED[DECIDED.index("### P2:"):DECIDED.index("## Decision")]
        self.assertIn("E-PROPOSALS", codes(DECIDED.replace(p2, "").replace("- P2: a released", "- a released")))
        self.assertIn("E-PROPOSALS", codes(DECIDED.replace("- **Cost**: S; gateway and webapp_v2; no wire change\n", "")))
        self.assertIn("E-PROPOSALS", codes(DECIDED.replace("- **Prototype**: not built - it needs", "- **Prototype**: later, it needs")))

    def test_decision_is_held_by_evidence(self):
        self.assertIn("E-DECISION", codes(DECIDED.replace("**Chosen**: P1", "**Chosen**: P7")))
        self.assertIn("E-DECISION", codes(DECIDED.replace("**Chosen**: P1", "**Chosen**: the first one")))
        self.assertIn("E-DECISION", codes(DECIDED.replace("what the view needs - E2", "what the view needs")))
        self.assertIn("E-DECISION", codes(DECIDED.replace("- P2: a released sidecar", "- A released sidecar")))

    def test_gap_that_blocks_the_decision(self):
        self.assertIn("E-OPEN", codes(DECIDED.replace("| decision | closed - E2 |", "| decision | open |")))

    def test_template_text(self):
        self.assertIn("E-PLACEHOLDER", codes(DECIDED.replace("no wire change", "<the riskiest contract>")))


class OpenTest(unittest.TestCase):
    def test_template_holds_as_an_open_spec(self):
        path = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "templates", "spec.md")
        with open(path, encoding="utf-8") as f:
            text = f.read()
        self.assertEqual(v.check(text), [])
        self.assertIn("E-PLACEHOLDER", codes(text, level=1))

    def test_sections_and_status(self):
        self.assertIn("E-SECTION", codes(OPEN.replace("## Market", "## Competitors")))
        self.assertIn("E-STATUS", codes(OPEN.replace("**Status**: open", "")))

    def test_evidence_reference_must_exist(self):
        self.assertIn("E-REF", codes(OPEN.replace("| standard | E1 |", "| standard | E9 |")))
        self.assertIn("E-REF", codes(OPEN.replace("- **Prototype**: E3", "- **Prototype**: E8")))
        self.assertIn("E-REF", codes(OPEN.replace("what the view needs - E2", "what the view needs - E7")))

    def test_a_closed_gap_names_its_evidence(self):
        self.assertIn("E-NOEVIDENCE", codes(OPEN.replace("| closed - E1 |", "| closed |")))
        self.assertIn("E-GAP", codes(OPEN.replace("| nothing | open |", "| nothing | pending |")))
        self.assertIn("E-GAP", codes(OPEN.replace("| nothing | open |", "| later | open |")))

    def test_evidence_rows(self):
        self.assertIn("E-EVIDENCE", codes(OPEN.replace("| source | https", "| blog | https")))
        self.assertIn("E-EVIDENCE", codes(OPEN.replace(", read 2026-12-18 |", " |")))
        self.assertIn("E-EVIDENCE", codes(OPEN.replace('"I saw it at once" - Design lead, 2026-12-19', "the design lead liked it")))
        self.assertIn("E-DUP", codes(OPEN.replace("| E4 | The admin", "| E3 | The admin")))

    def test_evidence_file_must_exist(self):
        with tempfile.TemporaryDirectory() as d:
            self.assertIn("E-EVIDENCE", {e.split()[0] for e in v.check(OPEN, d)})
            os.mkdir(os.path.join(d, "evidence"))
            open(os.path.join(d, "evidence", "p1-view.png"), "w").close()
            self.assertEqual(v.check(OPEN, d), [])


class NextTest(unittest.TestCase):
    def test_open_spec_lists_what_stands_before_decided(self):
        text = OPEN.replace("| decision | closed - E2 |", "| decision | open |")
        out = v.report_next(text, None)
        self.assertIn("Status: open", out)
        self.assertIn("To reach decided:", out)
        self.assertIn("E-DECIDED", out)
        self.assertIn("E-OPEN G2", out)
        self.assertIn("G2 [blocks decision] Does the heartbeat carry the listener? -> code", out)
        self.assertLess(out.index("G2 [blocks decision]"), out.index("G3 [blocks nothing]"))

    def test_ready_spec(self):
        out = v.report_next(READY, None)
        self.assertIn("Status: ready", out)
        self.assertNotIn("To reach", out)


class HookTest(unittest.TestCase):
    def run_hook(self, text, name="spec.md", with_capture=True):
        with tempfile.TemporaryDirectory() as d:
            if with_capture:
                os.mkdir(os.path.join(d, "evidence"))
                open(os.path.join(d, "evidence", "p1-view.png"), "w").close()
            path = os.path.join(d, name)
            with open(path, "w", encoding="utf-8") as f:
                f.write(text)
            stdin, err = sys.stdin, io.StringIO()
            sys.stdin = io.StringIO(json.dumps({"tool_name": "Edit", "tool_input": {"file_path": path}}))
            sys.argv, argv = ["validate_spec.py", "--hook"], sys.argv
            try:
                with redirect_stderr(err):
                    return v.main(sys.argv), err.getvalue()
            finally:
                sys.stdin, sys.argv = stdin, argv

    def test_good_spec(self):
        self.assertEqual(self.run_hook(READY)[0], 0)

    def test_broken_spec_is_sent_back(self):
        code, err = self.run_hook(READY.replace("| LSH-02, LSH-03 |", "| LSH-02 |"))
        self.assertEqual(code, 2)
        self.assertIn("E-DELIVERY LSH-03", err)

    def test_missing_capture_is_sent_back(self):
        code, err = self.run_hook(OPEN, with_capture=False)
        self.assertEqual(code, 2)
        self.assertIn("evidence/p1-view.png does not exist", err)

    def test_other_files_are_ignored(self):
        self.assertEqual(self.run_hook("not a spec", name="notes.md")[0], 0)
        self.assertEqual(self.run_hook(READY.replace(v.MARKER, "").replace("LSH-04", "LSH-03"))[0], 0)


if __name__ == "__main__":
    unittest.main()
