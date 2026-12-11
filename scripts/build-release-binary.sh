#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo_root"

goreleaser_bin="$(bash scripts/setup-goreleaser.sh)"
syft_bin="$(bash scripts/setup-syft.sh)"
export PATH="$(dirname "$goreleaser_bin"):$(dirname "$syft_bin"):$PATH"

"$goreleaser_bin" check --config .goreleaser.yaml
"$goreleaser_bin" release --config .goreleaser.yaml --snapshot --clean
bash scripts/verify-release-artifacts.sh dist
