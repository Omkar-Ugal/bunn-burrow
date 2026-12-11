#!/usr/bin/env bash
set -euo pipefail

readonly grype_version="0.122.1"
readonly grype_sha256="f1ba7e2917ee1395618de20a98da0aa7c0fb1788927797651047c50502a37538"
readonly grype_asset="grype_${grype_version}_linux_amd64.tar.gz"

if [[ "$(uname -s)" != "Linux" || "$(uname -m)" != "x86_64" ]]; then
  echo "Pinned Grype setup currently supports Linux/amd64 only" >&2
  exit 1
fi

for command_name in curl sha256sum tar awk install mktemp; do
  if ! command -v "$command_name" >/dev/null 2>&1; then
    echo "Required command not found: $command_name" >&2
    exit 1
  fi
done

cache_root="${XDG_CACHE_HOME:-$HOME/.cache}"
install_dir="${cache_root}/bunn-terminal/grype/${grype_version}"
grype_bin="${install_dir}/grype"

version_of() {
  "$1" version | awk '$1 == "Version:" { print $2; exit }'
}

if [[ ! -x "$grype_bin" ]] || [[ "$(version_of "$grype_bin")" != "$grype_version" ]]; then
  mkdir -p "$install_dir"
  tmpdir="$(mktemp -d "${install_dir}/.tmp.XXXXXX")"
  trap 'rm -rf "$tmpdir"' EXIT
  archive="${tmpdir}/${grype_asset}"
  curl --fail --silent --show-error --location \
    "https://github.com/anchore/grype/releases/download/v${grype_version}/${grype_asset}" \
    --output "$archive"
  printf '%s  %s\n' "$grype_sha256" "$archive" | sha256sum --check - >&2
  tar -xzf "$archive" -C "$tmpdir" grype
  install -m 0755 "${tmpdir}/grype" "${tmpdir}/grype.new"
  mv -f "${tmpdir}/grype.new" "$grype_bin"
fi

actual_version="$(version_of "$grype_bin")"
if [[ "$actual_version" != "$grype_version" ]]; then
  echo "Expected Grype ${grype_version}, found ${actual_version:-unknown}" >&2
  exit 1
fi

printf '%s\n' "$grype_bin"
