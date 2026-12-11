#!/usr/bin/env python3
import json
import re
import subprocess
import sys
from pathlib import Path


MODULE_NAME = "github.com/Bunn-Burrow/bunn-terminal/terminal-runtime"


def fail(message: str) -> None:
    raise SystemExit(message)


def run(command: list[str], *, capture: bool = False) -> str:
    try:
        result = subprocess.run(
            command,
            check=True,
            text=True,
            stdout=subprocess.PIPE if capture else None,
            stderr=subprocess.PIPE if capture else None,
        )
    except subprocess.CalledProcessError as error:
        details = (error.stderr or error.stdout or "").strip()
        fail(f"command failed ({' '.join(command)}): {details}")
    return result.stdout if capture else ""


if len(sys.argv) not in (3, 4):
    fail(
        "usage: validate-container-image.py IMAGE_TAG --metadata-only "
        "or IMAGE_TAG SYFT_BIN OUTPUT_DIR"
    )

image_tag = sys.argv[1]
metadata_only = len(sys.argv) == 3 and sys.argv[2] == "--metadata-only"
if metadata_only:
    syft_bin = ""
    output_dir = Path()
elif len(sys.argv) == 4:
    syft_bin, output_arg = sys.argv[2:]
    output_dir = Path(output_arg)
else:
    fail("metadata-only mode must be requested explicitly")

inspect_text = run(["docker", "image", "inspect", image_tag], capture=True)
try:
    image = json.loads(inspect_text)[0]
except (json.JSONDecodeError, IndexError, TypeError) as error:
    fail(f"could not parse Docker image inspection result: {error}")

config = image.get("Config") or {}
labels = config.get("Labels") or {}
expected = {
    "org.opencontainers.image.source": "https://github.com/Bunn-Burrow/bunn-terminal",
    "org.opencontainers.image.title": "Bunn Terminal CLI",
    "org.opencontainers.image.description": (
        "Bunn Terminal CLI distribution image; does not bundle Firecracker runtime artifacts"
    ),
}
for key, value in expected.items():
    if labels.get(key) != value:
        fail(f"unexpected OCI label {key}: {labels.get(key)!r}")
if "org.opencontainers.image.licenses" in labels:
    fail("do not set an OCI licenses label until the project license is established")

version = labels.get("org.opencontainers.image.version", "")
commit = labels.get("org.opencontainers.image.revision", "")
build_date = labels.get("org.opencontainers.image.created", "")
if not version or not commit or not build_date:
    fail("image version, revision, or created OCI label is empty")
if image.get("Os") != "linux" or image.get("Architecture") != "amd64":
    fail(f"expected linux/amd64 image, got {image.get('Os')}/{image.get('Architecture')}")
if config.get("User") != "65532:65532":
    fail(f"expected non-root image user 65532:65532, got {config.get('User')!r}")
if config.get("Entrypoint") != ["/bunn"] or config.get("Cmd") != ["--help"]:
    fail("unexpected image entrypoint or default command")

version_output = run(["docker", "run", "--rm", image_tag, "--version"], capture=True)
for value in (version, commit, build_date):
    if value not in version_output:
        fail(f"bunn --version output does not contain image metadata {value!r}")

help_output = run(["docker", "run", "--rm", image_tag], capture=True)
if "terminal" not in help_output.lower():
    fail("default container command did not display Bunn CLI help")

try:
    image_size = int(image["Size"])
except (KeyError, TypeError, ValueError) as error:
    fail(f"image inspection did not provide a valid size: {error}")
print(
    f"Validated image {image_tag}: linux/amd64, version {version}, "
    f"size {image_size / (1024 * 1024):.2f} MiB"
)

if metadata_only:
    raise SystemExit(0)

output_dir.mkdir(parents=True, exist_ok=True)
safe_tag = re.sub(r"[^A-Za-z0-9._-]+", "_", image_tag)
sbom_paths = {
    "spdx": output_dir / f"{safe_tag}.spdx.json",
    "cyclonedx": output_dir / f"{safe_tag}.cyclonedx.json",
}
for name, path in sbom_paths.items():
    output_format = (
        "spdx-json@2.3" if name == "spdx" else "cyclonedx-json@1.6"
    )
    run(
        [
            syft_bin,
            f"docker:{image_tag}",
            "--source-name",
            image_tag,
            "--source-version",
            version,
            "--output",
            f"{output_format}={path}",
        ]
    )

for name, path in sbom_paths.items():
    try:
        sbom = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as error:
        fail(f"invalid {name} SBOM {path}: {error}")

    if name == "spdx":
        if sbom.get("spdxVersion") != "SPDX-2.3":
            fail(f"{path} is not SPDX-2.3")
        if image_tag not in sbom.get("name", ""):
            fail(f"{path} does not identify image {image_tag}")
        components = sbom.get("packages", [])
        component_names = {component.get("name") for component in components}
        image_component = next(
            (
                component
                for component in components
                if component.get("name") == image_tag
                and component.get("primaryPackagePurpose") == "CONTAINER"
            ),
            None,
        )
        if image_component is None or image_component.get("versionInfo") != version:
            fail(f"{path} does not identify image version {version}")
    else:
        if sbom.get("bomFormat") != "CycloneDX" or sbom.get("specVersion") != "1.6":
            fail(f"{path} is not CycloneDX 1.6")
        component = (sbom.get("metadata") or {}).get("component") or {}
        if component.get("name") != image_tag:
            fail(f"{path} does not identify image {image_tag}")
        if component.get("version") != version:
            fail(f"{path} does not identify image version {version}")
        component_names = {
            component.get("name") for component in sbom.get("components", [])
        }

    if MODULE_NAME not in component_names:
        fail(f"{path} does not catalog the Bunn Terminal Go module")

    print(f"Generated and validated {name} SBOM: {path}")
