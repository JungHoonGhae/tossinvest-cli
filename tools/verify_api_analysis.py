#!/usr/bin/env python3
"""Independent deterministic verifier for automated API change analysis reports.

Runs after the LLM analyzer and before any git commit, PR auto-merge, or
auto-dev issue creation. Enforces structural floors, repository grounding,
secret/injection hygiene, and human-review escalation rules.

Exit code 0 = report verified; exit code 1 = verification failed (fail closed).
stdlib only.
"""

from __future__ import annotations

import argparse
import importlib.util
import json
import os
from pathlib import Path
import re
import sys
from typing import Any
from urllib.parse import urlparse

try:
    import spec_quarantine as _quarantine
except ImportError:
    _q_path = os.path.join(os.path.dirname(os.path.abspath(__file__)), "spec_quarantine.py")
    _q_spec = importlib.util.spec_from_file_location("spec_quarantine", _q_path)
    _quarantine = importlib.util.module_from_spec(_q_spec)
    _q_spec.loader.exec_module(_quarantine)

CLASSIFICATION_RANK = {
    "no-op": 0,
    "feature-candidate": 1,
    "breaking-risk": 2,
}

CLASSIFICATION_RE = re.compile(
    r"(?im)^[*_ ]*Classification[*_ ]*:[*_ ]*(no-op|feature-candidate|breaking-risk)\b"
)
BREAKING_QUOTE_RE = re.compile(r"(?im)^>\s*breaking-risk\s*$")

# Repository paths cited in analysis prose or backticks (with optional :line or #Lline suffix).
REPO_PATH_RE = re.compile(
    r"(?<![A-Za-z0-9_./:-])"
    r"((?:internal|cmd|tools|docs|schemas|skills)/[A-Za-z0-9_./-]+)"
    r"(?:(?::\d+(?:-\d+)?)|(?:#L\d+(?:-L?\d+)?))?"
)

# Pattern rules detect credential-like shapes in reports; only static rule IDs
# (never matched text) are returned so logs cannot echo sensitive values.
PROHIBITED_PATTERNS: tuple[tuple[str, re.Pattern[str]], ...] = (
    ("rule_toss_live", re.compile(r"tssk_live_[A-Za-z0-9]{6,}")),
    ("rule_github_classic", re.compile(r"gh[opsu]_[A-Za-z0-9]{20,}")),
    ("rule_github_pat", re.compile(r"github_pat_[A-Za-z0-9_]{20,}")),
    ("rule_anthropic", re.compile(r"sk-ant-[A-Za-z0-9_-]{10,}")),
    ("rule_openai_like", re.compile(r"\bsk-[A-Za-z0-9]{20,}\b")),
    ("rule_aws_access", re.compile(r"AKIA[0-9A-Z]{16}")),
    ("rule_slack", re.compile(r"xox[abprs]-[A-Za-z0-9-]{10,}")),
    ("rule_google_api", re.compile(r"AIza[0-9A-Za-z_-]{35}")),
    ("rule_discord_webhook", re.compile(r"https?://(?:discord\.com|discordapp\.com)/api/webhooks/\d+/[^\s)]+")),
    ("rule_pem_block", re.compile(r"-----BEGIN [A-Z ]*PRIVATE KEY-----")),
    ("rule_jwt_shape", re.compile(r"\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b")),
    ("rule_bearer_header", re.compile(r"\bBearer\s+[A-Za-z0-9._~+/-]{20,}\b")),
)

URL_RE = re.compile(r"https?://[^\s<>)\]`\"']+")

ALLOWED_EXACT_HOSTS = {
    "openapi.tossinvest.com",
    "developers.tossinvest.com",
    "www.tossinvest.com",
    "service.tossinvest.com",
    "wts-api.tossinvest.com",
    "wts-info-api.tossinvest.com",
    "wts-cert-api.tossinvest.com",
    "docs.tossinvest.com",
    "example.com",
    "example.invalid",
}


def extract_classification(report_text: str) -> str:
    match = CLASSIFICATION_RE.search(report_text)
    if not match:
        return ""
    value = match.group(1).lower()
    if BREAKING_QUOTE_RE.search(report_text):
        return "breaking-risk"
    return value


def extract_repo_paths(report_text: str) -> list[str]:
    paths: set[str] = set()
    for match in REPO_PATH_RE.finditer(report_text):
        raw = match.group(1).rstrip(".,;:)")
        if not raw or any(tok in raw for tok in ("*", "<", ">", "{", "}", "...")):
            continue
        # Strip trailing slash for directory checks so both `internal/official/` and
        # `internal/official` resolve cleanly.
        normalized = raw.rstrip("/")
        if normalized:
            paths.add(normalized)
    return sorted(paths)


def _url_allowed(url: str) -> bool:
    parsed = urlparse(url)
    host = (parsed.hostname or "").lower()
    if host in ALLOWED_EXACT_HOSTS:
        return True
    if host == "github.com":
        path = parsed.path.lower()
        return path == "/junghoonghae/tossinvest-cli" or path.startswith("/junghoonghae/tossinvest-cli/")
    return False


def find_disallowed_url_hosts(report_text: str) -> list[str]:
    """Return only hostnames of disallowed URLs so paths/query strings are never logged."""
    hosts = []
    for match in URL_RE.finditer(report_text):
        url = match.group(0).rstrip(".,;:)")
        if not _url_allowed(url):
            host = (urlparse(url).hostname or "<unknown-host>").lower()
            hosts.append(host)
    return sorted(set(hosts))


def match_prohibited_patterns(report_text: str) -> list[str]:
    matched = []
    for rule_id, pattern in PROHIBITED_PATTERNS:
        if pattern.search(report_text):
            matched.append(rule_id)
    return sorted(matched)


def verify_report(
    *,
    diff_bundle: dict[str, Any],
    report_text: str,
    repo_root: Path | str,
    spec_commit: str = "",
    analysis_date: str = "",
) -> dict[str, Any]:
    """Verify an analysis report against its deterministic diff bundle and repo state."""
    failures: list[str] = []
    warnings: list[str] = []
    root = Path(repo_root).resolve()

    lines = report_text.splitlines()
    first_line = lines[0] if lines else ""
    if analysis_date:
        if not first_line.startswith("# API 변경 분석") or analysis_date not in first_line:
            failures.append(f"report first line must start with '# API 변경 분석' and include {analysis_date}")
    elif not first_line.startswith("# "):
        failures.append("report must start with a Markdown H1 heading")

    effective_commit = spec_commit or str(diff_bundle.get("spec_commit", ""))
    if effective_commit and effective_commit not in report_text:
        failures.append(f"report does not reference spec commit {effective_commit}")

    classification = extract_classification(report_text)
    if classification not in CLASSIFICATION_RANK:
        failures.append("missing or invalid Classification line")

    floor = str(diff_bundle.get("deterministic_floor", "no-op"))
    if floor not in CLASSIFICATION_RANK:
        failures.append(f"invalid deterministic_floor in diff bundle: {floor!r}")
    elif classification in CLASSIFICATION_RANK and CLASSIFICATION_RANK[classification] < CLASSIFICATION_RANK[floor]:
        reasons = ", ".join(diff_bundle.get("floor_reasons", [])) or "structural diff"
        failures.append(
            f"classification '{classification}' downgraded below deterministic floor '{floor}' ({reasons})"
        )

    oa = diff_bundle.get("openapi") or {}
    leftover_count = int(oa.get("leftover_count", len(oa.get("leftover", []))))
    if leftover_count > 0 and "미분류" not in report_text:
        failures.append(
            f"diff contains {leftover_count} uncategorized leftover change(s) not addressed in report"
        )

    cited_paths = extract_repo_paths(report_text)
    missing_paths = []
    for rel in cited_paths:
        target = (root / rel).resolve()
        if not target.is_relative_to(root) or not target.exists():
            missing_paths.append(rel)
    if missing_paths:
        failures.append("cited repository path(s) do not exist: " + ", ".join(missing_paths))

    prohibited_matches = match_prohibited_patterns(report_text)
    if prohibited_matches:
        failures.append("report matched prohibited pattern rule(s): " + ", ".join(prohibited_matches))

    report_signals = _quarantine.scan_report_text(report_text)
    if report_signals:
        rules = sorted({sig["rule"] for sig in report_signals})
        failures.append("report contains unsafe HTML comment, control char, or injection directive: " + ", ".join(rules))

    disallowed_hosts = find_disallowed_url_hosts(report_text)
    if disallowed_hosts:
        failures.append("report contains disallowed external URL host(s): " + ", ".join(disallowed_hosts))

    quarantine_signals = (diff_bundle.get("quarantine") or {}).get("injection_signals") or []
    if quarantine_signals:
        warnings.append(
            f"upstream spec triggered {len(quarantine_signals)} quarantine signal(s); human review required"
        )
    if classification == "breaking-risk":
        warnings.append("classification is breaking-risk; human review required before merge")

    passed = len(failures) == 0
    requires_human_review = bool(quarantine_signals) or classification == "breaking-risk"
    auto_merge_allowed = passed and not requires_human_review
    auto_dev_allowed = passed and classification != "no-op" and not bool(quarantine_signals)

    return {
        "schema_version": 1,
        "passed": passed,
        "classification": classification,
        "deterministic_floor": floor,
        "auto_merge_allowed": auto_merge_allowed,
        "auto_dev_allowed": auto_dev_allowed,
        "requires_human_review": requires_human_review,
        "failures": failures,
        "warnings": warnings,
        "checked_repo_paths": cited_paths,
        "quarantine_signal_count": len(quarantine_signals),
    }


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--diff", type=Path, required=True, help="JSON diff bundle from openapi_diff.py --json")
    parser.add_argument("--report", type=Path, required=True, help="generated Markdown report to verify")
    parser.add_argument("--repo-root", type=Path, required=True, help="repository root for path grounding")
    parser.add_argument("--spec-commit", default="", help="expected full spec commit SHA")
    parser.add_argument("--analysis-date", default="", help="expected YYYY-MM-DD analysis date")
    parser.add_argument("--json", action="store_true", dest="as_json", help="emit JSON verdict")
    args = parser.parse_args(argv)

    try:
        diff_bundle = json.loads(args.diff.read_text(encoding="utf-8"))
        report_text = args.report.read_text(encoding="utf-8")
    except (OSError, json.JSONDecodeError) as exc:
        err = {"passed": False, "failures": [f"failed to load inputs: {exc}"]}
        if args.as_json:
            print(json.dumps(err, ensure_ascii=False, indent=2, sort_keys=True))
        else:
            print(f"ERROR: {exc}", file=sys.stderr)
        return 1

    verdict = verify_report(
        diff_bundle=diff_bundle,
        report_text=report_text,
        repo_root=args.repo_root,
        spec_commit=args.spec_commit,
        analysis_date=args.analysis_date,
    )
    if args.as_json:
        print(json.dumps(verdict, ensure_ascii=False, indent=2, sort_keys=True))
    elif verdict["passed"]:
        print(
            f"verify ok: classification={verdict['classification']} "
            f"floor={verdict['deterministic_floor']} "
            f"auto_merge={verdict['auto_merge_allowed']}"
        )
    else:
        for msg in verdict["failures"]:
            print(f"ERROR: {msg}", file=sys.stderr)
    return 0 if verdict["passed"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
