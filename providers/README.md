# Harness adapters

The [Mimori daemon](../internal/runtime/runtime.go) runs one turn per
ordinary send. A [steer](../internal/runtime/steer.go) adds input to a
running turn. Mimori keeps the harness's native ID in `threads.json` even
when `history = false`. Each turn has its own approvals, questions and
interrupt handling. Closing the editor leaves active turns running.

The daemon releases a harness after two minutes without active turns.
Waiting for a decision counts as active. After a disconnect or idle release,
the next explicit send starts a new process and resumes the saved session.
Mimori never replays a partially delivered message or decision. Explicit
follow-ups wait in the daemon's [queue](../internal/runtime/queue.go).
Only a successfully completed turn advances it automatically.

## Codex

The daemon starts [`codex app-server`](../internal/codex/stdio.go) over stdio
in the thread's working directory. Codex reads its configuration, including
`CODEX_HOME` and any environment keys required by the configured provider.
Mimori leaves authentication and provider selection to Codex. The model
picker calls `model/list` on a separate short-lived server. Explicit model
IDs go to `thread/start`, `thread/resume` and `turn/start`, including warm
turns. The picker reads each model's `supportedReasoningEfforts`. An explicit
level goes into `turn/start` as `effort`. For default settings the corresponding
fields are omitted. Codex keeps explicit effort across turns, so existing
overrides can only be changed to another explicit level.

Within a daemon, [one server](../internal/runtime/codex_server.go) handles
concurrent threads with the same working directory and filesystem identity.
Mimori initializes the server once and calls `thread/start` or `thread/resume`
when loading a thread. The first `/btw` turn calls `thread/fork` with the parent
thread ID. Only the new thread receives the question. Later sends use
`turn/start` directly. The daemon routes
replies by request ID and events by thread and turn ID. Interrupting a turn
targets that turn alone. A broken shared connection can disconnect all its
active threads.

Steering uses [`turn/steer`](https://developers.openai.com/codex/app-server#steer-an-active-turn)
with the native thread ID and `expectedTurnId`. A matching receipt consumes
the selected queue item. A rejected steer leaves the original turn running.

The default mode uses `workspace-write` with `on-request` approvals. Plan
mode sets the native `collaborationMode` and uses a read-only sandbox with
no approval escalation. The first implementation turn explicitly restores
default mode and its sandbox, including on a warm connection. Mimori enables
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

The picker reads `supportedModels()` from a short-lived SDK query with
session persistence disabled. It offers the levels in `supportedEffortLevels`
when the model supports effort. Explicit selections supply the SDK's `model`
and `effort` options. Changing either closes the previous query and resumes the
same native session on the next send. Legacy adapters keep their own settings.

Each [thread](../internal/runtime/claude.go) keeps its own bridge and CLI.
The bridge opens one SDK query with streaming input and passes `resume` when
reopening a saved session. A `/btw` branch starts its own query with the
parent's ID in `resume` and `forkSession` enabled. Subsequent resumes use the
new session ID. After a successful result, the next turn goes to
the same query. Run IDs keep late events and answers out of subsequent turns.
An interruption or failure releases the bridge.

Steering writes a second user message to the same
[SDK input stream](https://code.claude.com/docs/en/agent-sdk/streaming-vs-single-mode).
The receipt confirms submission to the stream. Claude may pick up the
message after a tool call or start another response. The bridge tracks
message UUIDs and keeps both responses in the same Mimori run. If a
successful result omits a correction, the bridge waits up to 30 seconds
for evidence of delivery before closing the connection.

The SDK uses its default permission mode for implementation. Plan mode
reopens the session with `permissionMode: "plan"`, limits the tool set to
Read, Glob, Grep and AskUserQuestion, and asks for the plan in chat. Returning
to implementation opens a new query on the same session.
Project settings and automatic MCP
discovery are disabled. Tool requests that require approval go through
`canUseTool`. Only an explicit approval allows the request.
`AskUserQuestion` collects answers separately.

## Earlier v2 threads

Codex threads and saved Codex selections continue to work unchanged.
Two older Claude adapters still launch once per turn for existing conversations
and do not support steering.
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
