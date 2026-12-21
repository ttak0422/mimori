# Harness adapters

The [Mimori daemon](../internal/runtime/runtime.go) runs one turn per
submitted message. It keeps the harness's native ID in `threads.json` even
when `history = false`. Each turn has its own approvals, questions and
interrupt handling. Closing the editor leaves active turns running.

The daemon releases a harness after two minutes without active turns.
Waiting for a decision counts as active. After a disconnect or idle release,
the next explicit send starts a new process and resumes the saved session.
Mimori never replays a partially delivered message or decision.

## Codex

The daemon starts [`codex app-server`](../internal/codex/stdio.go) over stdio
in the thread's working directory. Codex reads its configuration, including
`CODEX_HOME` and any environment keys required by the configured provider.
Mimori leaves authentication, provider and model selection to Codex.

Within a daemon, [one server](../internal/runtime/codex_server.go) handles
concurrent threads with the same working directory and filesystem identity.
Mimori initializes the server once and calls `thread/start` or `thread/resume`
when loading a thread. Later sends use `turn/start` directly. The daemon routes
replies by request ID and events by thread and turn ID. Interrupting a turn
targets that turn alone. A broken shared connection can disconnect all its
active threads.

The server uses `workspace-write` with `on-request` approvals. Mimori enables
user questions in default mode. Command approvals show the request.
File approvals show the latest matching patch for the thread, turn and
item. Mimori declines missing, ambiguous,
oversized or superseded patches. A changed patch requires a new decision.

## Claude Code

The daemon starts a [Node 24 bridge](claude/bridge.js) over stdio in the
thread's working directory. The bridge uses the [Claude Agent SDK](claude/bedrock.js)
with the installed `claude` executable. Claude Code reads user settings and
the daemon's environment. To use Bedrock, configure it in Claude Code and
select Claude Code in Mimori.

Each [thread](../internal/runtime/claude.go) keeps its own bridge and CLI.
The bridge opens one SDK query with streaming input and passes `resume` when
reopening a saved session. After a successful result, the next turn goes to
the same query. Run IDs keep late events and answers out of subsequent turns.
An interruption or failure releases the bridge.

The SDK uses its default permission mode. Project settings and automatic MCP
discovery are disabled. Tool requests that require approval go through
`canUseTool`. Only an explicit approval allows the request.
`AskUserQuestion` collects answers separately.

## Earlier v2 threads

Codex threads and saved Codex selections continue to work unchanged.
Two older Claude adapters still launch once per turn for existing conversations.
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

Run `sh scripts/provider-probes/run.sh` from the repository root for
[both suites](../scripts/provider-probes/README.md) with a temporary npm
install, or run either command below. The tests use local endpoints
and temporary homes. They do not verify live accounts, billing or organization
policies.

| Harness | Command | Coverage |
| --- | --- | --- |
| Codex | `MIMORI_CODEX_TEST=1 go test -count=1 ./internal/codex` | Installed CLI, local model endpoint, interruption and resume |
| Claude Code | `(cd providers/claude && npm ci --ignore-scripts && npm test)` | Node 24, real SDK, CLI fixtures and a local Bedrock endpoint |
