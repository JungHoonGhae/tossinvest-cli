import importlib.util
import json
import subprocess
import unittest
from datetime import datetime, timedelta, timezone
from pathlib import Path
from unittest import mock


ROOT = Path(__file__).resolve().parents[2]
SPEC = importlib.util.spec_from_file_location(
    "gen_star_history", ROOT / "tools" / "gen_star_history.py"
)
MODULE = importlib.util.module_from_spec(SPEC)
assert SPEC.loader is not None
SPEC.loader.exec_module(MODULE)


class TestStarHistory(unittest.TestCase):
    def test_versioned_asset_name_avoids_stale_readme_cache(self):
        self.assertEqual("star-history-v2", MODULE.OUT_BASENAME)

    def test_chart_matches_readme_visual_contract(self):
        start = datetime(2026, 1, 1, tzinfo=timezone.utc)
        timestamps = [start + timedelta(days=i) for i in range(125)]

        chart = MODULE.build(timestamps, "dark")

        self.assertIn('height="533.333"', chart)
        self.assertIn("#0d1117", chart)
        self.assertIn("#ff6b6b", chart)
        self.assertIn('baseFrequency=".05"', chart)
        self.assertIn('scale="5"', chart)
        self.assertIn(" C ", chart)
        self.assertIn("GitHub Stars", chart)
        self.assertIn("Star History", chart)
        self.assertIn('>t</text>', chart)
        self.assertIn(MODULE.REPO, chart)
        self.assertNotIn("<polygon", chart)

    def test_chart_has_light_theme_background(self):
        start = datetime(2026, 1, 1, tzinfo=timezone.utc)
        chart = MODULE.build([start, start + timedelta(days=1)], "light")

        self.assertIn('fill="#ffffff"', chart)
        self.assertIn("#24292f", chart)

    def test_expand_star_history_builds_sorted_utc_timestamps(self):
        # 2026-03-15 (Sunday) = 1773532800, 2026-03-08 (Sunday) = 1772928000
        weeks = [
            {"week": 1773532800, "total": 3, "days": [1, 0, 2, 0, 0, 0, 0]},
            {"week": 1772928000, "total": 1, "days": [0, 0, 0, 0, 1, 0, 0]},
        ]
        ts = MODULE.expand_star_history(weeks)

        self.assertEqual(len(ts), 4)
        self.assertEqual(ts, sorted(ts))
        self.assertTrue(all(t.tzinfo == timezone.utc for t in ts))
        self.assertEqual(ts[0].date().isoformat(), "2026-03-12")
        self.assertEqual(ts[-1].date().isoformat(), "2026-03-17")
        self.assertIn("<svg", MODULE.build(ts, "dark"))
        self.assertIn("<svg", MODULE.build(ts, "light"))

    def test_fetch_timestamps_paginates_star_history_and_handles_failure(self):
        page1 = [
            {"week": 1773532800 + i * 7 * 86400, "total": 1, "days": [1, 0, 0, 0, 0, 0, 0]}
            for i in range(30)
        ]
        page2 = [{"week": 1772928000, "total": 1, "days": [0, 0, 0, 0, 1, 0, 0]}]
        calls = []

        def fake_run(cmd, **_kwargs):
            calls.append(cmd)
            payload = page1 if len(calls) == 1 else page2
            return subprocess.CompletedProcess(cmd, 0, stdout=json.dumps(payload), stderr="")

        with mock.patch.dict(MODULE.os.environ, {"STARS_FILE": ""}, clear=False):
            with mock.patch.object(MODULE.subprocess, "run", side_effect=fake_run):
                ts = MODULE.fetch_timestamps()

        self.assertEqual(len(ts), 31)
        self.assertEqual(len(calls), 2)
        self.assertIn("Accept: application/vnd.github+json", calls[0])
        self.assertIn("X-GitHub-Api-Version: 2026-03-10", calls[0])
        self.assertIn(f"repos/{MODULE.REPO}/stargazers/history?per_page=30&page=1", calls[0])
        self.assertIn(f"repos/{MODULE.REPO}/stargazers/history?per_page=30&page=2", calls[1])

        fail = subprocess.CompletedProcess(["gh"], 1, stdout="", stderr="rate limit")
        with mock.patch.dict(MODULE.os.environ, {"STARS_FILE": ""}, clear=False):
            with mock.patch.object(MODULE.subprocess, "run", return_value=fail):
                with mock.patch.object(MODULE.time, "sleep"):
                    self.assertEqual(MODULE.fetch_timestamps(), [])


if __name__ == "__main__":
    unittest.main()
