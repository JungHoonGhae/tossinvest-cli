import os
import subprocess
import tempfile
import textwrap
import unittest
from pathlib import Path


ROOT = Path(__file__).resolve().parents[2]
RELEASE_WORKFLOW = ROOT / ".github" / "workflows" / "release.yml"
ENDPOINT_SYMBOL = "internal/telemetry.Endpoint"


def build_step_script() -> str:
    source = RELEASE_WORKFLOW.read_text(encoding="utf-8")
    step = source.split("      - name: Build\n", 1)[1].split("\n      - name:", 1)[0]
    script = textwrap.dedent(step.split("        run: |\n", 1)[1])
    return script.replace("${{ matrix.asset }}", "asset").replace("${{ matrix.goos }}", "linux")


class ReleaseTelemetryTests(unittest.TestCase):
    """Runs the release build step with a stub `go` that prints its arguments."""

    def run_build(self, endpoint: str) -> subprocess.CompletedProcess:
        with tempfile.TemporaryDirectory() as directory:
            stub = Path(directory, "go")
            stub.write_text('#!/bin/sh\nprintf "%s\\n" "$@"\n', encoding="utf-8")
            stub.chmod(0o755)
            return subprocess.run(
                ["bash", "-e", "-o", "pipefail", "-c", build_step_script()],
                cwd=directory, capture_output=True, text=True, timeout=30,
                env={
                    "PATH": f"{directory}{os.pathsep}{os.environ['PATH']}",
                    "GITHUB_REF_NAME": "v1.2.3", "GITHUB_SHA": "0123456789",
                    "TELEMETRY_ENDPOINT": endpoint,
                },
            )

    def test_without_the_variable_the_build_has_no_collector(self):
        result = self.run_build("")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("version.Version=1.2.3", result.stdout)
        self.assertNotIn(ENDPOINT_SYMBOL, result.stdout)

    def test_with_the_variable_the_address_is_built_in(self):
        endpoint = "https://collector.example/api/telemetry"
        result = self.run_build(endpoint)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"{ENDPOINT_SYMBOL}={endpoint}\n", result.stdout)

    def test_unusable_addresses_stop_the_release(self):
        for endpoint in (
            "http://collector.example/api/telemetry",
            "https://user:pw@collector.example/x",
            "https://collector.example/x -X main.other=1",
            "https://collector.example/x?token=1",
        ):
            with self.subTest(endpoint=endpoint):
                self.assertNotEqual(self.run_build(endpoint).returncode, 0)

    def test_the_address_comes_only_from_the_repository_variable(self):
        source = RELEASE_WORKFLOW.read_text(encoding="utf-8")
        self.assertIn("TELEMETRY_ENDPOINT: ${{ vars.TELEMETRY_ENDPOINT }}", source)


if __name__ == "__main__":
    unittest.main()
