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

GOOD = """<!-- lead:spec -->
# Listener health: specification

**Status**: ready

## Problem

An admin cannot see that a sidecar listener stopped. Two customers found out from their users.

## Success metric

8 of the 10 design partners open the health view in the 30 days after release. Read at the
`hoop-view-listener-health` event.

## Out of scope

| Item | Reason |
|---|---|
| Alerts by email | The admin asked for the view first |

## Must never

| # | Must never | Requirement |
|---|---|---|
| N1 | Show a listener as healthy when it is down | LSH-02 |

## External behavior

None - the feature reads hoop's own data only.

## Hoop constraints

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

## Requirements

### See the state of each listener (P1)

- **LSH-01** WHEN an admin opens a sidecar THE control plane SHALL show one row for each listener with its state and the time of its last heartbeat
- **LSH-02** IF a listener sent no heartbeat for 90 seconds THEN THE control plane SHALL show its state as `down`
- **LSH-03** WHEN the health view renders THE gateway SHALL emit the `hoop-view-listener-health` event
- **LSH-04** IF a user with the standard role requests the health route THEN THE gateway SHALL answer 403

## Open questions

| # | Question | Owner | Default if no answer | Blocks |
|---|---|---|---|---|
| Q2 | Show listeners of a disabled sidecar? | Design lead | Hide them | yes |

## Answers

- Q1 heartbeat limit: Eng lead, 2026-12-18: "90 seconds, three missed beats" - LSH-02

## Sources

- brief.md, research/heartbeat.md
"""


def codes(text, strict=True):
    return sorted({e.split()[0] for e in v.check(text, strict)})


class GateTest(unittest.TestCase):
    def test_good_spec_passes(self):
        self.assertEqual(v.check(GOOD), [])

    def test_template_does_not_pass_the_full_gate(self):
        path = os.path.join(os.path.dirname(__file__), "..", "templates", "spec.md")
        with open(path, encoding="utf-8") as f:
            text = f.read()
        self.assertIn("E-PLACEHOLDER", codes(text))
        self.assertEqual(v.check(text, strict=False), [], "the hook leaves a draft alone")

    def test_missing_section(self):
        self.assertIn("E-SECTION", codes(GOOD.replace("## Must never", "## Never")))

    def test_missing_status(self):
        self.assertIn("E-STATUS", codes(GOOD.replace("**Status**: ready", "")))

    def test_requirement_without_id(self):
        self.assertIn("E-REQ-ID", codes(GOOD.replace("- **LSH-04** IF", "- IF")))

    def test_duplicate_id(self):
        self.assertIn("E-REQ-DUP", codes(GOOD.replace("**LSH-04**", "**LSH-03**")))

    def test_no_shall(self):
        self.assertIn("E-REQ-EARS", codes(GOOD.replace("THE gateway SHALL answer 403", "the gateway answers 403")))

    def test_if_without_then(self):
        self.assertIn("E-REQ-EARS", codes(GOOD.replace("route THEN THE gateway", "route THE gateway")))

    def test_two_shall(self):
        bad = GOOD.replace("SHALL answer 403", "SHALL answer 403 and SHALL log the attempt")
        self.assertIn("E-REQ-EARS", codes(bad))

    def test_no_ears_pattern(self):
        self.assertIn("E-REQ-EARS", codes(GOOD.replace("WHEN the health view renders THE", "On render the")))

    def test_vague_word(self):
        self.assertIn("E-REQ-VAGUE", codes(GOOD.replace("SHALL answer 403", "SHALL answer quickly")))
        self.assertIn("E-REQ-VAGUE", codes(GOOD.replace("SHALL answer 403", "SHALL answer 403, and should log")))

    def test_metric_needs_a_number(self):
        bad = GOOD.replace("8 of the 10 design partners open the health view in the 30 days after release.",
                           "Admins open the health view.")
        self.assertIn("E-METRIC", codes(bad))

    def test_must_never_cites_a_real_requirement(self):
        self.assertIn("E-NEVER", codes(GOOD.replace("is down | LSH-02 |", "is down | LSH-09 |")))
        self.assertIn("E-NEVER", codes(GOOD.replace("is down | LSH-02 |", "is down | |")))

    def test_must_never_none_needs_the_words(self):
        table = GOOD[GOOD.index("| # | Must never"):GOOD.index("## External behavior")]
        self.assertIn("E-NEVER", codes(GOOD.replace(table, "None\n\n")))
        self.assertEqual(v.check(GOOD.replace(table, 'None - Eng lead: "nothing here can hurt a user"\n\n')), [])

    def test_external_behavior_assumed_blocks(self):
        ext = ("| Behavior relied on | Verified by | Evidence |\n|---|---|---|\n"
               "| The API pages at 100 rows | assumed | none |\n")
        bad = GOOD.replace("None - the feature reads hoop's own data only.\n", ext)
        self.assertIn("E-EXT", codes(bad))
        self.assertEqual(v.check(bad.replace("| assumed | none |", "| doc | vendor reference, read 2026-12-18 |")), [])

    def test_hoop_dimension_missing_or_unreasoned(self):
        self.assertIn("E-HOOP", codes(GOOD.replace("| Feature flag | no | |\n", "")))
        self.assertIn("E-HOOP", codes(GOOD.replace("n/a - no agent in this path", "n/a")))
        self.assertIn("E-HOOP", codes(GOOD.replace("standard gets 403 | LSH-04 |", "standard gets 403 | LSH-44 |")))

    def test_answer_needs_quote_date_and_target(self):
        self.assertIn("E-ANSWERS", codes(GOOD.replace('"90 seconds, three missed beats"', "90 seconds")))
        self.assertIn("E-ANSWERS", codes(GOOD.replace("2026-12-18: ", ": ")))
        self.assertIn("E-ANSWERS", codes(GOOD.replace('beats" - LSH-02', 'beats"')))

    def test_approved_needs_words_and_no_blocking_question(self):
        approved = GOOD.replace("**Status**: ready", "**Status**: approved")
        self.assertEqual(codes(approved), ["E-APPROVED", "E-OPEN"])
        line = '**Status**: approved\n**Approved**: 2026-12-20 - Eng lead: "go ahead with this"'
        done = GOOD.replace("**Status**: ready", line).replace("| Hide them | yes |", "| Hide them | no |")
        self.assertEqual(v.check(done), [])

    def test_approval_line_on_a_spec_that_is_not_approved(self):
        bad = GOOD.replace("**Status**: ready", '**Status**: ready\n**Approved**: 2026-12-20 - Eng lead: "ok then"')
        self.assertIn("E-APPROVED", codes(bad))
        malformed = GOOD.replace("**Status**: ready", "**Status**: approved\n**Approved**: yes")
        self.assertIn("E-APPROVED", codes(malformed))

    def test_ready_allows_a_blocking_question(self):
        self.assertNotIn("E-OPEN", codes(GOOD))


class HookTest(unittest.TestCase):
    def run_hook(self, text, name="spec.md"):
        with tempfile.TemporaryDirectory() as d:
            path = os.path.join(d, name)
            with open(path, "w", encoding="utf-8") as f:
                f.write(text)
            stdin, err = sys.stdin, io.StringIO()
            sys.stdin = io.StringIO(json.dumps({"tool_name": "Edit", "tool_input": {"file_path": path}}))
            try:
                with redirect_stderr(err):
                    return v.run_hook(), err.getvalue()
            finally:
                sys.stdin = stdin

    def test_good_spec(self):
        self.assertEqual(self.run_hook(GOOD)[0], 0)

    def test_broken_ready_spec_is_sent_back(self):
        code, err = self.run_hook(GOOD.replace("**LSH-04**", "**LSH-03**"))
        self.assertEqual(code, 2)
        self.assertIn("E-REQ-DUP", err)

    def test_draft_is_left_alone(self):
        draft = GOOD.replace("**Status**: ready", "**Status**: draft").replace("**LSH-04**", "**LSH-03**")
        self.assertEqual(self.run_hook(draft)[0], 0)

    def test_draft_with_an_approval_is_sent_back(self):
        draft = GOOD.replace("**Status**: ready", '**Status**: draft\n**Approved**: 2026-12-20 - Eng lead: "fine"')
        self.assertEqual(self.run_hook(draft)[0], 2)

    def test_other_files_are_ignored(self):
        self.assertEqual(self.run_hook("not a spec", name="notes.md")[0], 0)
        self.assertEqual(self.run_hook(GOOD.replace(v.MARKER, ""))[0], 0, "a spec.md without the marker is not ours")

    def test_bad_stdin(self):
        stdin = sys.stdin
        sys.stdin = io.StringIO("not json")
        try:
            self.assertEqual(v.run_hook(), 0)
        finally:
            sys.stdin = stdin


if __name__ == "__main__":
    unittest.main()
