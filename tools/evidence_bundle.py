#!/usr/bin/env python3
"""Deterministic, artifact-pinned evidence bundle writer and integrity verifier.

Every reversing or API surface collection run can seal its raw observations,
derived summaries, and explicit limitations under a fresh directory with a
SHA-256 integrity manifest (`manifest.json`). All serialization is sorted and
order-independent across Python hash seeds.

stdlib only.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import re
import sys
from pathlib import Path
from typing import Any, Iterable

SCHEMA_VERSION = 1
SHA256_RE = re.compile(r"^[a-f0-9]{64}$")
EVIDENCE_ID_RE = re.compile(r"^[a-z0-9][a-z0-9._-]{2,127}$")
ALLOWED_IN_REPO_ROOTS = (".artifacts", ".analysis")


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def sha256_text(text: str) -> str:
    return sha256_bytes(text.encode("utf-8"))


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as fh:
        while True:
            chunk = fh.read(64 * 1024)
            if not chunk:
                break
            h.update(chunk)
    return h.hexdigest()


def canonical_json_bytes(value: Any) -> bytes:
    """Serialize JSON deterministically regardless of dict insertion order or hash seed."""
    text = json.dumps(value, ensure_ascii=False, indent=2, sort_keys=True) + "\n"
    return text.encode("utf-8")


def compute_corpus_sha256(items: Iterable[tuple[str, str]]) -> str:
    """Hash sorted `(artifact_key, sha256)` pairs into one deterministic corpus digest."""
    lines = []
    for key, digest in sorted((str(k), str(d)) for k, d in items):
        lines.append(f"{key}:{digest}\n")
    return sha256_bytes("".join(lines).encode("utf-8"))


def make_evidence_id(prefix: str, captured_at: str, corpus_sha256: str) -> str:
    """Build a deterministic, filesystem-safe evidence identifier."""
    clean_prefix = re.sub(r"[^a-z0-9-]+", "-", prefix.lower()).strip("-") or "ev"
    date_part = re.sub(r"[^0-9]", "", captured_at)[:8] or "00000000"
    digest_part = re.sub(r"[^a-f0-9]", "", corpus_sha256.lower())[:12] or "0" * 12
    evidence_id = f"{clean_prefix}-{date_part}-{digest_part}"
    if not EVIDENCE_ID_RE.fullmatch(evidence_id):
        raise ValueError(f"invalid generated evidence_id: {evidence_id!r}")
    return evidence_id


def validate_evidence_dir(
    output_dir: Path | str,
    repo_root: Path | str | None = None,
    allowed_rel_roots: tuple[str, ...] = ALLOWED_IN_REPO_ROOTS,
) -> Path:
    """Ensure in-repository evidence stays strictly inside gitignored local directories.

    External directories (for example `/tmp/...` or `tempfile.TemporaryDirectory`)
    are permitted; any path resolving inside `repo_root` must remain inside one
    of `allowed_rel_roots` (even after symlink resolution).
    """
    resolved = Path(output_dir).resolve()
    if repo_root is None:
        return resolved
    root = Path(repo_root).resolve()
    if resolved == root:
        raise ValueError("refusing to write evidence bundle at repository root")
    if resolved.is_relative_to(root):
        allowed = [root / rel for rel in allowed_rel_roots]
        if not any(resolved.is_relative_to(base) and resolved != base for base in allowed):
            joined = ", ".join(allowed_rel_roots)
            raise ValueError(
                f"in-repository evidence directory must live under {joined}: {output_dir}"
            )
    return resolved


def _artifact_sort_key(item: dict[str, Any]) -> tuple[str, str, str, str]:
    return (
        str(item.get("key", "")),
        str(item.get("role", "")),
        str(item.get("base", "")),
        str(item.get("path", "")),
    )


def artifact_corpus_key(item: dict[str, Any]) -> str:
    if isinstance(item.get("key"), str) and item["key"]:
        return item["key"]
    role = str(item.get("role", "artifact"))
    base = str(item.get("base", ""))
    path = str(item.get("path", ""))
    return f"{role}:{base}:{path}" if base else f"{role}:{path}"


def build_manifest(
    *,
    evidence_id: str,
    collector: str,
    captured_at: str,
    artifacts: list[dict[str, Any]],
    observations: dict[str, Any],
    derived: dict[str, Any],
    limitations: dict[str, Any],
    corpus_sha256: str | None = None,
    files: list[dict[str, Any]] | None = None,
) -> dict[str, Any]:
    """Construct a schema v1 evidence manifest with deterministic ordering."""
    if not EVIDENCE_ID_RE.fullmatch(evidence_id):
        raise ValueError(f"invalid evidence_id: {evidence_id!r}")
    sorted_artifacts = sorted((dict(a) for a in artifacts), key=_artifact_sort_key)
    for item in sorted_artifacts:
        digest = item.get("sha256", "")
        if not isinstance(digest, str) or not SHA256_RE.fullmatch(digest):
            raise ValueError(f"artifact missing valid sha256: {item!r}")
    if corpus_sha256 is None:
        corpus_sha256 = compute_corpus_sha256(
            (artifact_corpus_key(item), item["sha256"]) for item in sorted_artifacts
        )
    if not SHA256_RE.fullmatch(corpus_sha256):
        raise ValueError(f"invalid corpus_sha256: {corpus_sha256!r}")
    sorted_files = sorted((dict(f) for f in (files or [])), key=lambda f: str(f.get("name", "")))
    return {
        "schema_version": SCHEMA_VERSION,
        "evidence_id": evidence_id,
        "collector": collector,
        "captured_at": captured_at,
        "corpus_sha256": corpus_sha256,
        "artifacts": sorted_artifacts,
        "files": sorted_files,
        "observations": observations,
        "derived": derived,
        "limitations": limitations,
    }


def _safe_bundle_filename(name: str) -> str:
    if not name or "/" in name or "\\" in name or name in (".", "..") or name == "manifest.json":
        raise ValueError(f"invalid bundle file name: {name!r}")
    return name


def write_bundle(
    output_dir: Path | str,
    manifest: dict[str, Any],
    files: dict[str, Any],
    *,
    repo_root: Path | str | None = None,
    exist_ok: bool = False,
) -> Path:
    """Write bundle data files and seal `manifest.json` with per-file SHA-256 digests."""
    resolved = validate_evidence_dir(output_dir, repo_root=repo_root)
    resolved.mkdir(parents=True, exist_ok=exist_ok)

    file_records: list[dict[str, Any]] = []
    for name in sorted(files):
        safe_name = _safe_bundle_filename(name)
        payload = files[name]
        if isinstance(payload, bytes):
            raw = payload
        elif isinstance(payload, str):
            raw = payload.encode("utf-8")
        else:
            raw = canonical_json_bytes(payload)
        target = resolved / safe_name
        target.write_bytes(raw)
        file_records.append({
            "name": safe_name,
            "sha256": sha256_bytes(raw),
            "bytes": len(raw),
        })

    sealed = dict(manifest)
    sealed["files"] = sorted(file_records, key=lambda rec: rec["name"])
    manifest_path = resolved / "manifest.json"
    manifest_path.write_bytes(canonical_json_bytes(sealed))
    return manifest_path


def verify_manifest(bundle_dir: Path | str) -> tuple[bool, list[str]]:
    """Verify `manifest.json` structure, corpus digest, and every recorded file's SHA-256."""
    errors: list[str] = []
    root = Path(bundle_dir).resolve()
    manifest_path = root / "manifest.json"
    if not manifest_path.is_file():
        return False, [f"manifest.json missing in {root}"]

    try:
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        return False, [f"failed to parse manifest.json: {exc}"]

    if not isinstance(manifest, dict):
        return False, ["manifest.json root must be an object"]

    if manifest.get("schema_version") != SCHEMA_VERSION:
        errors.append(f"unsupported schema_version: {manifest.get('schema_version')!r}")

    evidence_id = manifest.get("evidence_id")
    if not isinstance(evidence_id, str) or not EVIDENCE_ID_RE.fullmatch(evidence_id):
        errors.append(f"invalid evidence_id: {evidence_id!r}")

    for field in ("collector", "captured_at"):
        val = manifest.get(field)
        if not isinstance(val, str) or not val.strip():
            errors.append(f"missing required string field: {field}")

    for section in ("observations", "derived", "limitations"):
        if not isinstance(manifest.get(section), dict):
            errors.append(f"missing required object section: {section}")

    corpus_sha = manifest.get("corpus_sha256")
    if not isinstance(corpus_sha, str) or not SHA256_RE.fullmatch(corpus_sha):
        errors.append(f"invalid corpus_sha256: {corpus_sha!r}")

    artifacts = manifest.get("artifacts")
    if not isinstance(artifacts, list):
        errors.append("artifacts must be a list")
    else:
        pairs: list[tuple[str, str]] = []
        for idx, item in enumerate(artifacts):
            if not isinstance(item, dict):
                errors.append(f"artifacts[{idx}] must be an object")
                continue
            digest = item.get("sha256")
            if not isinstance(digest, str) or not SHA256_RE.fullmatch(digest):
                errors.append(f"artifacts[{idx}] missing valid sha256")
                continue
            pairs.append((artifact_corpus_key(item), digest))
        if isinstance(corpus_sha, str) and SHA256_RE.fullmatch(corpus_sha):
            expected_corpus = compute_corpus_sha256(pairs)
            if pairs and expected_corpus != corpus_sha:
                errors.append(
                    f"corpus_sha256 mismatch: manifest={corpus_sha} computed={expected_corpus}"
                )

    files = manifest.get("files")
    if not isinstance(files, list):
        errors.append("files must be a list")
    else:
        seen_names: set[str] = set()
        for idx, rec in enumerate(files):
            if not isinstance(rec, dict):
                errors.append(f"files[{idx}] must be an object")
                continue
            name = rec.get("name")
            if not isinstance(name, str):
                errors.append(f"files[{idx}] missing name")
                continue
            try:
                _safe_bundle_filename(name)
            except ValueError as exc:
                errors.append(str(exc))
                continue
            if name in seen_names:
                errors.append(f"duplicate file record: {name}")
                continue
            seen_names.add(name)

            expected_sha = rec.get("sha256")
            expected_bytes = rec.get("bytes")
            if not isinstance(expected_sha, str) or not SHA256_RE.fullmatch(expected_sha):
                errors.append(f"{name}: invalid recorded sha256")
                continue
            if not isinstance(expected_bytes, int) or expected_bytes < 0:
                errors.append(f"{name}: invalid recorded byte count")
                continue

            target = (root / name).resolve()
            if not target.is_relative_to(root) or not target.is_file():
                errors.append(f"{name}: file missing or escapes bundle directory")
                continue
            actual_bytes = target.stat().st_size
            actual_sha = sha256_file(target)
            if actual_bytes != expected_bytes:
                errors.append(f"{name}: size mismatch (expected {expected_bytes}, got {actual_bytes})")
            if actual_sha != expected_sha:
                errors.append(f"{name}: sha256 mismatch (expected {expected_sha}, got {actual_sha})")

    return len(errors) == 0, errors


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    verify_cmd = sub.add_parser("verify", help="verify an evidence bundle directory")
    verify_cmd.add_argument("bundle_dir", type=Path)
    verify_cmd.add_argument("--json", action="store_true", dest="as_json")
    args = parser.parse_args(argv)

    if args.command == "verify":
        ok, errors = verify_manifest(args.bundle_dir)
        if args.as_json:
            print(json.dumps({"ok": ok, "errors": errors}, ensure_ascii=False, sort_keys=True))
        elif ok:
            print(f"evidence bundle ok: {args.bundle_dir}")
        else:
            for err in errors:
                print(f"ERROR: {err}", file=sys.stderr)
        return 0 if ok else 1
    return 2


if __name__ == "__main__":
    raise SystemExit(main())
