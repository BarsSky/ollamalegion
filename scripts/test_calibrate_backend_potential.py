#!/usr/bin/env python3
"""Unit tests for calibrate_backend_potential.py (stdlib only)."""
import unittest

import calibrate_backend_potential as cbp


def cluster():
    return {
        "backends": [
            {"id": "strong", "potential": {"known": True, "level": "A", "score": 80.0, "confidence": 1.0}},
            {"id": "weak", "potential": {"known": True, "level": "C", "score": 40.0, "confidence": 1.0}},
            {"id": "unknown", "potential": {"known": False, "level": "", "score": 0, "confidence": 0}},
        ]
    }


def throughput():
    return {
        "samples": [
            {"backendId": "strong", "model": "m1", "context": 8192, "decodeTps": 20.0, "prefillTps": 900.0, "decodeSamples": 3, "prefillSamples": 3},
            {"backendId": "weak", "model": "m1", "context": 8192, "decodeTps": 10.0, "prefillTps": 500.0, "decodeSamples": 2, "prefillSamples": 2},
            {"backendId": "strong", "model": "m1", "context": 32768, "decodeTps": 8.0, "prefillTps": 400.0, "decodeSamples": 1, "prefillSamples": 1},
            {"backendId": "unknown", "model": "m1", "context": 8192, "decodeTps": 99.0, "prefillTps": 999.0, "decodeSamples": 1, "prefillSamples": 1},
        ]
    }


class CalibrationReportTest(unittest.TestCase):
    def test_spearman_known_orders(self):
        self.assertAlmostEqual(cbp.spearman([1, 2, 3], [10, 20, 30]), 1.0)
        self.assertAlmostEqual(cbp.spearman([1, 2, 3], [30, 20, 10]), -1.0)
        self.assertIsNone(cbp.spearman([1, 2], [5, 5]))
        self.assertIsNone(cbp.spearman([1], [1]))

    def test_discordant_pairs(self):
        self.assertEqual(cbp.discordant_pairs([(80, 20), (40, 10)]), 0)
        self.assertEqual(cbp.discordant_pairs([(80, 10), (40, 20)]), 1)
        self.assertIsNone(cbp.discordant_pairs([(80, 20)]))

    def test_build_report_groups_and_correlates(self):
        report = cbp.build_report(cluster(), throughput())
        self.assertEqual(report["backends"], 3)
        self.assertEqual(report["samples"], 4)
        groups = {(g["model"], g["context"]): g for g in report["groups"]}
        g = groups[("m1", 8192)]
        self.assertEqual(g["usableBackends"], 2, "unknown-potential backend must not enter correlation")
        self.assertAlmostEqual(g["spearmanDecode"], 1.0)
        self.assertAlmostEqual(g["spearmanPrefill"], 1.0)
        self.assertEqual(g["decodeDiscordant"], 0)
        self.assertEqual(len(groups[("m1", 32768)]["rows"]), 1)
        self.assertEqual(groups[("m1", 32768)]["usableBackends"], 1)

    def test_min_samples_filters(self):
        report = cbp.build_report(cluster(), throughput(), min_samples=2)
        groups = {(g["model"], g["context"]): g for g in report["groups"]}
        self.assertNotIn(("m1", 32768), groups)
        self.assertIn(("m1", 8192), groups)

    def test_render_no_samples(self):
        text = cbp.render_report(cbp.build_report({}, {}))
        self.assertIn("No throughput samples", text)


if __name__ == "__main__":
    unittest.main()
