#!/usr/bin/env bash
set -euo pipefail

readonly goreleaser_version="2.20.6"
readonly goreleaser_sha256="73322553fcadde34cb79b8f889d97f08065d9eb33d54aa99a14500fd3c3def02"
readonly goreleaser_asset="goreleaser_Linux_x86_64.tar.gz"

if [[ "$(uname -s)" != "Linux" || "$(uname -m)" != "x86_64" ]]; then
  echo "Pinned GoReleaser setup currently supports Linux/amd64 only" >&2
  exit 1
fi

for command_name in curl sha256sum tar awk install mktemp; do
  if ! command -v "$command_name" >/dev/null 2>&1; then
    echo "Required command not found: $command_name" >&2
    exit 1
  fi
done

cache_root="${XDG_CACHE_HOME:-$HOME/.cache}"
install_dir="${cache_root}/bunn-terminal/goreleaser/${goreleaser_version}"
goreleaser_bin="${install_dir}/goreleaser"

version_of() {
  "$1" --version | awk '$1 == "GitVersion:" { print $2; exit }'
}

if [[ ! -x "$goreleaser_bin" ]] || [[ "$(version_of "$goreleaser_bin")" != "$goreleaser_version" ]]; then
  mkdir -p "$install_dir"
  tmpdir="$(mktemp -d "${install_dir}/.tmp.XXXXXX")"
  trap 'rm -rf "$tmpdir"' EXIT
  archive="${tmpdir}/${goreleaser_asset}"
  curl --fail --silent --show-error --location \
    "https://github.com/goreleaser/goreleaser/releases/download/v${goreleaser_version}/${goreleaser_asset}" \
    --output "$archive"
  printf '%s  %s\n' "$goreleaser_sha256" "$archive" | sha256sum --check - >&2
  tar -xzf "$archive" -C "$tmpdir" goreleaser
  install -m 0755 "${tmpdir}/goreleaser" "${tmpdir}/goreleaser.new"
  mv -f "${tmpdir}/goreleaser.new" "$goreleaser_bin"
fi

actual_version="$(version_of "$goreleaser_bin")"
if [[ "$actual_version" != "$goreleaser_version" ]]; then
  echo "Expected GoReleaser ${goreleaser_version}, found ${actual_version:-unknown}" >&2
  exit 1
fi

printf '%s\n' "$goreleaser_bin"
