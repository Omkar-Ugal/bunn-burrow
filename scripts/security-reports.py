#!/usr/bin/env python3
import argparse
import json
import re
import sys
from pathlib import Path
from typing import Any


SEVERITY_ORDER = ("CRITICAL", "HIGH", "MEDIUM", "LOW", "NEGLIGIBLE", "UNKNOWN")
SECRET_FIELDS = {
    "content",
    "match",
    "matchcontent",
    "secret",
    "secretvalue",
    "code",
    "snippet",
    "text",
    "raw",
}


def load_json(path: Path) -> Any:
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as error:
        raise SystemExit(f"invalid scanner report {path}: {error}") from error


def redact(value: Any, redact_messages: bool = False) -> Any:
    if isinstance(value, list):
        return [redact(item, redact_messages) for item in value]
    if not isinstance(value, dict):
        return value

    sanitized = {}
    for key, item in value.items():
        normalized = re.sub(r"[^a-z]", "", key.lower())
        if normalized in SECRET_FIELDS:
            sanitized[key] = "[REDACTED]"
        elif redact_messages and key.lower() == "message":
            sanitized[key] = {"text": "Finding details redacted."}
        else:
            sanitized[key] = redact(item, redact_messages)
    return sanitized


def severity(value: Any) -> str:
    return str(value or "UNKNOWN").upper()


def trivy_findings(document: Any) -> list[dict[str, str]]:
    findings: list[dict[str, str]] = []
    if not isinstance(document, dict):
        return findings
    for result in document.get("Results") or []:
        for key in ("Vulnerabilities", "Secrets", "Misconfigurations"):
            for item in result.get(key) or []:
                findings.append(
                    {
                        "severity": severity(item.get("Severity")),
                        "id": str(
                            item.get("VulnerabilityID")
                            or item.get("RuleID")
                            or item.get("ID")
                            or "unknown"
                        ),
                    }
                )
    return findings


def grype_findings(document: Any) -> list[dict[str, str]]:
    findings: list[dict[str, str]] = []
    if not isinstance(document, dict):
        return findings
    for match in document.get("matches") or []:
        vulnerability = match.get("vulnerability") or {}
        findings.append(
            {
                "severity": severity(vulnerability.get("severity")),
                "id": str(vulnerability.get("id") or "unknown"),
            }
        )
    return findings


def grype_cve_ids(document: Any) -> set[str]:
    identifiers: set[str] = set()
    if not isinstance(document, dict):
        return identifiers
    for match in document.get("matches") or []:
        vulnerability = match.get("vulnerability") or {}
        related = match.get("relatedVulnerabilities") or []
        candidates = [vulnerability.get("id")]
        candidates.extend(item.get("id") for item in related)
        identifiers.update(
            str(item)
            for item in candidates
            if item and str(item).upper().startswith("CVE-")
        )
    return identifiers


def write_json(path: Path, document: Any) -> None:
    path.write_text(
        json.dumps(document, indent=2, sort_keys=True) + "\n", encoding="utf-8"
    )


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--trivy-image", type=Path, required=True)
    parser.add_argument("--trivy-image-sarif", type=Path, required=True)
    parser.add_argument("--trivy-filesystem", type=Path, required=True)
    parser.add_argument("--trivy-filesystem-sarif", type=Path, required=True)
    parser.add_argument("--grype-spdx", type=Path, required=True)
    parser.add_argument("--grype-cyclonedx", type=Path, required=True)
    parser.add_argument("--grype-archive-spdx", type=Path, required=True)
    parser.add_argument("--grype-archive-cyclonedx", type=Path, required=True)
    parser.add_argument("--grype-image-sarif", type=Path, required=True)
    parser.add_argument("--grype-archive-sarif", type=Path, required=True)
    parser.add_argument("--output-dir", type=Path, required=True)
    parser.add_argument("--trivy-version", default="unknown")
    parser.add_argument("--grype-version", default="unknown")
    parser.add_argument(
        "--threshold",
        default="CRITICAL,HIGH",
        help="comma-separated severities that fail the policy",
    )
    arguments = parser.parse_args()

    threshold = {severity(item.strip()) for item in arguments.threshold.split(",")}
    invalid = threshold.difference(SEVERITY_ORDER)
    if not threshold or invalid:
        raise SystemExit(
            f"invalid severity threshold {arguments.threshold!r}; "
            f"expected comma-separated values from {', '.join(SEVERITY_ORDER)}"
        )

    output_dir: Path = arguments.output_dir
    output_dir.mkdir(parents=True, exist_ok=True)
    trivy_image_document = load_json(arguments.trivy_image)
    trivy_fs_document = load_json(arguments.trivy_filesystem)
    if not isinstance(trivy_image_document, dict) or not isinstance(
        trivy_fs_document, dict
    ):
        raise SystemExit("Trivy JSON reports must be objects")
    grype_documents = {
        "grype-spdx.json": load_json(arguments.grype_spdx),
        "grype-cyclonedx.json": load_json(arguments.grype_cyclonedx),
        "grype-archive-spdx.json": load_json(arguments.grype_archive_spdx),
        "grype-archive-cyclonedx.json": load_json(
            arguments.grype_archive_cyclonedx
        ),
    }

    for filename, source in (
        ("trivy-image.json", arguments.trivy_image),
        ("trivy-filesystem.json", arguments.trivy_filesystem),
    ):
        write_json(output_dir / filename, redact(load_json(source)))
    for filename, source in (
        ("trivy-image.sarif", arguments.trivy_image_sarif),
        ("trivy-filesystem.sarif", arguments.trivy_filesystem_sarif),
        ("grype-image.sarif", arguments.grype_image_sarif),
        ("grype-archive.sarif", arguments.grype_archive_sarif),
    ):
        write_json(
            output_dir / filename,
            redact(load_json(source), redact_messages=True),
        )
    for filename, document in grype_documents.items():
        write_json(output_dir / filename, redact(document))

    findings = {
        "trivy-image": trivy_findings(trivy_image_document),
        "trivy-filesystem": trivy_findings(trivy_fs_document),
        "grype-image-spdx": grype_findings(grype_documents["grype-spdx.json"]),
        "grype-image-cyclonedx": grype_findings(
            grype_documents["grype-cyclonedx.json"]
        ),
        "grype-archive-spdx": grype_findings(
            grype_documents["grype-archive-spdx.json"]
        ),
        "grype-archive-cyclonedx": grype_findings(
            grype_documents["grype-archive-cyclonedx.json"]
        ),
    }
    counts: dict[str, dict[str, int]] = {}
    blocked: list[str] = []
    for scanner, items in findings.items():
        counts[scanner] = {
            level: sum(item["severity"] == level for item in items)
            for level in SEVERITY_ORDER
        }
        for item in items:
            if item["severity"] in threshold:
                blocked.append(f"{scanner}: {item['severity']} {item['id']}")

    trivy_ids = {
        str(item.get("VulnerabilityID"))
        for document in (trivy_image_document, trivy_fs_document)
        for result in (document.get("Results") or [])
        for item in (result.get("Vulnerabilities") or [])
        if str(item.get("VulnerabilityID", "")).upper().startswith("CVE-")
    }
    grype_ids = grype_cve_ids(grype_documents["grype-spdx.json"])
    grype_ids.update(grype_cve_ids(grype_documents["grype-cyclonedx.json"]))
    grype_ids.update(grype_cve_ids(grype_documents["grype-archive-spdx.json"]))
    grype_ids.update(
        grype_cve_ids(grype_documents["grype-archive-cyclonedx.json"])
    )
    differences = {
        "trivy_only": sorted(trivy_ids - grype_ids),
        "grype_only": sorted(grype_ids - trivy_ids),
    }
    write_json(output_dir / "scanner-differences.json", differences)

    summary_lines = [
        "Bunn Terminal security scan summary",
        f"Scanner versions: Trivy {arguments.trivy_version}; "
        f"Grype {arguments.grype_version}",
        f"Enforced severity threshold: {', '.join(sorted(threshold))}",
    ]
    for scanner, levels in counts.items():
        summary_lines.append(
            f"{scanner}: "
            + ", ".join(f"{level}={levels[level]}" for level in SEVERITY_ORDER)
        )
    summary_lines.extend(
        [
            "Vulnerability ID differences (scanner coverage/databases may differ):",
            f"  Trivy only: {', '.join(differences['trivy_only']) or 'none'}",
            f"  Grype only: {', '.join(differences['grype_only']) or 'none'}",
        ]
    )
    if blocked:
        summary_lines.append("Policy failures:")
        summary_lines.extend(f"  {item}" for item in blocked)
    else:
        summary_lines.append("Policy result: passed")
    (output_dir / "security-summary.txt").write_text(
        "\n".join(summary_lines) + "\n", encoding="utf-8"
    )
    print("\n".join(summary_lines))
    return 1 if blocked else 0


if __name__ == "__main__":
    sys.exit(main())
