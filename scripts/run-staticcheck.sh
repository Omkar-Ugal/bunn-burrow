#!/usr/bin/env bash
set -euo pipefail

readonly staticcheck_version="v0.8.2"
repo_root="$(cd "$(dirname "$0")/.." && pwd)"
output_dir="${1:-$repo_root/dist/static-analysis}"
mkdir -p "$output_dir"

cd "$repo_root"
report="${output_dir%/}/staticcheck.json"

printf 'Running Staticcheck %s...\n' "$staticcheck_version"
set +e
GOWORK=off go run "honnef.co/go/tools/cmd/staticcheck@${staticcheck_version}" \
  -fail='SA5*' -f json ./... >"$report"
staticcheck_status=$?
set -e

if ! python3 -c '
import json
import sys

with open(sys.argv[1], encoding="utf-8") as report:
    for line in report:
        if line.strip():
            json.loads(line)
' "$report"; then
  echo "Staticcheck did not produce valid JSON: $report" >&2
  exit 1
fi

if [[ "$staticcheck_status" -ne 0 ]]; then
  echo "Staticcheck reported blocking findings; JSON report saved to $report" >&2
  exit "$staticcheck_status"
fi

printf 'Staticcheck report: %s\n' "$report"
