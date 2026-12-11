#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."

bash scripts/build-release-binary.sh
bash scripts/validate-container.sh
