import subprocess
import unittest
from pathlib import Path


SCRIPT = Path(__file__).resolve().parents[1] / "release-image-tags.sh"


class ReleaseImageTagTests(unittest.TestCase):
    def run_script(self, tag: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            ["bash", str(SCRIPT), tag],
            check=False,
            text=True,
            capture_output=True,
        )

    def test_stable_release_gets_semver_aliases_and_latest(self):
        result = self.run_script("v1.2.3")

        self.assertEqual(result.returncode, 0)
        self.assertEqual(result.stdout.splitlines(), ["1.2.3", "1.2", "1", "latest"])

    def test_prerelease_does_not_move_stable_aliases(self):
        result = self.run_script("v1.2.3-rc.1")

        self.assertEqual(result.returncode, 0)
        self.assertEqual(result.stdout.splitlines(), ["1.2.3-rc.1"])

    def test_build_metadata_maps_to_a_valid_container_tag(self):
        result = self.run_script("v1.2.3+build.5")

        self.assertEqual(result.returncode, 0)
        self.assertEqual(
            result.stdout.splitlines(),
            ["1.2.3_build.5", "1.2", "1", "latest"],
        )

    def test_build_metadata_does_not_make_prerelease_stable(self):
        result = self.run_script("v1.2.3-rc.1+build-5")

        self.assertEqual(result.returncode, 0)
        self.assertEqual(result.stdout.splitlines(), ["1.2.3-rc.1_build-5"])

    def test_invalid_tag_is_rejected(self):
        for tag in (
            "latest",
            "v01.2.3",
            "v1.2",
            "v1.2.3-",
            "v1.2.3-01",
            "v1.2.3-alpha..1",
            f"v1.2.3-{'a' * 124}",
        ):
            with self.subTest(tag=tag):
                result = self.run_script(tag)
                self.assertEqual(result.returncode, 2)


if __name__ == "__main__":
    unittest.main()
