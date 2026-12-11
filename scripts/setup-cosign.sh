#!/usr/bin/env bash
set -euo pipefail

readonly cosign_version="3.1.6"
readonly cosign_sha256="318a99ade4156a0c4113aa983b46c0a0830fa7896a096c63121ee47b610a94c6"

if [[ "$(uname -s)" != "Linux" || "$(uname -m)" != "x86_64" ]]; then
  echo "Pinned Cosign setup currently supports Linux/amd64 only" >&2
  exit 1
fi

for command_name in curl sha256sum awk install mktemp; do
  if ! command -v "$command_name" >/dev/null 2>&1; then
    echo "Required command not found: $command_name" >&2
    exit 1
  fi
done

cache_root="${XDG_CACHE_HOME:-$HOME/.cache}"
install_dir="${cache_root}/bunn-terminal/cosign/${cosign_version}"
cosign_bin="${install_dir}/cosign"

version_of() {
  "$1" version 2>&1 | awk '$1 == "GitVersion:" { sub(/^v/, "", $2); print $2; exit }'
}

if [[ ! -x "$cosign_bin" ]] || [[ "$(version_of "$cosign_bin")" != "$cosign_version" ]]; then
  mkdir -p "$install_dir"
  tmpdir="$(mktemp -d "${install_dir}/.tmp.XXXXXX")"
  trap 'rm -rf "$tmpdir"' EXIT
  curl --fail --silent --show-error --location \
    "https://github.com/sigstore/cosign/releases/download/v${cosign_version}/cosign-linux-amd64" \
    --output "${tmpdir}/cosign"
  printf '%s  %s\n' "$cosign_sha256" "${tmpdir}/cosign" | sha256sum --check - >&2
  install -m 0755 "${tmpdir}/cosign" "${tmpdir}/cosign.new"
  mv -f "${tmpdir}/cosign.new" "$cosign_bin"
fi

actual_version="$(version_of "$cosign_bin")"
if [[ "$actual_version" != "$cosign_version" ]]; then
  echo "Expected Cosign ${cosign_version}, found ${actual_version:-unknown}" >&2
  exit 1
fi

printf '%s\n' "$cosign_bin"
