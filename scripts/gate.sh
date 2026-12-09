#!/usr/bin/env bash
# Quality gate: the same commands locally and in CI.
#   scripts/gate.sh fast   go vet + unit tests (end-to-end tests skip under -short), ~10-20 s
#   scripts/gate.sh full   fast + the end-to-end suite (self-test, sandbox server) + the
#                          browser suite (Playwright, WebKit with the iPhone preset)
# Needs go, git and tmux; "full" also needs node/npm (browsers are installed on first run).
set -euo pipefail
export GOTOOLCHAIN=local
cd "$(dirname "$0")/.."

tier="${1:-}"
case "$tier" in
  fast | full) ;;
  *) echo "usage: scripts/gate.sh fast|full" >&2; exit 2 ;;
esac

step() { printf '\n==> %s\n' "$*"; }

step "go vet ./..."
go vet ./...
step "go test -short ./..."
go test -short ./...

if [[ "$tier" == full ]]; then
  step "go test ./tests/... (end-to-end)"
  go test -count=1 ./tests/...
  step "browser suite (tests/browser)"
  cd tests/browser
  npm ci --no-audit --no-fund
  npx playwright install webkit
  npx playwright test
fi
step "gate $tier: passed"
