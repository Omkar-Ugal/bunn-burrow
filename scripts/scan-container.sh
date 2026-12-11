#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo_root"

if [[ "$#" -lt 1 || "$#" -gt 2 ]]; then
  echo "Usage: $0 IMAGE_TAG [OUTPUT_DIR]" >&2
  exit 2
fi

image_tag="$1"
output_dir="${2:-dist/security}"
output_dir="$(mkdir -p "$output_dir" && cd "$output_dir" && pwd)"
tmpdir="$(mktemp -d "${output_dir}/.scan.XXXXXX")"
trap 'rm -rf "$tmpdir"' EXIT

trivy_bin="$(bash scripts/setup-trivy.sh)"
grype_bin="$(bash scripts/setup-grype.sh)"
trivy_version="$("$trivy_bin" --version | awk '$1 == "Version:" { print $2; exit }')"
grype_version="$("$grype_bin" version | awk '$1 == "Version:" { print $2; exit }')"
trivy_cache="${XDG_CACHE_HOME:-$HOME/.cache}/bunn-terminal/trivy-db"
mkdir -p "$trivy_cache"

spdx_sbom="dist/container/$(printf '%s' "$image_tag" | sed 's/[^A-Za-z0-9._-]/_/g').spdx.json"
cyclonedx_sbom="dist/container/$(printf '%s' "$image_tag" | sed 's/[^A-Za-z0-9._-]/_/g').cyclonedx.json"
archive_spdx_sbom="$(find dist -maxdepth 1 -type f -name 'bunn-terminal-runtime_*.tar.gz.spdx.json' -print -quit)"
archive_cyclonedx_sbom="$(find dist -maxdepth 1 -type f -name 'bunn-terminal-runtime_*.tar.gz.cyclonedx.json' -print -quit)"
for sbom in "$spdx_sbom" "$cyclonedx_sbom" "$archive_spdx_sbom" "$archive_cyclonedx_sbom"; do
  if [[ -z "$sbom" ]]; then
    echo "Expected release archive SPDX and CycloneDX SBOMs are missing (run build-release-binary.sh first)" >&2
    exit 1
  fi
  if [[ ! -s "$sbom" ]]; then
    echo "Expected SBOM is missing: $sbom (run build-release-binary.sh and validate-container.sh first)" >&2
    exit 1
  fi
done

if ! TRIVY_CHECK_FOR_APP_UPDATE=false "$trivy_bin" image \
  --cache-dir "$trivy_cache" \
  --scanners vuln,secret \
  --image-config-scanners misconfig,secret \
  --format json --output "${tmpdir}/trivy-image.json" "$image_tag"; then
  echo "Trivy image scan execution failed; no findings policy was evaluated" >&2
  exit 1
fi

if ! TRIVY_CHECK_FOR_APP_UPDATE=false "$trivy_bin" image \
  --cache-dir "$trivy_cache" \
  --scanners vuln \
  --format sarif --output "${tmpdir}/trivy-image.sarif" "$image_tag"; then
  echo "Trivy image SARIF scan execution failed" >&2
  exit 1
fi

if ! TRIVY_CHECK_FOR_APP_UPDATE=false "$trivy_bin" fs \
  --cache-dir "$trivy_cache" \
  --skip-dirs .git --skip-dirs dist --skip-dirs bin \
  --scanners misconfig,secret \
  --format json --output "${tmpdir}/trivy-filesystem.json" .; then
  echo "Trivy source/configuration scan execution failed; no findings policy was evaluated" >&2
  exit 1
fi

if ! TRIVY_CHECK_FOR_APP_UPDATE=false "$trivy_bin" fs \
  --cache-dir "$trivy_cache" \
  --skip-dirs .git --skip-dirs dist --skip-dirs bin \
  --scanners misconfig,secret \
  --format sarif --output "${tmpdir}/trivy-filesystem.sarif" .; then
  echo "Trivy source/configuration SARIF scan execution failed" >&2
  exit 1
fi

if ! GRYPE_CHECK_FOR_APP_UPDATE=false "$grype_bin" \
  --output json "sbom:${spdx_sbom}" >"${tmpdir}/grype-spdx.json"; then
  echo "Grype SPDX SBOM scan execution failed; no findings policy was evaluated" >&2
  exit 1
fi

if ! GRYPE_CHECK_FOR_APP_UPDATE=false "$grype_bin" \
  --output json "sbom:${cyclonedx_sbom}" >"${tmpdir}/grype-cyclonedx.json"; then
  echo "Grype CycloneDX SBOM scan execution failed; no findings policy was evaluated" >&2
  exit 1
fi

if ! GRYPE_CHECK_FOR_APP_UPDATE=false "$grype_bin" \
  --output json "sbom:${archive_spdx_sbom}" >"${tmpdir}/grype-archive-spdx.json"; then
  echo "Grype release archive SPDX scan execution failed; no findings policy was evaluated" >&2
  exit 1
fi

if ! GRYPE_CHECK_FOR_APP_UPDATE=false "$grype_bin" \
  --output json "sbom:${archive_cyclonedx_sbom}" >"${tmpdir}/grype-archive-cyclonedx.json"; then
  echo "Grype release archive CycloneDX scan execution failed; no findings policy was evaluated" >&2
  exit 1
fi

if ! GRYPE_CHECK_FOR_APP_UPDATE=false "$grype_bin" \
  --output sarif "sbom:${spdx_sbom}" >"${tmpdir}/grype-image.sarif"; then
  echo "Grype image SARIF scan execution failed" >&2
  exit 1
fi

if ! GRYPE_CHECK_FOR_APP_UPDATE=false "$grype_bin" \
  --output sarif "sbom:${archive_spdx_sbom}" >"${tmpdir}/grype-archive.sarif"; then
  echo "Grype release archive SARIF scan execution failed" >&2
  exit 1
fi

python3 scripts/security-reports.py \
  --trivy-image "${tmpdir}/trivy-image.json" \
  --trivy-image-sarif "${tmpdir}/trivy-image.sarif" \
  --trivy-filesystem "${tmpdir}/trivy-filesystem.json" \
  --trivy-filesystem-sarif "${tmpdir}/trivy-filesystem.sarif" \
  --grype-spdx "${tmpdir}/grype-spdx.json" \
  --grype-cyclonedx "${tmpdir}/grype-cyclonedx.json" \
  --grype-archive-spdx "${tmpdir}/grype-archive-spdx.json" \
  --grype-archive-cyclonedx "${tmpdir}/grype-archive-cyclonedx.json" \
  --grype-image-sarif "${tmpdir}/grype-image.sarif" \
  --grype-archive-sarif "${tmpdir}/grype-archive.sarif" \
  --output-dir "$output_dir" \
  --trivy-version "$trivy_version" \
  --grype-version "$grype_version" \
  --threshold "${BUNN_SECURITY_SEVERITY:-CRITICAL,HIGH}"
