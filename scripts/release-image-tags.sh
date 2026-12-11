#!/usr/bin/env bash
set -euo pipefail

if [[ "$#" -ne 1 ]]; then
  echo "Usage: $0 vMAJOR.MINOR.PATCH[-PRERELEASE]" >&2
  exit 2
fi

release_tag="$1"
identifier='(0|[1-9][0-9]*|[0-9A-Za-z-]*[A-Za-z-][0-9A-Za-z-]*)'
prerelease="(${identifier})(\.${identifier})*"
build_metadata='[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*'
semver="^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-${prerelease})?(\+${build_metadata})?$"
if [[ ! "$release_tag" =~ $semver ]]; then
  echo "Release tag must be vMAJOR.MINOR.PATCH with valid optional prerelease/build metadata" >&2
  exit 2
fi

version="${release_tag#v}"
docker_version="${version//+/_}"
if [[ "${#docker_version}" -gt 128 ]]; then
  echo "Version tag exceeds the 128-character container tag limit" >&2
  exit 2
fi
core_version="${version%%[-+]*}"
precedence_version="${version%%+*}"
major="${core_version%%.*}"
minor="${core_version%.*}"

if [[ "$precedence_version" != *-* ]]; then
  printf '%s\n' "$docker_version" "$minor" "$major" latest
else
  printf '%s\n' "$docker_version"
fi
