
import json
import re
import sys
from pathlib import Path


REQUIRED_MODULES = {
    "github.com/Omkar-Ugal/bunn-burrow",
    "github.com/Omkar-Ugal/bunn-burrow/guest-agent",
}


def fail(message: str) -> None:
    raise SystemExit(message)


dist = Path(sys.argv[1] if len(sys.argv) > 1 else "dist")
archives = sorted(dist.glob("bunn-terminal-runtime_*_linux_amd64.tar.gz"))

if len(archives) != 1:
    fail(f"expected one Linux/amd64 release archive in {dist}, found {len(archives)}")

archive = archives[0]
version_match = re.fullmatch(
    r"bunn-terminal-runtime_(.+)_linux_amd64\.tar\.gz", archive.name
)

if version_match is None:
    fail(f"could not determine release version from archive name: {archive.name}")

version = version_match.group(1)

outputs = (
    (Path(f"{archive}.spdx.json"), "spdx"),
    (Path(f"{archive}.cyclonedx.json"), "cyclonedx"),
)

checksums = dist / f"bunn-terminal-runtime_{version}_checksums.txt"

if not checksums.is_file():
    fail(f"missing checksum manifest for release version {version}: {checksums}")

try:
    checksum_names = {
        line.split(maxsplit=1)[1]
        for line in checksums.read_text(encoding="utf-8").splitlines()
        if len(line.split(maxsplit=1)) == 2
    }
except OSError as error:
    fail(f"could not read checksum manifest {checksums}: {error}")

for path, format_name in outputs:
    if not path.is_file():
        fail(f"missing {format_name} SBOM for {archive.name}: {path}")

    if path.name not in checksum_names:
        fail(f"{path.name} is absent from checksum manifest {checksums.name}")

    try:
        sbom = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as error:
        fail(f"invalid JSON in {path}: {error}")

    if format_name == "spdx":
        if sbom.get("spdxVersion") != "SPDX-2.3":
            fail(f"{path} is not SPDX-2.3")

        if archive.name not in sbom.get("name", ""):
            fail(f"{path} does not identify source archive {archive.name}")

        module_names = {
            package.get("name")
            for package in sbom.get("packages", [])
        }

    else:
        if (
            sbom.get("bomFormat") != "CycloneDX"
            or sbom.get("specVersion") != "1.6"
        ):
            fail(f"{path} is not CycloneDX 1.6")

        metadata = sbom.get("metadata", {})
        component = metadata.get("component", {})

        if component.get("name") != archive.name:
            fail(f"{path} does not identify source archive {archive.name}")

        if component.get("version") != version:
            fail(f"{path} does not identify release version {version}")

        module_names = {
            item.get("name")
            for item in sbom.get("components", [])
        }

    missing_modules = REQUIRED_MODULES - module_names

    if missing_modules:
        fail(
            f"{path} does not catalog required Go modules: "
            f"{', '.join(sorted(missing_modules))}"
        )

    print(f"Validated {format_name.upper()} SBOM: {path}")

print(f"Validated both Go modules in SBOMs for {archive.name}")
