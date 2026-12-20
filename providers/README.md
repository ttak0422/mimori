# Harness adapters

The [Mimori daemon](../internal/runtime/providers.go) runs one turn per
submitted message. It keeps the harness's native ID in `threads.json` even
when `history = false`. The next turn uses that ID to resume the conversation.
Closing the editor leaves an active turn running. Stopping a turn requests
an interrupt and invalidates outstanding decisions.

## Codex

The daemon starts [`codex app-server`](../internal/codex/stdio.go) over stdio
in the thread's working directory. Codex reads its configuration, including
`CODEX_HOME` and any environment keys required by the configured provider.
Mimori leaves authentication, provider and model selection to Codex.

The daemon initializes the connection, calls `thread/start` or
`thread/resume` and sends `turn/start`. It closes the server when the turn
ends. The server uses `workspace-write` with `on-request` approvals. Mimori
enables user questions in default mode for this process.

Command approvals show the request. File approvals show the latest matching
patch for the thread, turn and item. Mimori declines missing, ambiguous,
oversized or superseded patches. A changed patch requires a new decision.

## Claude Code

The daemon starts a [Node 24 bridge](claude/bridge.js) over stdio in the
thread's working directory. The bridge uses the [Claude Agent SDK](claude/bedrock.js)
with the installed `claude` executable. Claude Code reads user settings and
the daemon's environment. To use Bedrock, configure it in Claude Code and
select Claude Code in Mimori.

The bridge opens one SDK query, passing `resume` for an existing session.
It closes the query after the result. A successful result supplies the
answer if the SDK sent no earlier text. Project settings and automatic MCP
discovery are disabled.

The SDK uses its default permission mode. Tool requests that require approval
go through `canUseTool`. Only an explicit approval allows the request.
`AskUserQuestion` collects answers separately.

## Earlier v2 threads

Codex threads and saved Codex selections continue to work unchanged.
Two older Claude adapters remain available for existing conversations only.
If either was your saved default, the next new draft asks you to choose a
harness. Cancelling keeps the old preference.

- `claude` checks the installed CLI's first-party login with
  `claude auth status --json`. It forwards `HOME`, `PATH` and an optional
  absolute `CLAUDE_CONFIG_DIR`.
- `bedrock` uses the SDK's bundled executable, a separate configuration
  directory, selected AWS settings, `AWS_REGION` and `MIMORI_BEDROCK_MODEL`.

Both legacy adapters ignore user and project settings. Neither falls back
to another connection.

## Verification

Run these commands from the repository root. The tests use local endpoints
and temporary homes. They do not verify live accounts, billing or organization
policies.

| Harness | Command | Coverage |
| --- | --- | --- |
| Codex | `MIMORI_CODEX_TEST=1 go test -count=1 ./internal/codex` | Installed CLI, local model endpoint, interruption and resume |
| Claude Code | `(cd providers/claude && npm ci --ignore-scripts && npm test)` | Node 24, real SDK, CLI fixtures and a local Bedrock endpoint |
