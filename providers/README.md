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

With editor history enabled (the default), opening an idle local Codex
conversation that lacks a transcript can start a separate app server.
Mimori verifies the native thread ID and working directory with
`thread/read`, then reads recent messages with `thread/turns/list`. The
[reader](../internal/runtime/codex_history_reader.go) extracts user and
assistant text, skips tool events and closes its process. This lookup
does not issue `thread/resume` or `turn/start`. Dashboard reads and
background polls never initiate it.

## Independent reviews

Codex and Claude Code receive the same short Markdown guidance independently
of the review setting. It stays separate from the editable user message.

New main sessions receive a [filtered tool set](../internal/runtime/structured.go).
The four [review operations](../internal/runtime/review_tools.go) also
support existing callers.
`mimori_review_start` accepts a request ID and self-contained task.
`mimori_review_status`, `mimori_review_result` and `mimori_review_cancel`
take the returned task ID. The runtime binds calls to the active connection,
native session, logical thread and turn. A read-only child gets four
[inspection and question tools](../internal/runtime/review_inspect.go),
plus a patch reader when assigned specific commits.
It has no editor send, steering, fork, approval or delegation capability.
See the [editor workflow](../README.md#asking-another-agent-for-a-review).

`mimori_delegate` accepts a self-contained task, a request ID and a JSON
options object encoded as a string. The [delegation contract](../internal/runtime/delegation.go)
checks role, target, instance, model, effort, Plan mode, isolation and any
previous task. A follow-up creates a new receipt. A reviewer cannot become
an implementation worker. A new task can target the other supported driver
while its receipt stays in the parent's owning profile.

`mimori_task_wait` releases the caller after at most 45 seconds.
`mimori_task_questions` and `mimori_task_answer` handle public questions.
Approvals and secret inputs always require the user. `mimori_send_to_user`
records progress independently of the final report. The
[operation registry](../internal/application/application.go) supplies
`mimori_tool_search` and `mimori_call` to eligible local parents.
Permissions are checked at discovery, invocation and confirmation.
Use `mimori_capabilities` to see target-specific limits.

Codex registers dynamic tools on `thread/start`. The application policy
travels in `turn/start.additionalContext`. Reviewers require an ephemeral
thread with confirmed `isolatedDynamicTools`, a read-only sandbox and
approval policy `never`. If the CLI cannot confirm these settings, Mimori
ends the attempt before sending the task. The continuation passes the
report as untrusted context. Native tool definitions can persist across
turns, so the runtime checks authorization on every call.

Codex binds the structured submission tool when creating a native session.
An older session without that registration must be replaced before it can
accept a goal or output schema. A goal or schema travels as user data
separate from the policy. The requesting run owns the contract, even if a
later turn submits the value. See [output handling](../internal/runtime/structured.go).

Claude Code loads the corresponding tools through an in-process SDK MCP
server. The parent receives the application policy as a system prompt
append. The reviewer has an empty built-in tool list and session persistence
disabled. A continuation reopens the parent's native session without the
review server and denies that MCP namespace. The report travels in a
separate user content block. Older `claude` and `bedrock` adapters don't
receive the tools.

The first writing daemon hosts the [coordinator](../internal/orchestration)
for its private state root. Other providers use a versioned Unix socket.
SQLite stores a receipt, event, snapshot and launch command together.
Completion schedules result delivery. An atomic claim selects direct
collection or automatic continuation. If a provider disappears, the
runtime can show the receipt without resending any message. The user's
history preference controls the ordinary transcript independently.

The [workflow worker](../internal/flow/service.go) has its own state-root
lease and lifetime. It can run while the editor and provider processes
are closed. The [recovery guide](../docs/orchestration.md#retention-and-recovery)
explains the separate stores and actions for uncertain delivery.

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
new session ID. After a successful result, the next compatible turn reuses
the query. A changed model, effort, mode, continuation policy or output
contract requires a new query. Run IDs keep late events and answers out of
subsequent turns.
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
[the provider suites](../scripts/provider-probes/README.md), including cross-provider
reviews in normal and Plan modes, with a temporary npm install. For a
single provider run either command below. The tests use local endpoints
and temporary homes. They do not verify live accounts, billing or organization
policies.

| Harness | Command | Coverage |
| --- | --- | --- |
| Codex | `MIMORI_CODEX_TEST=1 go test -count=1 ./internal/codex` | Installed CLI, local model endpoint, interruption and resume |
| Claude Code | `(cd providers/claude && npm ci --ignore-scripts && npm test)` | Node 24, real SDK, CLI fixtures and a local Bedrock endpoint |
