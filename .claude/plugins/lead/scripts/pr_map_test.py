#!/usr/bin/env python3
"""Tests for pr_map.py. Run: python3 scripts/pr_map_test.py"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import pr_map as m  # noqa: E402


class ClassifyTest(unittest.TestCase):
    def test_buckets(self):
        cases = {
            "common/proto/transport.proto": ("risk", "Wire contract"),
            "common/proto/agent/packets.go": ("risk", "Wire contract"),
            "common/proto/transport.pb.go": ("skim", None),
            "gateway/broker/headers.go": ("risk", "Agent capability"),
            "sidecar/daemon/analyzer.go": ("risk", "Sidecar config"),
            "sidecar/daemon/analyzer_test.go": ("tests", None),
            "gateway/migrations/000160_x.up.sql": ("risk", "Migration"),
            "gateway/api/server.go": ("risk", "Auth and routes"),
            "gateway/api/apiroutes/auth.go": ("risk", "Auth and routes"),
            "gateway/api/connections/connection_mcp_oauth.go": ("risk", "Auth and routes"),
            "gateway/api/connections/connections.go": ("logic", None),
            "common/featureflag/featureflag.go": ("risk", "Feature flag"),
            "gateway/analytics/events.go": ("risk", "Analytics event"),
            "gateway/appconfig/appconfig.go": ("risk", "Env and deploy"),
            "deploy/helm-chart/chart/gateway/values.yaml": ("risk", "Env and deploy"),
            ".env.sample": ("risk", "Env and deploy"),
            "gateway/go.mod": ("risk", "Dependency pin"),
            "gateway/go.sum": ("skim", None),
            "journeys/sidecar-default-guardrails.md": ("risk", "Journey"),
            ".claude/settings.json": ("risk", "Team config"),
            "gateway/CLAUDE.md": ("risk", "Team config"),
            "gateway/api/openapi/autogen/docs.go": ("skim", None),
            "webapp_v2/package-lock.json": ("skim", None),
            "gateway/rdp/parser/rdp_parser.wasm": ("skim", None),
            "webapp_v2/src/pages/Sessions.tsx": ("logic", None),
            "webapp_v2/src/pages/Sessions.test.tsx": ("tests", None),
            "sidecar/README.md": ("docs", None),
        }
        for path, want in cases.items():
            self.assertEqual(m.classify(path), want, path)

    def test_module(self):
        self.assertEqual(m.module("gateway/api/server.go"), "gateway/api")
        self.assertEqual(m.module("sidecar/inspect/codec.go"), "sidecar/inspect")
        self.assertEqual(m.module("tunnel/main.go"), "tunnel")
        self.assertEqual(m.module("Makefile"), "(root)")


class RenderTest(unittest.TestCase):
    def test_numstat_and_render(self):
        files = m.parse_numstat(
            "120\t30\tgateway/api/server.go\n"
            "-\t-\tgateway/rdp/parser/rdp_parser.wasm\n"
            "400\t10\tgateway/services/sessions.go\n"
            "200\t0\tgateway/services/sessions_test.go\n"
            "900\t900\tgateway/api/openapi/autogen/docs.go\n"
        )
        self.assertEqual(files[1], ("gateway/rdp/parser/rdp_parser.wasm", 0, 0))
        out = m.render(files)
        self.assertIn("Read: 560 lines (needs judgment 150, logic 410)", out)
        self.assertIn("Tests: 200. Skim: 1800.", out)
        self.assertIn("| Auth and routes |", out)
        self.assertIn("**gateway/services** (410 lines)", out)
        self.assertNotIn("### Split?", out)

    def test_split_hint(self):
        files = [("gateway/services/a.go", 400, 0), ("sidecar/inspect/b.go", 300, 0),
                 ("client/cmd/c.go", 200, 0), ("agent/controller/d.go", 100, 0)]
        self.assertIn("### Split?", m.render(files))

    def test_no_risk(self):
        self.assertIn("No file in a risk area.", m.render([("tunnel/main.go", 5, 1)]))


if __name__ == "__main__":
    unittest.main()
