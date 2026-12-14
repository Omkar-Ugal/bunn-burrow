
#!/usr/bin/env bash
set -euo pipefail

readonly staticcheck_version="v0.8.2"
repo_root="$(cd "$(dirname "$0")/.." && pwd)"
output_dir="${1:-$repo_root/dist/static-analysis}"

mkdir -p "$output_dir"
output_dir="$(cd "$output_dir" && pwd)"

run_staticcheck() {
  local module_dir="$1"
  local report="$2"
  local status

  printf '\nRunning Staticcheck %s in %s...\n' \
    "$staticcheck_version" "$module_dir"

  set +e
  (
    cd "$repo_root/$module_dir"
    GOWORK=off go run \
      "honnef.co/go/tools/cmd/staticcheck@${staticcheck_version}" \
      -fail='SA5*' -f json ./...
  ) > "$report"
  status=$?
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
    return 1
  fi

  if [[ "$status" -ne 0 ]]; then
    echo "Staticcheck reported blocking findings; report: $report" >&2
    return "$status"
  fi

  printf 'Staticcheck report: %s\n' "$report"
}

overall_status=0

run_staticcheck "." "$output_dir/bunn-terminal.json" || overall_status=1
run_staticcheck "guest-agent" "$output_dir/guest-agent.json" || overall_status=1

exit "$overall_status"
