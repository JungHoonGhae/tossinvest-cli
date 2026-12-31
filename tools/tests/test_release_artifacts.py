import hashlib
import os
import re
import subprocess
import tempfile
import textwrap
import unittest
from pathlib import Path


ROOT = Path(__file__).resolve().parents[2]
SOURCE = (ROOT / ".github" / "workflows" / "release.yml").read_text(encoding="utf-8")
TAG, SHA = "v1.2.3", "0123456789abcdef0123456789abcdef01234567"
ASSETS = re.findall(r"^ +asset: (\S+)$", SOURCE, re.M)


def job(name: str) -> str:
    return re.split(r"\n  (?=[a-z-]+:\n)", SOURCE.split(f"\n  {name}:\n", 1)[1])[0]


def step(job_name: str, name: str) -> str:
    parts = job(job_name).split(f"      - name: {name}\n", 1)
    return parts[1].split("\n      - name:", 1)[0] if len(parts) == 2 else ""


def script(step_source: str) -> str:
    command = step_source.split("        run: ", 1)[1]
    return textwrap.dedent(command.split("|\n", 1)[1]) if command.startswith("|\n") else command


def option(step_source: str, key: str) -> str:
    found = re.search(rf"^          {key}: (.+)$", step_source, re.M)
    return found.group(1) if found else ""


def archive_name(asset: str) -> str:
    return asset + (".zip" if "windows" in asset else ".tar.gz")


def bash(source: str, cwd: Path, **env: str) -> subprocess.CompletedProcess:
    return subprocess.run(
        ["bash", "-e", "-o", "pipefail", "-c", source],
        cwd=cwd, capture_output=True, text=True, timeout=30,
        env={"PATH": os.environ["PATH"], "GITHUB_REF_NAME": TAG, "GITHUB_SHA": SHA, **env},
    )


class ReleaseArtifactTests(unittest.TestCase):
    """Runs the real package and select steps around a model of the artifact store.

    The store follows the artifact actions: names may repeat within a run, a
    download keeps only the highest ID per name, and IDs do not follow time.
    """

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.store = []

    def upload(self, asset: str, attempt: int, artifact_id: int, tag: str = TAG, sha: str = SHA) -> dict:
        work = Path(tempfile.mkdtemp(dir=self.root))
        goos = asset.split("-")[1]
        helper = work / "dist" / asset / "auth-helper"
        helper.mkdir(parents=True)
        binary = "tossctl.exe" if goos == "windows" else "tossctl"
        (helper.parent / binary).write_text(f"{asset} attempt {attempt}", encoding="utf-8")
        package = script(step("build", "Package artifact"))
        package = package.replace("${{ matrix.asset }}", asset).replace("${{ matrix.goos }}", goos)
        result = bash(package, work, GITHUB_REF_NAME=tag, GITHUB_SHA=sha)
        self.assertEqual(result.returncode, 0, result.stderr)

        upload = step("build", "Upload artifact")
        name = option(upload, "name").replace("${{ matrix.asset }}", asset)
        name = name.replace("${{ github.run_attempt }}", str(attempt))
        paths = re.findall(r"^            (dist/\S*\$\{\{ matrix\.asset \}\}\S*)$", upload, re.M)
        files = {}
        for path in paths:
            file = work / path.replace("${{ matrix.asset }}", asset)
            if file.exists():
                files[file.name] = file.read_bytes()
        artifact = {"id": artifact_id, "name": name, "files": files}
        self.store.append(artifact)
        return artifact

    def select(self) -> tuple:
        """Download, then select when the workflow has that step; returns (result, dist)."""
        work = Path(tempfile.mkdtemp(dir=self.root))
        download = step("release", "Download artifacts")
        target = work / option(download, "path")
        latest = {}
        for artifact in sorted(self.store, key=lambda a: a["id"]):
            latest[artifact["name"]] = artifact
        for artifact in latest.values():
            merged = option(download, "merge-multiple") == "true"
            directory = target if merged else target / artifact["name"]
            directory.mkdir(parents=True, exist_ok=True)
            for name, content in artifact["files"].items():
                (directory / name).write_bytes(content)
        select = step("release", "Select release files")
        result = bash(script(select) if select else "true", work)
        dist = work / "dist"
        files = {p.name: p.read_bytes() for p in dist.iterdir()} if dist.is_dir() else {}
        return result, files

    def assert_published(self, chosen: dict):
        """chosen: asset -> the uploaded artifact whose files must be the ones published."""
        result, dist = self.select()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        wanted = {}
        for asset, artifact in chosen.items():
            for name in (archive_name(asset), archive_name(asset) + ".sha256"):
                wanted[name] = artifact["files"][name]
        self.assertEqual(sorted(dist), sorted(wanted))
        for name, content in wanted.items():
            self.assertTrue(dist[name] == content, f"{name} came from another attempt")

    def assert_refused(self, message: str):
        result, _ = self.select()
        self.assertNotEqual(result.returncode, 0, "the release would have been published")
        self.assertIn(message, result.stdout + result.stderr)

    def first_attempt(self) -> dict:
        return {a: self.upload(a, 1, 200 + i) for i, a in enumerate(ASSETS)}

    def test_first_attempt_publishes_every_file(self):
        self.assert_published(self.first_attempt())

    def test_full_rerun_publishes_only_the_new_files(self):
        self.first_attempt()
        # Lower IDs than the first attempt, as seen on a real rerun.
        self.assert_published({a: self.upload(a, 2, 100 + i) for i, a in enumerate(ASSETS)})

    def test_failed_only_rerun_keeps_the_builds_that_succeeded(self):
        chosen = {a: self.upload(a, 1, 200 + i) for i, a in enumerate(ASSETS[1:])}
        chosen[ASSETS[0]] = self.upload(ASSETS[0], 2, 100)
        self.assert_published(chosen)

    def test_attempts_are_compared_as_numbers(self):
        for attempt in (1, 2, 9):
            for asset in ASSETS:
                self.upload(asset, attempt, 100 * attempt + len(self.store))
        self.assert_published({a: self.upload(a, 10, i + 1) for i, a in enumerate(ASSETS)})

    def test_a_missing_build_stops_the_release(self):
        for i, asset in enumerate(ASSETS[1:]):
            self.upload(asset, 1, 200 + i)
        self.assert_refused(ASSETS[0])

    def test_any_missing_file_stops_the_release(self):
        for name in list(self.first_attempt()[ASSETS[0]]["files"]):
            with self.subTest(file=name):
                self.store = []
                del self.first_attempt()[ASSETS[0]]["files"][name]
                self.assert_refused(name)

    def test_another_commit_or_version_stops_the_release(self):
        for other in ({"sha": "f" * 40}, {"tag": "v1.2.2"}):
            with self.subTest(**other):
                self.store = []
                self.first_attempt()
                self.upload(ASSETS[0], 2, 999, **other)
                self.assert_refused(ASSETS[0])

    def test_an_archive_that_does_not_match_its_checksum_stops_the_release(self):
        artifact = self.first_attempt()[ASSETS[0]]
        artifact["files"][archive_name(ASSETS[0])] += b"x"
        self.assert_refused(ASSETS[0])

    def test_checksum_files_keep_the_published_format(self):
        for asset, artifact in self.first_attempt().items():
            archive = archive_name(asset)
            digest = hashlib.sha256(artifact["files"][archive]).hexdigest()
            self.assertEqual(artifact["files"][archive + ".sha256"].decode(), f"{digest}  {archive}\n")

    def test_the_homebrew_formula_uses_the_published_checksums(self):
        # An unfinished rerun can leave newer, never published builds behind.
        tap = job("update-homebrew-tap")
        self.assertNotIn("download-artifact", tap)
        stub = self.root / "gh"
        stub.write_text(
            '#!/bin/bash\nset -e\n[ "$1 $2 $3" = "release download v1.2.3" ]\n'
            'while [ "$1" != --dir ]; do shift; done\nmkdir -p "$2"\n'
            'for a in darwin-arm64 darwin-amd64 linux-arm64 linux-amd64; do\n'
            '  [ "$a" = "$MISSING" ] || echo "sum-$a  tossctl-$a.tar.gz" > "$2/tossctl-$a.tar.gz.sha256"\ndone\n',
            encoding="utf-8",
        )
        stub.chmod(0o755)
        steps = [step("update-homebrew-tap", n) for n in ("Download published checksums", "Compute metadata")]
        for missing in ("", "linux-arm64"):
            with self.subTest(missing=missing):
                work = Path(tempfile.mkdtemp(dir=self.root))
                output = work / "output"
                result = bash(
                    "\n".join(map(script, steps)), work, MISSING=missing, TAG=TAG, GH_REPO="owner/repo",
                    GITHUB_OUTPUT=str(output), PATH=f"{self.root}{os.pathsep}{os.environ['PATH']}",
                )
                if missing:
                    self.assertNotEqual(result.returncode, 0)
                    continue
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(output.read_text(encoding="utf-8").splitlines(), [
                    "version=1.2.3", "arm_sha=sum-darwin-arm64", "x86_sha=sum-darwin-amd64",
                    "linux_arm_sha=sum-linux-arm64", "linux_x86_sha=sum-linux-amd64",
                ])

    def test_every_list_of_assets_matches_the_build_matrix(self):
        archives = sorted(map(archive_name, ASSETS))
        self.assertEqual(len(archives), 5)
        for source in (step("release", "Select release files"), job("verify-live")):
            self.assertEqual(sorted(set(re.findall(r"tossctl-\w+-\w+\.(?:tar\.gz|zip)", source))), archives)


if __name__ == "__main__":
    unittest.main()
