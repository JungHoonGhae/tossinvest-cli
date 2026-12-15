"""Offline tests for tools/evidence_bundle.py determinism, sealing, and tamper detection."""

import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))

import evidence_bundle as E  # noqa: E402


class TestEvidenceBundle(unittest.TestCase):
    def sample_manifest(self, artifacts=None):
        if artifacts is None:
            artifacts = [
                {
                    "role": "chunk",
                    "base": "www",
                    "path": "/assets/v3/_next/static/chunks/b.js",
                    "sha256": E.sha256_text("chunk-b"),
                    "bytes": 7,
                },
                {
                    "role": "chunk",
                    "base": "www",
                    "path": "/assets/v3/_next/static/chunks/a.js",
                    "sha256": E.sha256_text("chunk-a"),
                    "bytes": 7,
                },
            ]
        corpus = E.compute_corpus_sha256(
            (E.artifact_corpus_key(a), a["sha256"]) for a in artifacts
        )
        evidence_id = E.make_evidence_id("wts", "2026-12-16", corpus)
        return E.build_manifest(
            evidence_id=evidence_id,
            collector="tools/wts_endpoints.py",
            captured_at="2026-12-16",
            artifacts=artifacts,
            observations={"bundle_endpoint_count": 2},
            derived={"added_count": 1},
            limitations={"routes_404_count": 0},
            corpus_sha256=corpus,
        )

    def test_corpus_and_manifest_bytes_are_order_and_seed_independent(self):
        a = {
            "role": "chunk",
            "base": "www",
            "path": "/a.js",
            "sha256": E.sha256_text("aaa"),
            "bytes": 3,
        }
        b = {
            "role": "chunk",
            "base": "service",
            "path": "/b.js",
            "sha256": E.sha256_text("bbb"),
            "bytes": 3,
        }
        m1 = self.sample_manifest([a, b])
        m2 = self.sample_manifest([b, a])
        self.assertEqual(m1["corpus_sha256"], m2["corpus_sha256"])
        self.assertEqual(m1["evidence_id"], m2["evidence_id"])
        self.assertEqual(E.canonical_json_bytes(m1), E.canonical_json_bytes(m2))

    def test_write_and_verify_detects_single_byte_tamper(self):
        with tempfile.TemporaryDirectory() as tmp:
            bundle_dir = Path(tmp) / "run-1"
            manifest = self.sample_manifest()
            E.write_bundle(
                bundle_dir,
                manifest,
                {
                    "observations.json": {"paths": ["/api/v1/demo"]},
                    "limitations.json": {"routes_404": ["/missing"]},
                },
            )
            ok, errors = E.verify_manifest(bundle_dir)
            self.assertTrue(ok, errors)
            self.assertEqual(errors, [])

            # Single-byte tamper in observations.json must fail verification.
            obs_path = bundle_dir / "observations.json"
            raw = bytearray(obs_path.read_bytes())
            raw[-2] = ord("X") if raw[-2] != ord("X") else ord("Y")
            obs_path.write_bytes(bytes(raw))

            ok, errors = E.verify_manifest(bundle_dir)
            self.assertFalse(ok)
            self.assertTrue(any("observations.json" in err and "sha256" in err for err in errors))

    def test_verify_detects_manifest_corpus_tamper(self):
        with tempfile.TemporaryDirectory() as tmp:
            bundle_dir = Path(tmp) / "run-2"
            manifest = self.sample_manifest()
            manifest_path = E.write_bundle(
                bundle_dir, manifest, {"observations.json": {"paths": []}}
            )
            data = json.loads(manifest_path.read_text(encoding="utf-8"))
            data["corpus_sha256"] = "0" * 64
            manifest_path.write_text(json.dumps(data), encoding="utf-8")

            ok, errors = E.verify_manifest(bundle_dir)
            self.assertFalse(ok)
            self.assertTrue(any("corpus_sha256 mismatch" in err for err in errors))

    def test_validate_evidence_dir_blocks_tracked_repo_and_symlink_escape(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = (Path(tmp) / "repo").resolve()
            (repo / "docs").mkdir(parents=True)
            (repo / ".artifacts").mkdir(parents=True)
            (repo / ".analysis").mkdir(parents=True)
            (repo / ".artifacts" / "escape").symlink_to(repo / "docs", target_is_directory=True)

            # Allowed gitignored subdirectories inside repo
            self.assertEqual(
                E.validate_evidence_dir(repo / ".artifacts" / "wts" / "run1", repo_root=repo),
                (repo / ".artifacts" / "wts" / "run1").resolve(),
            )
            self.assertEqual(
                E.validate_evidence_dir(repo / ".analysis" / "run1", repo_root=repo),
                (repo / ".analysis" / "run1").resolve(),
            )

            # Disallowed tracked directories and symlink escapes
            for bad in (
                repo,
                repo / "docs" / "ev",
                repo / ".artifacts",
                repo / ".artifacts" / "escape" / "ev",
                repo / ".artifacts" / ".." / "docs" / "ev",
            ):
                with self.subTest(bad=bad):
                    with self.assertRaises(ValueError):
                        E.validate_evidence_dir(bad, repo_root=repo)

    def test_cli_verify_json_exit_codes(self):
        script = Path(__file__).resolve().parents[1] / "evidence_bundle.py"
        with tempfile.TemporaryDirectory() as tmp:
            bundle_dir = Path(tmp) / "cli-run"
            E.write_bundle(bundle_dir, self.sample_manifest(), {"observations.json": {"ok": True}})
            proc = subprocess.run(
                [sys.executable, str(script), "verify", str(bundle_dir), "--json"],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertTrue(json.loads(proc.stdout)["ok"])

            (bundle_dir / "observations.json").write_text("tampered", encoding="utf-8")
            proc_bad = subprocess.run(
                [sys.executable, str(script), "verify", str(bundle_dir), "--json"],
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc_bad.returncode, 1)
            self.assertFalse(json.loads(proc_bad.stdout)["ok"])

    def test_cross_process_hash_seed_determinism(self):
        script = """
import json, sys, tempfile
from pathlib import Path
sys.path.insert(0, sys.argv[1])
import evidence_bundle as E
with tempfile.TemporaryDirectory() as tmp:
    out = Path(tmp) / "b"
    arts = [
        {"role": "chunk", "base": "www", "path": "/z.js", "sha256": E.sha256_text("z"), "bytes": 1},
        {"role": "chunk", "base": "service", "path": "/a.js", "sha256": E.sha256_text("a"), "bytes": 1},
    ]
    corpus = E.compute_corpus_sha256((E.artifact_corpus_key(x), x["sha256"]) for x in arts)
    m = E.build_manifest(
        evidence_id=E.make_evidence_id("wts", "2026-12-16", corpus),
        collector="tools/wts_endpoints.py",
        captured_at="2026-12-16",
        artifacts=arts,
        observations={"n": 2},
        derived={"d": 0},
        limitations={"l": 1},
        corpus_sha256=corpus,
    )
    mp = E.write_bundle(out, m, {"observations.json": {"b": 2, "a": 1}, "limitations.json": {"x": []}})
    sys.stdout.write(mp.read_text(encoding="utf-8"))
"""
        tools_dir = str(Path(__file__).resolve().parents[1])
        out0 = subprocess.check_output(
            [sys.executable, "-c", script, tools_dir],
            env={**os.environ, "PYTHONHASHSEED": "0"},
            text=True,
        )
        out1 = subprocess.check_output(
            [sys.executable, "-c", script, tools_dir],
            env={**os.environ, "PYTHONHASHSEED": "1"},
            text=True,
        )
        self.assertEqual(out0, out1)


if __name__ == "__main__":
    unittest.main()
