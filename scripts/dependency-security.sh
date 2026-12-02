#!/bin/sh
# Explicit operator-run commands; scanners/lock tools must already be installed.
set -eu
cd "$(dirname "$0")/.."
need() { command -v "$1" >/dev/null 2>&1 || { echo "Required tool missing: $1 (install an approved pinned version)" >&2; exit 1; }; }
case "${1:-}" in
 lock)
  need pip-compile
  mkdir -p locks
  for file in requirements-langgraph.txt requirements-model-lab-core.txt requirements-model-lab.txt; do
   pip-compile --generate-hashes --resolver=backtracking --output-file "locks/${file%.txt}.lock" "$file"
  done
  (cd extension && npm install --package-lock-only --ignore-scripts)
  ;;
 audit)
  need govulncheck; need pip-audit; need npm
  for file in requirements-langgraph requirements-model-lab-core requirements-model-lab; do
   test -s "locks/$file.lock" || { echo "Missing locks/$file.lock; run make dependency-lock" >&2; exit 1; }
  done
  test -s extension/package-lock.json || { echo 'Missing extension/package-lock.json; run make dependency-lock' >&2; exit 1; }
  govulncheck ./...
  for file in requirements-langgraph requirements-model-lab-core requirements-model-lab; do
   pip-audit --require-hashes --no-deps -r "locks/$file.lock"
  done
  (cd extension && npm audit --package-lock-only)
  ;;
 *) echo 'Usage: dependency-security.sh lock|audit' >&2; exit 2;;
esac
