import importlib.util
import json
import subprocess
import unittest
from pathlib import Path
from unittest import mock


ROOT = Path(__file__).resolve().parents[2]
SPEC = importlib.util.spec_from_file_location(
    "update_stats", ROOT / "tools" / "update_stats.py"
)
MODULE = importlib.util.module_from_spec(SPEC)
assert SPEC.loader is not None
SPEC.loader.exec_module(MODULE)


class TestUpdateStats(unittest.TestCase):
    def test_parse_star_history_dates_expands_and_sorts_newest_first_weeks(self):
        # Weeks are returned newest-first by /stargazers/history.
        # 2026-03-15 (Sunday) = 1773532800, 2026-03-08 (Sunday) = 1772928000
        weeks = [
            {"week": 1773532800, "total": 3, "days": [0, 0, 1, 0, 2, 0, 0]},
            {"week": 1772928000, "total": 0, "days": [0, 0, 0, 0, 0, 0, 0]},
            {"week": 1772928000 - 7 * 86400, "total": 1, "days": [0, 0, 0, 0, 0, 1, 0]},
        ]
        self.assertEqual(
            MODULE.parse_star_history_dates(weeks),
            [
                "2026-03-06",
                "2026-03-17",
                "2026-03-19",
                "2026-03-19",
            ],
        )

    def test_fetch_star_dates_paginates_partial_and_empty_termination(self):
        # Case 1: full 30-item page followed by partial 1-item page.
        page1 = [{"week": 1773532800 + i * 7 * 86400, "total": 1, "days": [1, 0, 0, 0, 0, 0, 0]} for i in range(30)]
        page2 = [{"week": 1772928000, "total": 2, "days": [0, 2, 0, 0, 0, 0, 0]}]

        calls = []

        def fake_gh_json(args):
            calls.append(args)
            return page1 if len(calls) == 1 else page2

        with mock.patch.object(MODULE, "_gh_json", side_effect=fake_gh_json):
            dates = MODULE.fetch_star_dates()

        self.assertEqual(len(dates), 32)
        self.assertEqual(len(calls), 2)
        for idx, call in enumerate(calls, start=1):
            self.assertIn("Accept: application/vnd.github+json", call)
            self.assertIn("X-GitHub-Api-Version: 2026-03-10", call)
            self.assertIn(f"repos/{MODULE.REPO}/stargazers/history?per_page=30&page={idx}", call)

        # Case 2: exact 30-item page followed by empty page [].
        calls.clear()

        def fake_gh_json_empty(args):
            calls.append(args)
            return page1 if len(calls) == 1 else []

        with mock.patch.object(MODULE, "_gh_json", side_effect=fake_gh_json_empty):
            dates = MODULE.fetch_star_dates()

        self.assertEqual(len(dates), 30)
        self.assertEqual(len(calls), 2)

    def test_fetch_download_total_sums_slurped_pages(self):
        slurped = [
            [
                {"assets": [{"download_count": 10}, {"download_count": 5}]},
                {"assets": [{"download_count": 20}]},
            ],
            [
                {"assets": [{"download_count": 7}]},
            ],
        ]
        with mock.patch.object(MODULE, "_gh_json", return_value=slurped) as mocked:
            total = MODULE.fetch_download_total()

        self.assertEqual(total, 42)
        mocked.assert_called_once_with(
            ["api", "--paginate", "--slurp", f"repos/{MODULE.REPO}/releases?per_page=100"]
        )

    def test_gh_json_retries_then_succeeds(self):
        fail = subprocess.CompletedProcess(["gh"], 1, stdout="", stderr="rate limit")
        ok = subprocess.CompletedProcess(["gh"], 0, stdout=json.dumps({"ok": True}), stderr="")
        with mock.patch.object(MODULE.subprocess, "run", side_effect=[fail, ok]) as run_mock:
            result = MODULE._gh_json(["api", "repos/o/r"], retries=2, backoff=0)
        self.assertEqual(result, {"ok": True})
        self.assertEqual(run_mock.call_count, 2)

    def test_gh_json_raises_runtime_error_with_stderr_or_stdout(self):
        fail_stderr = subprocess.CompletedProcess(
            ["gh"], 1, stdout="", stderr="Resource not accessible by integration"
        )
        with mock.patch.object(MODULE.subprocess, "run", return_value=fail_stderr):
            with self.assertRaises(RuntimeError) as ctx:
                MODULE._gh_json(["api", "graphql", "-f", "query=..."], retries=2, backoff=0)
        self.assertIn("exit 1", str(ctx.exception))
        self.assertIn("Resource not accessible by integration", str(ctx.exception))

        fail_stdout = subprocess.CompletedProcess(
            ["gh"], 1, stdout='{"message":"Forbidden"}', stderr=""
        )
        with mock.patch.object(MODULE.subprocess, "run", return_value=fail_stdout):
            with self.assertRaises(RuntimeError) as ctx:
                MODULE._gh_json(["api", "repos/o/r"], retries=1, backoff=0)
        self.assertIn("Forbidden", str(ctx.exception))


if __name__ == "__main__":
    unittest.main()
