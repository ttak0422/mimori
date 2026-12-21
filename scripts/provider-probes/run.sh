#!/bin/sh
set -eu
cd "$(dirname "$0")/../.."

stage='Codex app server'
tmp=
cleanup() {
  if [ "$?" -ne 0 ]; then
    echo "$stage probes failed" >&2
  fi
  if [ -n "$tmp" ]; then
    rm -rf "$tmp"
  fi
}
trap cleanup EXIT

echo "Running $stage probes"
MIMORI_CODEX_TEST=1 go test -count=1 ./internal/codex

stage='Claude Code and Bedrock'
echo "Running $stage probes"
tmp=$(mktemp -d)
# Keep the generated CommonJS CLI fixtures outside the ES module package.
mkdir "$tmp/claude"
cp providers/claude/*.js providers/claude/package.json providers/claude/package-lock.json "$tmp/claude/"
(
  cd "$tmp/claude"
  npm ci --ignore-scripts --no-audit --no-fund --prefer-offline
  env -i HOME="$tmp" TMPDIR="$tmp" PATH="$PATH" npm --offline test
)
