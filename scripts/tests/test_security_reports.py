import importlib.util
import json
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
module_spec = importlib.util.spec_from_file_location(
    "security_reports", Path(__file__).resolve().parents[1] / "security-reports.py"
)
if module_spec is None or module_spec.loader is None:
    raise ImportError("could not load security-reports.py")
security_reports = importlib.util.module_from_spec(module_spec)
module_spec.loader.exec_module(security_reports)


class SecurityReportsTests(unittest.TestCase):
    def test_secret_values_are_redacted_but_locations_remain(self):
        report = {
            "Results": [
                {
                    "Secrets": [
                        {
                            "RuleID": "generic-api-key",
                            "Severity": "CRITICAL",
                            "Match": "private-token-value",
                            "Code": {"Lines": [{"Content": "TOKEN=private-token-value"}]},
                            "StartLine": 4,
                        }
                    ]
                }
            ]
        }

        sanitized = security_reports.redact(report)
        serialized = json.dumps(sanitized)

        self.assertNotIn("private-token-value", serialized)
        secret = sanitized["Results"][0]["Secrets"][0]
        self.assertEqual(secret["RuleID"], "generic-api-key")
        self.assertEqual(secret["StartLine"], 4)

    def test_sarif_messages_are_redacted(self):
        report = {
            "runs": [
                {
                    "results": [
                        {
                            "ruleId": "secret-rule",
                            "message": {"text": "detected-secret-value"},
                        }
                    ]
                }
            ]
        }

        sanitized = security_reports.redact(report, redact_messages=True)

        self.assertNotIn("detected-secret-value", json.dumps(sanitized))
        self.assertEqual(
            sanitized["runs"][0]["results"][0]["message"]["text"],
            "Finding details redacted.",
        )

    def test_threshold_failure_still_writes_sanitized_reports_and_summary(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            image = root / "trivy-image.json"
            image.write_text(
                json.dumps(
                    {
                        "Results": [
                            {
                                "Vulnerabilities": [
                                    {
                                        "VulnerabilityID": "CVE-2099-0001",
                                        "Severity": "HIGH",
                                    }
                                ],
                                "Secrets": [
                                    {
                                        "RuleID": "generic-api-key",
                                        "Severity": "CRITICAL",
                                        "Match": "sensitive-value",
                                    }
                                ],
                            }
                        ]
                    }
                ),
                encoding="utf-8",
            )
            image_sarif = root / "trivy-image.sarif"
            image_sarif.write_text('{"runs":[]}', encoding="utf-8")
            filesystem = root / "trivy-filesystem.json"
            filesystem.write_text('{"Results":[]}', encoding="utf-8")
            filesystem_sarif = root / "trivy-filesystem.sarif"
            filesystem_sarif.write_text('{"runs":[]}', encoding="utf-8")
            grype_spdx = root / "grype-spdx.json"
            grype_spdx.write_text(
                json.dumps(
                    {
                        "matches": [
                            {
                                "relatedVulnerabilities": [
                                    {"id": "CVE-2099-0001"}
                                ],
                                "vulnerability": {
                                    "id": "GHSA-example",
                                    "severity": "High",
                                }
                            }
                        ]
                    }
                ),
                encoding="utf-8",
            )
            grype_cyclonedx = root / "grype-cyclonedx.json"
            grype_cyclonedx.write_text('{"matches":[]}', encoding="utf-8")
            grype_archive_spdx = root / "grype-archive-spdx.json"
            grype_archive_spdx.write_text('{"matches":[]}', encoding="utf-8")
            grype_archive_cyclonedx = root / "grype-archive-cyclonedx.json"
            grype_archive_cyclonedx.write_text('{"matches":[]}', encoding="utf-8")
            grype_image_sarif = root / "grype-image.sarif"
            grype_image_sarif.write_text(
                json.dumps(
                    {
                        "runs": [
                            {
                                "results": [
                                    {
                                        "ruleId": "grype-test",
                                        "message": {"text": "test report"},
                                    }
                                ]
                            }
                        ]
                    }
                ),
                encoding="utf-8",
            )
            grype_archive_sarif = root / "grype-archive.sarif"
            grype_archive_sarif.write_text('{"runs":[]}', encoding="utf-8")
            output = root / "output"
            arguments = [
                "security-reports.py",
                "--trivy-image",
                str(image),
                "--trivy-image-sarif",
                str(image_sarif),
                "--trivy-filesystem",
                str(filesystem),
                "--trivy-filesystem-sarif",
                str(filesystem_sarif),
                "--grype-spdx",
                str(grype_spdx),
                "--grype-cyclonedx",
                str(grype_cyclonedx),
                "--grype-archive-spdx",
                str(grype_archive_spdx),
                "--grype-archive-cyclonedx",
                str(grype_archive_cyclonedx),
                "--grype-image-sarif",
                str(grype_image_sarif),
                "--grype-archive-sarif",
                str(grype_archive_sarif),
                "--output-dir",
                str(output),
            ]

            with patch.object(sys, "argv", arguments):
                result = security_reports.main()

            self.assertEqual(result, 1)
            self.assertTrue((output / "security-summary.txt").is_file())
            self.assertIn(
                "Policy failures", (output / "security-summary.txt").read_text()
            )
            self.assertNotIn(
                "sensitive-value",
                (output / "trivy-image.json").read_text(encoding="utf-8"),
            )
            grype_sarif_output = (output / "grype-image.sarif").read_text(
                encoding="utf-8"
            )
            self.assertNotIn("test report", grype_sarif_output)
            self.assertIn("Finding details redacted.", grype_sarif_output)
            differences = json.loads(
                (output / "scanner-differences.json").read_text(encoding="utf-8")
            )
            self.assertEqual(differences, {"trivy_only": [], "grype_only": []})


if __name__ == "__main__":
    unittest.main()
