import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path


class GovulncheckTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        (self.root / "scripts").mkdir()
        (self.root / "guest-agent").mkdir()
        self.script = self.root / "scripts" / "run-govulncheck.sh"
        shutil.copy(Path(__file__).resolve().parents[1] / self.script.name, self.script)
        bin_dir = self.root / "bin"
        bin_dir.mkdir()
        # Emulate only the install command. The fake scan reports its working
        # directory and can fail independently for either project module.
        fake_go = bin_dir / "go"
        fake_go.write_text(
            """#!/usr/bin/env bash
set -eu
[[ "$1" == install ]]
cat > "$GOBIN/govulncheck" <<'SCANNER'
#!/usr/bin/env bash
set -eu
[[ "$1" == ./... ]]
echo "$(basename "$PWD")"
[[ "$(basename "$PWD")" != "${FAIL_MODULE:-}" ]]
SCANNER
chmod +x "$GOBIN/govulncheck"
""",
            encoding="utf-8",
        )
        fake_go.chmod(0o755)
        self.env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}")
        self.env.pop("FAIL_MODULE", None)
        self.reports = self.root / "reports"

    def scan(self, fail_module=""):
        return subprocess.run(
            ["bash", str(self.script), str(self.reports)],
            env=dict(self.env, FAIL_MODULE=fail_module),
            capture_output=True,
            text=True,
            check=False,
        )

    def assert_both_reports(self):
        self.assertEqual(
            (self.reports / "bunn-terminal.txt").read_text().strip(), self.root.name
        )
        self.assertEqual(
            (self.reports / "guest-agent.txt").read_text().strip(), "guest-agent"
        )

    def test_both_modules_pass(self):
        self.assertEqual(self.scan().returncode, 0)
        self.assert_both_reports()

    def test_root_failure_still_scans_guest(self):
        self.assertNotEqual(self.scan(self.root.name).returncode, 0)
        self.assert_both_reports()

    def test_guest_failure_blocks_gate(self):
        self.assertNotEqual(self.scan("guest-agent").returncode, 0)
        self.assert_both_reports()


if __name__ == "__main__":
    unittest.main()
