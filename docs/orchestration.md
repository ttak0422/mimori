# Running work from Mimori

Start in Neovim with `:MimoriDashboard`. A row tells you who needs input,
which agent is active, which result is still waiting for its parent and
which checkout to open. Use `?` for the keys in the current view.

## Try a local review

1. Open `:MimoriNew` in a checkout. Select Codex or Claude Code.
2. Ask for an independent review and specify the question, for example
   “Have another agent check this diff for a lost update. Give me the
   shortest reproduction and the files involved.”
3. Press `B` and select the parent. `gC` opens the family, including
   descendants with a question. `R` visits the current review. On a child,
   `y` answers the displayed request and `d` declines it. A normal question,
   execution approval and private input have different controls.
4. `gL` opens run history, activity and any recorded changes. `gA` opens
   the complete answer. `gJ` lists processes and native tasks. `gO` handles
   title, visibility, grouping and limits. Closing the view leaves the
   work running. Use `x` for a deliberate stop.
5. To test a handoff between editors, close one Neovim while a question is
   pending. Open the same state directory in a second editor and answer it.
   Reading the conversation leaves the parent's delivery receipt intact.

`:MimoriDashboard!` mounts the same Neovim component in the current window.
See the [mount API](../README.md#see-which-sessions-need-you). `gW` cycles
between coordinator activity, sessions and the combined view. Press Enter
to inspect the selected record. A workflow decision is bound to the run,
step and displayed ticket. The editor checks that identity after the picker
returns. A stale window cannot resolve a replacement question.

The dashboard has no HTML dependency. The chat uses Markdown highlighting
and optional Nagi rendering in a disposable reader. Only the separately
selected `gF` figure uses the packaged Darwin viewer. Previews expire after
10 minutes and published figures after an hour. Their document and image
live in memory. Closing the daemon discards them.

## What an agent receives

Mimori supplies the application instructions and registers tools on a live
provider connection. The user prompt stays editable. The runtime checks the
provider, thread, run, project and current permission on tool calls. A tool
result or quoted issue cannot set the application policy. Normal Markdown
guidance remains available when `reviews = false` disables the delegation
tool set. Older Claude adapters support existing conversations only.

A parent sends a self-contained task. A new child gets no copy of the chat
or draft. A shared checkout can still expose uncommitted files. For two
independent implementations, ask explicitly for separate worktrees. Each
starts at the pinned parent commit, including unpublished commits. Have the
workers commit their changes before asking a reviewer to inspect both task
IDs. An isolated worktree does not isolate credentials or network access.

| Request | Result |
| --- | --- |
| `mimori_delegate` with a short `requestId`, task and serialized options | One task receipt. Options include role, title, target, instance, model, effort, plan, access, isolation and previous task. |
| `mimori_review_start` | A read-only review in the same checkout. The review role can inspect assigned commit pairs with `reviewTasks`. |
| `mimori_review_status` or `mimori_task_wait` | Inspect without consuming. The wait returns after at most 45 s. Closing a waiter leaves the task active. |
| `mimori_task_questions` and `mimori_task_answer` | Read or answer an ordinary question. Approvals and private fields stay with the person who can inspect the request. |
| `mimori_review_result` | Claim an available report. A direct claim and the automatic continuation share one delivery decision. |
| `mimori_review_cancel` | Stop the selected task and its dependent work. Unrelated siblings keep running. |
| `mimori_tool_search` and `mimori_call` | Discover and invoke allowed operations. Review the destination and arguments when confirmation appears. |

Ready siblings are grouped per parent run. The parent can finish speaking
before its children, grandchildren and awaited jobs finish. Later arrivals
form a new group. A new instruction to a finished worker creates a separate
receipt. Native provider children appear as activity, with only the actions
supported by their provider. A `/btw` fork has its own chat and no automatic
delivery. See the [provider contracts](../providers/README.md).

## CLI and projects

Use the `mimori` executable from the same build as `mimori-goda`.
Set `MIMORI_STATE_DIR` to the editor's absolute private state root. The
examples below use a throwaway directory. They require no model call until
you supply a prompt. Keep that directory until the example daemons stop.

```sh
export MIMORI_STATE_DIR="$(mktemp -d)"
mimori coordinator dashboard
mimori project add --id demo --folder "$PWD"
mimori thread launch --project demo --provider codex --token first --title "Local check"
mimori thread list --provider all --human
```

For a Git checkout use `--path` in place of `--folder`. Register several
repositories by repeating `--path`. Select one with `--cwd` on launch.
`project create --id ID --path DIR` creates a new folder. `project clone`
accepts `--source`, `--destination`, `--depth` and `--filter blob:none` or
`tree:0`. Register a clone separately. Unregistering revokes the project
identity and leaves files intact.

Use `mimori thread capabilities --provider all` to inspect local targets.
A named instance is a policy and model selection for a provider. Credentials
come from the provider's runtime environment. Use separate state roots for
separate accounts. The owning `--provider` identifies the daemon. A
`--target` or `--instance` can choose a different driver.

```sh
printf '%s\n' '{"Instance":{"ID":"review","Provider":"codex","Tools":{"mimori_request_secret":false}}}' |
  mimori project instance --input -
printf '%s\n' '{"ID":"demo","Settings":{"Instance":"review","Plan":true}}' |
  mimori project update --input -
```

Read `project list` first and include the displayed `Revision` for concurrent
changes. `project defaults` sets environment defaults. A project settings
update replaces that project's overrides. An omitted scalar inherits an
applicable default. An empty model clears the selection. Changing the model
drops incompatible inherited effort. A missing model allowlist permits
provider-discovered models, an empty list permits none. Disabled tools stay
disabled in narrower scopes.

An optional private `policy.json` in the root sets administrative limits.
For example, `{"Providers":["codex"],"Depth":2,"Parallel":3,"Total":12}`.
The [policy definition](../internal/runtime/policy.go) includes `Models`,
`PlanOnly`, `DisableDelegation`, `DisableHistory`, `DisableAutomation`,
`Seconds` and `Tokens`. Default delegation limits are depth 4, eight
concurrent tasks, 64 total tasks, one hour and one million reported tokens.
The hard sibling limit is 16. `Plan` restricts a turn's actions. A child
cannot override its parent's Plan restriction. A provider cooldown is
specific to its instance. Inspect the reason before `resume-provider`.

## Send and wait

The following commands can start paid model work. Use the returned `ID`
and `RunID` as `$thread` and `$run`. The default CLI profile is `codex`.
Supply `--provider` for other profiles. Use `--input FILE` or `--input -` for
a JSON request. The CLI rejects a mix of JSON and per-action arguments.

```sh
mimori thread send --id "$thread" --token task-1 --prompt "Inspect the current changes"
mimori thread wait --id "$thread" --run "$run" --settled --timeout-ms 30000
mimori thread result --id "$thread" --run "$run"
mimori thread activities --id "$thread" --run "$run"
```

| Wait exit | Meaning |
| --- | --- |
| 0 | The requested condition completed. Check `ResultRun` for a later result. |
| 1 | The request itself failed. Inspect the error and any receipts. |
| 2 | The waiter timed out. Continue waiting with the same identifiers. |
| 3 | A question or approval needs input. Check the owning thread and decision ID. |
| 4 | The run did not complete successfully, for example after a stop. |

* `launch` without a prompt creates an idle conversation. `--scratch` gives
  it a private directory. `--first-notify` requests a first completion
  notification. `batch --input -` accepts an array of 1–64 requests, each
  with a distinct `Token`. Read every result on partial failure. Reuse the
  same token and payload for a retry. `lookup --token KEY` checks admission.
* Use `send --route auto` to inspect the chosen route or request `send`,
  `queue` or `steer` explicitly. `queue-list` returns `QueueVersions`.
  Pass the item as `--decision` and its version as `--expected` when
  editing, moving, removing or steering it. `queue-move --before ""` moves
  to the end. JSON `"Before":null` also selects the end. Omitting the
  position is an error. A queued run ID can be used for a later wait.
* `questions` returns public questions. `answer` requires the matching
  `--run`, `--decision` and `--answers` JSON. Use `allow` or `deny` on the
  displayed operation. For a secret, use the editor's masked prompt or
  `secret --stdin`. A private one-use FIFO supplies stdin. Only give a
  credential to a trusted command for the displayed purpose. A process
  running under your account may be able to read or print its own input.
* `stop` targets a run. `force-stop` requires the same run to be stopping.
  `stop-tree` uses the owning family run and checks dependent work first.
  Inspect a stop request until its final state is known.
* `list`, `summary`, `search`, `history` and `read` support bounded pages.
  Continue at `Next`. Text positions are bytes aligned to UTF-8. Use
  `--reverse` for newest-first history and `--all` for superseded runs.
  `organize` separates pin, unread, snooze, group, settled and archive.
  `:MimoriAll` includes hidden conversations.
* `--schema FILE` on launch or send requests structured output. Use
  `wait --until-output`. The schema limit is 32 KiB and the JSON value
  limit is 64 KiB. Local references work. External schema loading is
  disabled. Only the owning conversation can submit a matching request.
  `cancel-output` releases an unfinished request.
* `prepare --id ID --file PATH` stages up to eight files of 48 KiB each
  for 15 minutes by default. Use `send-attachments` with repeated
  `--attachment ID` or `discard`. Files remain scoped to their owner.
  `--thread-ref` and `--model-ref` send references only.
* `branch --source ID` uses a stable saved turn, optionally selected by
  `--run`. `import` brings a related public excerpt into a request.
  `configure`, `--new-session` and `compact` control the next native
  context. The renderer and importer use confirmed message records.
  Truncated text and internal reasoning are excluded from a complete answer.

## Worktrees and changes

Use `workspace inspect --path "$PWD"` to check identity and the selected
base. `thread launch --isolation worktree` pins the commit before starting.
`--base` selects an explicit revision. `--remote` requests the remote
base. Fetch failure returns an error. `--workspace` selects an existing
managed checkout. An initialization command needs a reviewed digest.
Mimori checks the executable, directory and permissions before it runs.

```sh
mimori workspace project --project demo
mimori workspace list
mimori thread snapshot-list --id "$thread"
mimori thread diff --id "$thread" --run "$run"
```

The project preview expects registered repositories. It returns a group ID.
Repeat with `--id GROUP --apply` after checking it. For more than eight
repositories use repeated `--select ABSOLUTE_PATH` or `--all`. Individual
creation requests accept `--sparse`, `--submodule` and `--fetch-missing`.
Inspect each result, including failed or unassigned checkouts. Record an
observed commit and PR with `workspace record --id ID --owner OWNER --head
SHA --pull URL`. `workspace clean` previews cleanup. Only released, owned,
verified and clean checkouts are candidates for `--apply`.

Use `--track-changes` at launch for before and after checkpoints. `checkpoint`
also creates one explicitly. `thread rewind` changes conversation history.
A file `restore` takes `--source` for the desired checkpoint and `--expected`
for the observed current checkpoint. It checks the checkout, HEAD, staging
area, concurrent users and edits before writing. Unsupported layouts stop
the operation. Checkpoints may contain private files regardless of the
transcript setting. Inspect both the diff and untracked files first.

`thread move` requires the current directory identity as `--expected` and a
managed worktree or `--isolation worktree`. It detaches the old session.
The old files stay in place. To link a delegation into Work, use the
`delegation` reference returned by `thread task`. A report can provide
evidence for a task. Work completion remains an explicit decision.

## Workflows and schedules

This example asks for a local decision. It calls no provider or external
service. It needs a private writable state directory.

```sh
printf '%s\n' '{"Name":"review","Version":"v1","Steps":[{"Name":"confirm","Kind":"approval","Prompt":"Accept this change?","Choices":["yes","no"]}]}' |
  mimori workflow define --input -
mimori workflow start --name review --key demo-1
mimori workflow questions
mimori coordinator dashboard
```

Select the pending row and press Enter in `:MimoriDashboard`. Alternatively
copy the run `ID` and question `Ticket` to `$run` and `$ticket`. Confirm only
the decision you actually intend. For this demonstration the affirmative
choice completes the workflow.

```sh
mimori workflow approve --id "$run" --step confirm --key choice-1 \
  --choice yes --reason checked --expected "$ticket"
mimori workflow show --id "$run"
mimori workflow history --id "$run"
```

Definitions are versioned JSON. `define` rejects changes to an existing
version. Pin child definitions to a version. An omitted `After` follows the
previous step. `After: []` starts an independent branch. Use `Limit` and
`Resource` to bound parallel work or serialize a shared resource. A parent
cannot hold a resource required by its child. The [definition checks](../internal/flow/definition.go)
and [data types](../internal/flow/types.go) describe each option.

| Step kind | What to provide |
| --- | --- |
| `agent` | `Prompt` and `Target` with provider and project or absolute directory. Use `Mode` of `new`, `continue` or `reset`. The latter two require `Thread`. `Settled` requires a return schema. `Quiet` and `Timeout` separately control a reminder and the deadline. |
| `code` | Reviewed `Command` argument array and `Cwd`. The process reads JSON on stdin. `Retry` supplies retry delays. An optional `Reconcile` command checks an uncertain external effect. |
| `approval` | `Prompt`, named `Choices` and optionally a timeout. Decisions record the actor, time, choice and reason. `withdraw` requires an eligible decision. |
| `wait` | A signal addressed by run and step, or by one `Address`. Supply a stable key. Early signals can wait for the recipient. |
| `sleep` | A relative `Delay` or absolute `Until` in milliseconds. |
| `child` | Another definition and pinned version. Cancellation propagates into owned child work. |
| `value`, `skip`, `return` | Bind a value, skip or return early. Use `When` for conditions and `Finally` for cleanup. |

Run `workflow plan --input FILE` before installing code steps. Inspect every
argument, the executable and the working directory. Pass the reviewed
`Trust` to `workflow define --input FILE --trust DIGEST`. Commands run
locally with the user's authority. The digest cannot make an untrusted
program safe. For uncertain effects inspect the external destination, then
use the recorded external ID and `workflow resolve`. Do not retry a write
solely because the local receipt is missing.

Use `workflow list` with `--name`, `--subject`, `--tag` or `--status`.
`questions` locates waiting steps. `store`, `set` and `unset` manage values
within one run. `--before` continues a page. Reusing a start key returns
the same run for the same input. `pause`, `resume` and `cancel` operate on a
run. Disabling a definition prevents new runs.

For `schedule add --input FILE`, supply an `ID`, `Timing` and a definition
or an agent target. This example runs a registered definition on weekdays.

```json
{
  "ID": "weekday",
  "Definition": "review",
  "Version": "v1",
  "Timing": {
    "Kind": "fixed_time",
    "Zone": "Asia/Tokyo",
    "Time": "09:30",
    "Days": [1, 2, 3, 4, 5],
    "Missed": "once",
    "Overlap": "queue"
  }
}
```

`Days` starts at Sunday 0. Spring gaps skip a nonexistent minute and a
repeated autumn minute fires once. `Missed` can skip or catch up once.
`Overlap` can skip, queue or run in parallel. Other triggers are `once`,
`interval`, `webhook`, `issue` and `pull`. Feed triggers establish a baseline
first. `show` returns the revision, previous result and next time.
Use `--revision` to change, pause, resume or delete. A manual `run` needs
a new `--key`. The default command wakes the worker. `--manual` writes the
request without starting one.

For a webhook, supply 32–1024 secret bytes on stdin to `schedule hook-key
--id ID --revision N`. Store the returned path privately. Rotation replaces
the path and key. `webhook serve --listen 127.0.0.1:PORT` listens on
loopback. Send JSON up to 32 KiB with `X-Mimori-Timestamp` (Unix seconds
within five minutes), `X-Mimori-Delivery` (unique key) and
`X-Mimori-Signature` (hex HMAC-SHA256 over path, timestamp, delivery
key and raw body joined by one LF each). Check
[the receiver](../internal/flow/hook.go) for exact paths and limits.
External fields stay in input data.

For a continuing goal use `gT` or `mimori goal set --provider NAME --id ID`
with the criterion on stdin. The initial limits are eight turns, 100,000
reported tokens and 24 hours. `status` shows the current ID and revision.
Use those for `pause`, `resume`, `resume-limit` or `clear`. After interruption
Codex pauses. Claude Code can keep the goal armed for the next direct user
message. A schedule or a child's completion cannot reactivate it.


## Pull requests and issues

`C` opens context. `W` opens linked Work. In the context view `gD` attaches
a selected delegation. In a PR view `gP` opens the stack, `gG` starts the
guide and `gL` opens a selected failed job. `w` watches while the PR view
is visible. Use `gw` on a linked PR in the dashboard to give an independent
parent thread a persistent watch.

```sh
mimori link list --provider codex --thread "$thread"
mimori watch list
mimori github writes
mimori issue capabilities
```

* `link add` accepts a source, canonical target, stack position and optional
  `--review-only`. `link batch --input -` validates the entire list before
  changing it. `watch start --id LINK` records a baseline. A linked PR alone
  grants no write access. A watch compares the current head, required checks,
  review state and new discussion. A change during a busy turn waits. A new
  head invalidates stale CI. A closed PR, user stop, account change, repeated
  failures or the notification limit ends the watch. See `watch show` for
  the reason.
* Use `github prepare` and inspect the actor, target, commit and exact
  action before `github publish --confirm --key KEY`. Review the hook and
  remote using `prepare-push` before a push. `stack` shows dependencies.
  `update-branch`, `ready`, `merge` and `queue` require separate confirmations.
  `logs` and `rerun` check the failed job against the intended commit.
  Notifications cannot approve a merge.
* `issue search`, `get`, `prepare`, `create`, `comment` and `transition` cover
  GitHub Issues, Linear and Jira. For Jira review the exact transition ID.
  For service requests confirm `internal` or `customer` visibility. Bitbucket
  Cloud PRs remain available through context. Issue writes to that source
  are unsupported.
* If an external request may have succeeded, inspect the destination and
  `github writes` or `issue writes`. Resolve the stored receipt with evidence,
  the external URL or verified absence before attempting a new write.
  Credentials and service setup are documented in [Work context](context.md).

## Tools and other machines

Mimori can call approved MCP servers and can serve a restricted external
client. These have separate configuration and credentials.

* For an outgoing connection use `mcp plan --input FILE` with a server
  `ID`, optional `Project` and `Instance`, explicit `Allow` list and one
  transport. Stdio takes an absolute executable in `Command` and a working
  `Directory`. Streamable HTTP takes `URL`. `Environment` and `Headers`
  refer to environment variable names. Inspect the plan, then use `mcp set`
  with the trust digest and observed revision. Recheck the settings if the
  executable, project or scope changes. `mcp tools` inspects the allowlist.
  `mcp call` requires a key and explicit confirmation.
* For an incoming client, initialize the identity with `environment init
  --name NAME`. Run `access grant --kind mcp --name NAME --provider codex
  --project PROJECT --scope read --credential /private/path/client.json
  --confirm`. The file must be new and its directory private. Keep it out of
  repositories. Point the client at `mimori mcp serve --credential FILE`.
  Read grants cover existing conversations in the selected project. Plan
  and run grants default to 16 launches or follow-ups and one day unless
  limited further. Grant expiry is at most 30 days. Use `access list` and
  `access revoke --id GRANT`. A client can resynchronize by reading its list
  after missed notifications. It has no internal delegate or secret tools.

### Delegate to a machine

1. Initialize a separate identity on each side. Read the requesting
   machine's ID using `environment identity`. On the destination create a
   `machine` grant for that `--peer`, provider and project. Choose the
   lowest suitable scope. Use a protected channel to provision its
   credential on the requesting machine.
2. Verify the SSH host key in advance. Use `environment connect --host
   SSH_ALIAS --credential FILE --confirm`. The remote account must be able
   to run `mimori environment serve` with the intended state root. The
   connection checks the environment identity before sending the grant.
   SSH uses batch mode, strict host keys and disabled forwarding.
   `--local-dir` selects a separate local state root for testing.
3. `environment list` and `probe` show availability. `gR` or `remote start
   --input FILE` records a local task and requests a normal thread on the
   remote host. Supply `Key`, `Machine`, `Provider`, `Thread`, `Title` and
   `Prompt`. If the origin has no unique match, confirm a repository with
   `choose`. Inspect `remote show` before `send`, `answer`, `cancel` or `sync`.
   A lost reply leaves a receipt to reconcile. A pending cancellation can
   still require confirmation from the destination.
4. `environment disconnect` ends the local link. Revoke the grant on the
   destination to invalidate copies of its credential. A link cannot confer
   authority to forward work through another machine.

### Transfer a conversation

`gX` or `transfer inspect` previews a move. The receiver needs history and
transfer permission. Resolve running work, pending input, queues, transfer
conflicts, local changes, ignored or untracked files, LFS and unpublished
commits first. Both checkouts must identify the same origin, branch and
commit. Inspect the selected public history or supply `--summary-file -`.
The transfer sends approved conversation context. Code must already be
available at the destination.

`transfer start` requires the same selection, the inspected `--proof` and
`--confirm`. The source freezes while the receipt is outstanding. After
acceptance it becomes read-only. On disconnection use `transfer show` and
`resume` with the displayed revision. `abort` restores the source only
after the destination confirms that it cannot accept a late request.

## Retention and recovery

One root belongs to one account environment. Use mode 0700 for the root.
The following stores can contain sensitive information and are local
plaintext. Review retention separately for each feature.

| Data | What survives |
| --- | --- |
| `PROFILE/threads.json` | IDs, status, titles, settings, paths and receipts. With history enabled, bounded transcript text, public run bodies and activity. A provider can retain its own history separately. |
| `PROFILE/threads.v1.json` | Original index on first migration from the array format. The backup can contain old text even after a purge. |
| `orchestration.db` | Delegation ownership, task fingerprints, target, state and delivery decisions. Task and report bodies stay outside this receipt store. |
| `work.db` | Explicit Work tasks, checks, evidence, history and links. Independent of the history toggle. |
| `flow.db` | Workflow and schedule definitions, inputs, decisions, run results, watches, remote tasks and transfer state. Keep private material out of definitions and activity titles. |
| `access.db` and `writes.db` | Machine identity and scoped grants, plus separate records of confirmed or uncertain external effects. The grant credential is in its own private file. |
| Worktrees and checkpoints | Actual files and private snapshots. Hiding or deleting a conversation leaves these separate resources intact. |

Neovim saves chat history by default. Opening a local Codex thread with
no transcript can also restore and save the recent conversation from Codex.
Set `history = false` to disable both, including when policy forbids history.
CLI thread sends still require `--history` to retain message bodies.
Give a sensitive request a safe
title before its first send. `--expires` supplies a retention deadline for
a queue item or output. `--resume-until` opts in to storing a provably
unsent request for restart. Both use Unix milliseconds within 30 days.
Explicit goals retain their criteria until cleared or expired. Undoing a
history preference does not erase earlier records. `purge` clears the
conversation's saved content and detaches its native session. It cannot
erase a provider's own records or backups.

Before upgrading, stop work and keep a consistent private copy of the state
directory. A cold list reads existing indexes without creating a service.
The first successful write installs a versioned index. To roll back, stop
the writers and restore the matching pre-upgrade copy in a separate root.
Do not mix an old thread index with newer task receipts or simultaneously
run writers from both versions.

Use `coordinator status`, `dashboard` and `events --after N` to inspect the
worker. `coordinator start` resumes persisted work. `coordinator serve
--keep` runs in the foreground. The worker releases its lease when idle.
After a host restart start it again to process overdue work. The plugin
installs no operating system login service.

On uncertain delivery, inspect the run, task or external receipt before
acting. Confirmed-unsent work requires valid retention consent to replay.
If the text is unavailable, re-enter it. Expired inputs and unconfirmed
writes never turn into empty prompts or silent retries.
