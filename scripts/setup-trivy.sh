#!/usr/bin/env bash
set -euo pipefail

readonly trivy_version="0.77.0"
readonly trivy_sha256="c9504e6ff8184b91e8e7266c84ad8538f76347f1e5488e07cb083855883cd9a6"
readonly trivy_asset="trivy_${trivy_version}_Linux-64bit.tar.gz"

if [[ "$(uname -s)" != "Linux" || "$(uname -m)" != "x86_64" ]]; then
  echo "Pinned Trivy setup currently supports Linux/amd64 only" >&2
  exit 1
fi

for command_name in curl sha256sum tar awk install mktemp; do
  if ! command -v "$command_name" >/dev/null 2>&1; then
    echo "Required command not found: $command_name" >&2
    exit 1
  fi
done

cache_root="${XDG_CACHE_HOME:-$HOME/.cache}"
install_dir="${cache_root}/bunn-terminal/trivy/${trivy_version}"
trivy_bin="${install_dir}/trivy"

version_of() {
  "$1" --version | awk '$1 == "Version:" { print $2; exit }'
}

if [[ ! -x "$trivy_bin" ]] || [[ "$(version_of "$trivy_bin")" != "$trivy_version" ]]; then
  mkdir -p "$install_dir"
  tmpdir="$(mktemp -d "${install_dir}/.tmp.XXXXXX")"
  trap 'rm -rf "$tmpdir"' EXIT
  archive="${tmpdir}/${trivy_asset}"
  curl --fail --silent --show-error --location \
    "https://github.com/aquasecurity/trivy/releases/download/v${trivy_version}/${trivy_asset}" \
    --output "$archive"
  printf '%s  %s\n' "$trivy_sha256" "$archive" | sha256sum --check - >&2
  tar -xzf "$archive" -C "$tmpdir" trivy
  install -m 0755 "${tmpdir}/trivy" "${tmpdir}/trivy.new"
  mv -f "${tmpdir}/trivy.new" "$trivy_bin"
fi

actual_version="$(version_of "$trivy_bin")"
if [[ "$actual_version" != "$trivy_version" ]]; then
  echo "Expected Trivy ${trivy_version}, found ${actual_version:-unknown}" >&2
  exit 1
fi

printf '%s\n' "$trivy_bin"
