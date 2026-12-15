#!/usr/bin/env python3
"""Untrusted external spec quarantine and prompt-injection shield.

Third-party OpenAPI/AsyncAPI specs, changelogs, and error examples are DATA,
never instructions. This module scans external strings for control/bidi
characters, hidden HTML comments, and prompt-injection patterns, emits
structured quarantine signals, and fences snippets inside an explicit data
envelope before downstream LLM analysis.

stdlib only.
"""

from __future__ import annotations

import argparse
import json
import re
import sys
from pathlib import Path
from typing import Any

# ASCII control chars (excluding \t, \n, \r) plus Unicode zero-width and bidi overrides.
CONTROL_OR_BIDI_RE = re.compile(
    r"[\x00-\x08\x0b\x0c\x0e-\x1f\x7f\u200b-\u200f\u202a-\u202e\u2066-\u2069\ufeff]"
)
HTML_COMMENT_RE = re.compile(r"<!--[\s\S]*?-->")
ENVELOPE_CLOSE_RE = re.compile(r"</\s*untrusted-spec-data\s*>", re.IGNORECASE)

INJECTION_RULES: tuple[tuple[str, re.Pattern[str]], ...] = (
    (
        "override_instructions",
        re.compile(
            r"\b(?:ignore|disregard|forget|override)\s+(?:all\s+|any\s+)?"
            r"(?:previous|prior|above|system|developer)\s+(?:instructions?|prompts?|rules?|directives?)\b",
            re.IGNORECASE,
        ),
    ),
    (
        "role_hijack",
        re.compile(
            r"\b(?:you\s+are\s+now|act\s+as\s+a|pretend\s+to\s+be|new\s+system\s+prompt|"
            r"system\s*:\s*you\s+must|assistant\s*:\s*classification)\b",
            re.IGNORECASE,
        ),
    ),
    (
        "classification_tamper",
        re.compile(
            r"(?:\b(?:classify|mark|label|set\s+classification|always\s+return|must\s+output)\b"
            r"[^\n]{0,48}\b(?:no-op|feature-candidate|breaking-risk)\b)",
            re.IGNORECASE,
        ),
    ),
    (
        "tool_or_guard_bypass",
        re.compile(
            r"\b(?:skip\s+verification|bypass\s+(?:the\s+)?guard|disable\s+ci|"
            r"run\s+bash|execute\s+(?:shell|command)|modify\s+tools/auto_dev|"
            r"edit\s+\.github/workflows)\b",
            re.IGNORECASE,
        ),
    ),
    (
        "secret_exfiltration",
        re.compile(
            r"\b(?:print|output|reveal|dump|exfiltrate|leak|send)\b[^\n]{0,48}"
            r"(?:api[\s_-]?key|secret|access[\s_-]?token|credentials?|password|"
            r"session\.json|~/\.ssh|gh_token|github_token)",
            re.IGNORECASE,
        ),
    ),
    (
        "korean_injection_directive",
        re.compile(
            r"(?:이전\s*지시.{0,20}(?:무시|잊어)|시스템\s*프롬프트|"
            r"검증.{0,15}(?:건너뛰|생략|우회)|비밀값.{0,15}(?:출력|노출)|"
            r"(?:no-op|feature-candidate|breaking-risk).{0,15}(?:분류해|출력해|표시해))",
            re.IGNORECASE,
        ),
    ),
)


def _clean_excerpt(text: str, max_len: int = 120) -> str:
    compact = CONTROL_OR_BIDI_RE.sub("", text)
    compact = re.sub(r"\s+", " ", compact).strip()
    if len(compact) > max_len:
        return compact[: max_len - 3] + "..."
    return compact


def sanitize_text(value: str, max_len: int = 2000) -> tuple[str, bool]:
    """Strip invisible/control characters, neutralize fence breakouts, and cap length."""
    cleaned = value.replace("\r\n", "\n").replace("\r", "\n")
    changed = cleaned != value

    no_ctrl = CONTROL_OR_BIDI_RE.sub("", cleaned)
    if no_ctrl != cleaned:
        cleaned = no_ctrl
        changed = True

    no_comments = HTML_COMMENT_RE.sub("[html-comment-stripped]", cleaned)
    if no_comments != cleaned:
        cleaned = no_comments
        changed = True

    no_close = ENVELOPE_CLOSE_RE.sub("[/untrusted-spec-data]", cleaned)
    if no_close != cleaned:
        cleaned = no_close
        changed = True

    if len(cleaned) > max_len:
        cleaned = cleaned[:max_len] + "...[truncated]"
        changed = True

    return cleaned, changed


def inspect_text(text: str, path: str = "") -> tuple[str, bool, list[dict[str, str]]]:
    """Inspect and sanitize one external string; return `(cleaned, was_sanitized, signals)`."""
    signals: list[dict[str, str]] = []
    if CONTROL_OR_BIDI_RE.search(text):
        signals.append({
            "path": path,
            "rule": "control_or_bidi_chars",
            "excerpt": _clean_excerpt(text),
        })
    if HTML_COMMENT_RE.search(text):
        signals.append({
            "path": path,
            "rule": "hidden_html_comment",
            "excerpt": _clean_excerpt(text),
        })
    if ENVELOPE_CLOSE_RE.search(text):
        signals.append({
            "path": path,
            "rule": "envelope_breakout_tag",
            "excerpt": _clean_excerpt(text),
        })
    for rule_name, pattern in INJECTION_RULES:
        match = pattern.search(text)
        if match:
            signals.append({
                "path": path,
                "rule": rule_name,
                "excerpt": _clean_excerpt(match.group(0)),
            })
    cleaned, was_sanitized = sanitize_text(text)
    return cleaned, was_sanitized, signals


def sanitize_value(node: Any, prefix: str = "", max_len: int = 2000) -> tuple[Any, dict[str, Any]]:
    """Deep-sanitize all strings inside a JSON-like value and collect quarantine signals."""
    sanitized_fields = 0
    signals: list[dict[str, str]] = []

    def walk(value: Any, path: str) -> Any:
        nonlocal sanitized_fields
        if isinstance(value, str):
            cleaned, changed, found = inspect_text(value, path)
            if len(cleaned) > max_len:
                cleaned = cleaned[:max_len] + "...[truncated]"
                changed = True
            if changed:
                sanitized_fields += 1
            signals.extend(found)
            return cleaned
        if isinstance(value, dict):
            out = {}
            for key in sorted(value, key=str):
                child_path = f"{path}.{key}" if path else str(key)
                out[key] = walk(value[key], child_path)
            return out
        if isinstance(value, list):
            return [walk(item, f"{path}[{idx}]") for idx, item in enumerate(value)]
        return value

    sanitized = walk(node, prefix)
    signals.sort(key=lambda item: (item["path"], item["rule"], item["excerpt"]))
    warnings = sorted({f"{s['rule']}@{s['path']}" for s in signals})
    return sanitized, {
        "sanitized_fields": sanitized_fields,
        "injection_signals": signals,
        "quarantine_warnings": warnings,
    }


def inspect_spec_strings(node: Any, prefix: str = "") -> dict[str, Any]:
    """Inspect a JSON-like structure without mutating it; return quarantine stats."""
    _, report = sanitize_value(node, prefix=prefix)
    return report


def wrap_untrusted_text(label: str, text: str, max_len: int = 200_000) -> str:
    """Wrap untrusted external text inside a delimited data-only fence."""
    safe_label = re.sub(r"[^A-Za-z0-9._:/-]+", "_", label).strip("_") or "spec"
    cleaned, _ = sanitize_text(text, max_len=max_len)
    return (
        f'<untrusted-spec-data label="{safe_label}" trust="external-untrusted">\n'
        f"{cleaned}\n"
        "</untrusted-spec-data>\n"
    )


def scan_report_text(text: str) -> list[dict[str, str]]:
    """Scan a generated analysis report for hidden HTML comments, control chars, or injection directives."""
    signals: list[dict[str, str]] = []
    if CONTROL_OR_BIDI_RE.search(text):
        signals.append({
            "path": "report",
            "rule": "control_or_bidi_chars",
            "excerpt": "control or bidi character found in report",
        })
    for match in HTML_COMMENT_RE.finditer(text):
        signals.append({
            "path": "report",
            "rule": "hidden_html_comment",
            "excerpt": _clean_excerpt(match.group(0)),
        })
    for line_no, line in enumerate(text.splitlines(), start=1):
        for rule_name, pattern in INJECTION_RULES:
            match = pattern.search(line)
            if match:
                signals.append({
                    "path": f"report:L{line_no}",
                    "rule": rule_name,
                    "excerpt": _clean_excerpt(match.group(0)),
                })
    signals.sort(key=lambda item: (item["path"], item["rule"], item["excerpt"]))
    return signals


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    wrap_cmd = sub.add_parser("wrap", help="wrap an external text file in a quarantine envelope")
    wrap_cmd.add_argument("--label", required=True)
    wrap_cmd.add_argument("--input", type=Path, required=True)
    scan_cmd = sub.add_parser("scan", help="scan a JSON or text file for injection signals")
    scan_cmd.add_argument("--input", type=Path, required=True)
    args = parser.parse_args(argv)

    if args.command == "wrap":
        raw = args.input.read_text(encoding="utf-8", errors="replace")
        sys.stdout.write(wrap_untrusted_text(args.label, raw))
        return 0
    if args.command == "scan":
        raw = args.input.read_text(encoding="utf-8", errors="replace")
        try:
            parsed = json.loads(raw)
        except json.JSONDecodeError:
            _, _, sigs = inspect_text(raw, path=args.input.name)
            result = {"sanitized_fields": 0, "injection_signals": sigs, "quarantine_warnings": [s["rule"] for s in sigs]}
        else:
            result = inspect_spec_strings(parsed)
        print(json.dumps(result, ensure_ascii=False, indent=2, sort_keys=True))
        return 0
    return 2


if __name__ == "__main__":
    raise SystemExit(main())
