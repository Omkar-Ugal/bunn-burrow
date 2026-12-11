#!/usr/bin/env bash
set -euo pipefail

readonly syft_version="1.57.2"
readonly syft_sha256="ad92bd3ec1b94a3df01d4d0aec199afa9c42b72e86da436ff5f837914d32706b"
readonly syft_asset="syft_${syft_version}_linux_amd64.tar.gz"

if [[ "$(uname -s)" != "Linux" || "$(uname -m)" != "x86_64" ]]; then
  echo "Pinned Syft setup currently supports Linux/amd64 only" >&2
  exit 1
fi

for command_name in curl sha256sum tar awk; do
  if ! command -v "$command_name" >/dev/null 2>&1; then
    echo "Required command not found: $command_name" >&2
    exit 1
  fi
done

cache_root="${XDG_CACHE_HOME:-$HOME/.cache}"
install_dir="${cache_root}/bunn-terminal/syft/${syft_version}"
syft_bin="${install_dir}/syft"
archive="${install_dir}/${syft_asset}"

version_of() {
  SYFT_CHECK_FOR_APP_UPDATE=false "$1" version |
    awk '$1 == "Version:" { print $2; exit }'
}

if [[ ! -x "$syft_bin" ]] || [[ "$(version_of "$syft_bin")" != "$syft_version" ]]; then
  mkdir -p "$install_dir"
  curl --fail --silent --show-error --location \
    "https://github.com/anchore/syft/releases/download/v${syft_version}/${syft_asset}" \
    --output "$archive"
  printf '%s  %s\n' "$syft_sha256" "$archive" | sha256sum --check - >&2
  tar -xzf "$archive" -C "$install_dir" syft
  chmod 0755 "$syft_bin"
  rm -f "$archive"
fi

actual_version="$(version_of "$syft_bin")"
if [[ "$actual_version" != "$syft_version" ]]; then
  echo "Expected Syft ${syft_version}, found ${actual_version:-unknown}" >&2
  exit 1
fi

printf '%s\n' "$syft_bin"
