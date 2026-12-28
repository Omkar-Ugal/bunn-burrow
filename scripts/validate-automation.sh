#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo_root"

actionlint_bin="$(bash scripts/setup-actionlint.sh)"
"$actionlint_bin" .github/workflows/*.yml

for script in scripts/*.sh; do
  bash -n "$script"
done
python3 -m unittest discover -s scripts/tests -v
python3 scripts/validate-doc-links.py
