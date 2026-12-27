import contextlib
import io
import json
import os
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))

import probe_candidates as P  # noqa: E402


class TestTargets(unittest.TestCase):
    def test_mts_only_paths_are_never_probed(self):
        # mts 는 다른 서버를 부르고 상환·출고 실행 경로가 섞여 있다.
        catalog = {"endpoints": {
            "/api/v1/web": {"status": "candidate", "sources": ["www"]},
            "/api/v1/both": {"status": "candidate", "sources": ["mts", "service"]},
            "/api/v1/legacy": {"status": "candidate"},
            "/api/v1/margin/bff/repayment/cash/execute": {"status": "candidate", "sources": ["mts"]},
        }}
        with tempfile.TemporaryDirectory() as directory:
            path = os.path.join(directory, "catalog.json")
            with open(path, "w", encoding="utf-8") as out:
                json.dump(catalog, out)
            stdout = io.StringIO()
            with mock.patch.object(P, "CATALOG", path), \
                    mock.patch.object(sys, "argv", ["probe_candidates.py", "--dry-run", "--recheck"]), \
                    contextlib.redirect_stdout(stdout):
                P.main()
        self.assertIn("대상 3개", stdout.getvalue())


if __name__ == "__main__":
    unittest.main()
