
#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo_root"

printf 'Checking Go formatting (the documented legacy exceptions remain unchanged)...\n'
unformatted="$(find . -type f -name '*.go' -not -path './vendor/*' -print0 | xargs -0 gofmt -l)"
unexpected_unformatted=""
while IFS= read -r file; do
  [[ -z "$file" ]] && continue
  case "${file#./}" in
    cli/helpers/vmm_config.go|cli/terminal.go|internal/storage/manager.go|pkg/disksize/disksize_test.go|pkg/protocol/protocol.go|vmm/config_test.go|vmm/state.go)
      ;;
    *)
      unexpected_unformatted+="${file}"$'\n'
      ;;
  esac
done <<<"$unformatted"

if [[ -n "$unexpected_unformatted" ]]; then
  printf 'Unexpected gofmt differences:\n%s' "$unexpected_unformatted" >&2
  exit 1
fi

printf '\n=== Bunn Terminal: Go module validation ===\n'

printf 'Checking root module consistency...\n'
GOWORK=off go mod tidy -diff

printf 'Running root go vet and unit tests...\n'
GOWORK=off go vet ./...
GOWORK=off go test ./...

printf 'Running root race tests...\n'
GOWORK=off go test -race ./...

printf 'Building Bunn CLI...\n'
GOWORK=off go build -o /dev/null ./cmd/bunn
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOWORK=off \
  go build -o /dev/null ./cmd/bunn

printf '\n=== Guest Agent: Go module validation ===\n'

(
  cd "$repo_root/guest-agent"

  printf 'Checking Guest Agent module consistency...\n'
  GOWORK=off go mod tidy -diff

  printf 'Running Guest Agent go vet and unit tests...\n'
  GOWORK=off go vet ./...
  GOWORK=off go test ./...

  printf 'Running Guest Agent race tests...\n'
  GOWORK=off go test -race ./...

  printf 'Building static Linux/amd64 Guest Agent...\n'
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOWORK=off \
    go build -trimpath -o /dev/null ./cmd/guest-agent
)

printf '\nAll Go module validations passed.\n'
