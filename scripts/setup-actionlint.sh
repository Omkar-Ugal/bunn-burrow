#!/usr/bin/env bash
set -euo pipefail

readonly actionlint_version="1.7.12"
readonly actionlint_sha256="8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8"
readonly actionlint_asset="actionlint_${actionlint_version}_linux_amd64.tar.gz"

if [[ "$(uname -s)" != "Linux" || "$(uname -m)" != "x86_64" ]]; then
  echo "Pinned actionlint setup currently supports Linux/amd64 only" >&2
  exit 1
fi

for command_name in curl sha256sum tar awk install mktemp; do
  if ! command -v "$command_name" >/dev/null 2>&1; then
    echo "Required command not found: $command_name" >&2
    exit 1
  fi
done

cache_root="${XDG_CACHE_HOME:-$HOME/.cache}"
install_dir="${cache_root}/bunn-terminal/actionlint/${actionlint_version}"
actionlint_bin="${install_dir}/actionlint"

version_of() {
  "$1" -version | awk 'NR == 1 { print $1; exit }'
}

if [[ ! -x "$actionlint_bin" ]] || [[ "$(version_of "$actionlint_bin")" != "$actionlint_version" ]]; then
  mkdir -p "$install_dir"
  tmpdir="$(mktemp -d "${install_dir}/.tmp.XXXXXX")"
  trap 'rm -rf "$tmpdir"' EXIT
  archive="${tmpdir}/${actionlint_asset}"
  curl --fail --silent --show-error --location \
    "https://github.com/rhysd/actionlint/releases/download/v${actionlint_version}/${actionlint_asset}" \
    --output "$archive"
  printf '%s  %s\n' "$actionlint_sha256" "$archive" | sha256sum --check - >&2
  tar -xzf "$archive" -C "$tmpdir" actionlint
  install -m 0755 "${tmpdir}/actionlint" "${tmpdir}/actionlint.new"
  mv -f "${tmpdir}/actionlint.new" "$actionlint_bin"
fi

actual_version="$(version_of "$actionlint_bin")"
if [[ "$actual_version" != "$actionlint_version" ]]; then
  echo "Expected actionlint ${actionlint_version}, found ${actual_version:-unknown}" >&2
  exit 1
fi

printf '%s\n' "$actionlint_bin"
