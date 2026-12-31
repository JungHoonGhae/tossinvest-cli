import re
import unittest
from pathlib import Path


ROOT = Path(__file__).resolve().parents[2]
CI_WORKFLOW = ROOT / ".github" / "workflows" / "ci.yml"


class CIWorkflowTests(unittest.TestCase):
    def test_dependency_audit_tolerates_registry_outages(self):
        source = CI_WORKFLOW.read_text(encoding="utf-8")
        self.assertIn(
            "pnpm audit --audit-level high --ignore-registry-errors",
            source,
            "registry outages must not hide the later dependency-review result",
        )
        self.assertIn('npm_config_fetch_retries: "1"', source)
        self.assertIn('npm_config_fetch_timeout: "10000"', source)

    def test_artifact_smoke_compares_this_attempts_upload(self):
        # A re-run keeps the artifacts of earlier attempts, and looking one up by
        # name can return an older binary whose build date differs.
        source = CI_WORKFLOW.read_text(encoding="utf-8")
        names = re.findall(r"^ +name: (release-format-smoke.*)$", source, re.MULTILINE)
        self.assertEqual(names, ["release-format-smoke-${{ github.run_attempt }}"] * 2)
        self.assertIn('cmp bin/tossctl "$ARTIFACT_DIR/bin/tossctl"', source)
        self.assertIn('cmp schemas/config.schema.json "$ARTIFACT_DIR/schemas/config.schema.json"', source)


if __name__ == "__main__":
    unittest.main()
