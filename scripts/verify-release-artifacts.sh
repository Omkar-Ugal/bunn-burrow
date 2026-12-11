#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "$0")/.." && pwd)"
dist_dir="${1:-$repo_root/dist}"
cd "$repo_root"

python3 scripts/validate-sboms.py "$dist_dir"

archive="$(find "$dist_dir" -maxdepth 1 -type f -name 'bunn-terminal-runtime_*_linux_amd64.tar.gz' -print -quit)"
if [[ -z "$archive" ]]; then
  echo "GoReleaser did not create a Linux/amd64 release archive" >&2
  exit 1
fi

archive_name="$(basename "$archive")"
expected_version="${archive_name#bunn-terminal-runtime_}"
expected_version="${expected_version%_linux_amd64.tar.gz}"
checksums="${dist_dir}/bunn-terminal-runtime_${expected_version}_checksums.txt"
if [[ ! -s "$checksums" ]]; then
  echo "GoReleaser checksum manifest is missing: $checksums" >&2
  exit 1
fi
(
  cd "$dist_dir"
  sha256sum --check "$(basename "$checksums")"
)

tmpdir="$(mktemp -d)"
trap 'rm -rf "$tmpdir"' EXIT
tar -xzf "$archive" -C "$tmpdir"
binary="$(find "$tmpdir" -type f -name bunn -print -quit)"
if [[ -z "$binary" ]]; then
  echo "Release archive does not contain the bunn executable" >&2
  exit 1
fi

file_info="$(file "$binary")"
if [[ ! "$file_info" =~ ELF[[:space:]]64-bit.*x86-64 ]]; then
  echo "Expected a Linux/amd64 ELF binary, got: $file_info" >&2
  exit 1
fi

version_output="$("$binary" --version)"
if [[ "$version_output" != *"$expected_version"* ]]; then
  echo "Binary version metadata does not match archive version $expected_version" >&2
  printf '%s\n' "$version_output" >&2
  exit 1
fi
if [[ -n "${GITHUB_SHA:-}" && "$version_output" != *"${GITHUB_SHA:0:7}"* ]]; then
  echo "Binary version metadata does not identify source commit $GITHUB_SHA" >&2
  printf '%s\n' "$version_output" >&2
  exit 1
fi

printf 'Validated release binary: %s\n%s\n' "$file_info" "$version_output"
