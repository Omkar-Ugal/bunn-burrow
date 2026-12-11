#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo_root"

if [[ "$#" -gt 1 ]]; then
  echo "Usage: $0 [image-tag]" >&2
  exit 2
fi

image_tag="${1:-bunn-terminal:validation}"
syft_bin="$(bash scripts/setup-syft.sh)"

bash scripts/build-container.sh "$image_tag"
python3 scripts/validate-container-image.py \
  "$image_tag" "$syft_bin" "$repo_root/dist/container"
