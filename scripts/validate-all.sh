#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo_root"

goreleaser_bin="$(bash scripts/setup-goreleaser.sh)"
actionlint_bin="$(bash scripts/setup-actionlint.sh)"
export PATH="$(dirname "$goreleaser_bin"):$(dirname "$actionlint_bin"):$PATH"

printf 'Checking GitHub Actions workflows...\n'
"$actionlint_bin" .github/workflows/*.yml

printf 'Checking shell syntax and Python tests...\n'
bash -n scripts/*.sh
python3 -m unittest discover -s scripts/tests -v
python3 scripts/validate-doc-links.py

printf 'Running shared Go validation...\n'
bash scripts/validate-go.sh

printf 'Running static analysis...\n'
bash scripts/run-staticcheck.sh dist/static-analysis

printf 'Checking Dockerfile configuration...\n'
docker buildx build --check --platform linux/amd64 .

printf 'Validating GoReleaser, local image and SBOMs...\n'
bash scripts/validate-release.sh

mkdir -p dist
GOWORK=off go test -coverprofile=dist/coverage.out ./...

printf 'Scanning the validated local image and source/configuration...\n'
bash scripts/scan-container.sh bunn-terminal:validation

printf 'Coverage report: %s/dist/coverage.out\n' "$repo_root"
