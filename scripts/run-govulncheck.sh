#!/usr/bin/env bash
set -euo pipefail

readonly govulncheck_version="v1.11.0"
repo_root="$(cd "$(dirname "$0")/.." && pwd)"
output_dir="${1:-$repo_root/dist/go-security}"
mkdir -p "$output_dir"
output_dir="$(cd "$output_dir" && pwd)"
tool_dir="$(mktemp -d)"
trap 'rm -rf "$tool_dir"' EXIT

# Install outside either project module, using Go's module checksum verification.
(cd "$tool_dir" && GOBIN="$tool_dir" GOWORK=off GOTOOLCHAIN=local go install "golang.org/x/vuln/cmd/govulncheck@${govulncheck_version}")

scan() {
  local module_dir="$1" report="$2"
  printf '\nScanning %s with govulncheck %s\n' "$module_dir" "$govulncheck_version"
  (
    cd "$repo_root/$module_dir" || exit 1
    GOWORK=off GOTOOLCHAIN=local GOOS=linux GOARCH=amd64 CGO_ENABLED=0 \
      "$tool_dir/govulncheck" ./...
  ) 2>&1 | tee "$output_dir/$report"
}

# Run both even if the first module reports a vulnerability or scanner error.
status=0
scan . bunn-terminal.txt || status=1
scan guest-agent guest-agent.txt || status=1
exit "$status"
