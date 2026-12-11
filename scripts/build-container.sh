#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo_root"

if [[ "$#" -gt 1 ]]; then
  echo "Usage: $0 [image-tag]" >&2
  exit 2
fi

image_tag="${1:-bunn-terminal:local}"

if ! command -v docker >/dev/null 2>&1; then
  echo "Docker CLI is required to build the container image" >&2
  exit 1
fi
if ! docker buildx version >/dev/null 2>&1; then
  echo "Docker Buildx is required to build the container image" >&2
  exit 1
fi
if ! docker info >/dev/null 2>&1; then
  echo "Docker daemon is unavailable or inaccessible" >&2
  exit 1
fi

version="${VERSION:-${GITHUB_REF_NAME:-}}"
if [[ -z "$version" ]]; then
  if version="$(git describe --tags --always --dirty 2>/dev/null)"; then
    :
  else
    version="0.0.0-local"
  fi
fi
version="${version#v}"

if [[ -n "${GIT_COMMIT:-}" ]]; then
  commit="$GIT_COMMIT"
elif commit="$(git rev-parse --short=12 HEAD 2>/dev/null)"; then
  :
else
  commit="unknown"
fi

build_date="${BUILD_DATE:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}"

docker buildx build \
  --platform linux/amd64 \
  --load \
  --file Dockerfile \
  --tag "$image_tag" \
  --build-arg "VERSION=$version" \
  --build-arg "GIT_COMMIT=$commit" \
  --build-arg "BUILD_DATE=$build_date" \
  .

printf 'Built local image %s (version=%s commit=%s build_date=%s)\n' \
  "$image_tag" "$version" "$commit" "$build_date"
