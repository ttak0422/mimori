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
MIMORI_CODEX_TEST=1 go test -count=1 -run '^TestCodexReviewAppServer$' ./internal/runtime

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

stage='Claude Code review'
echo "Running $stage probes"
platform=$(node -e '
  const musl = process.platform === "linux" && !process.report.getReport().header.glibcVersionRuntime
  console.log(process.platform + "-" + process.arch + (musl ? "-musl" : ""))
')
MIMORI_CODEX_TEST=1 \
MIMORI_TEST_CLAUDE_BRIDGE="$tmp/claude/bridge.js" \
MIMORI_TEST_CLAUDE_CLI="$tmp/claude/node_modules/@anthropic-ai/claude-agent-sdk-$platform/claude" \
  go test -count=1 -run '^Test(ClaudeReviewSDK|CrossProviderReviewCLIs)$' ./internal/runtime
