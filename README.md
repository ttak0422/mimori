# Mimori v2

Mimori runs coding sessions from Neovim and Nagi. Open a thread in an editing
split, send a message, switch tabs and come back to a pending approval or
question. A detached daemon keeps work running when the editor closes.
Komado can optionally display thread status.

Upgrading from v1 replaces the collector commands (`mimori ingest`, `daemon`,
`ensure` and `query`) with `mimori-goda`. Keep existing hooks on the previous
revision until their clients have migrated. Use a separate private state
directory for v2. The old SQLite history stays in place and is not imported.
Sessions started outside Mimori remain with their original client.

## Try it

Use Neovim 0.12 or later with [goda.vim](https://github.com/Shougo/goda.vim)
0.12 on the runtime path. From this checkout, build the runtime and
the editor plugin together.

```sh
nix build .#default .#neovim --out-link result-mimori
```

For a standalone test, run the following from the same directory in a Neovim
instance that has goda.vim. Use absolute paths if you keep this setup in your
configuration. The plugin registers buffer-local keys only.

```lua
local checkout = vim.fn.getcwd()
vim.opt.runtimepath:prepend(checkout .. "/result-mimori-1")
require("mimori").setup({
  binary = checkout .. "/result-mimori/bin/mimori-goda",
  state_dir = vim.fs.joinpath(vim.env.HOME, ".local/state/mimori-v2/personal"),
  split = "below",
  history = false,
  notify = true,
})
```

Open a project and run `:MimoriNew`. If there is no saved choice, select
a locally available harness, even if only one is available. Type a prompt
and press Ctrl-S. Cancelling the picker preserves the draft and leaves
the saved choice unchanged.

Mimori reads the local selection from `default-profile` in the state directory
for each new draft. Use `:MimoriProfile` or press `H` in a new draft to
change it. Existing conversations always use their original harness.
Opening the thread list or sidebar never chooses a harness.

### Harnesses

Install the CLI you want to use and configure its account, provider and
model there. The picker checks local availability without starting a session.
Mimori remembers the harness choice. Each CLI reads its own settings and
inherits the environment of the daemon that starts it.

| Harness | Required on `PATH` | What stays running between sends | How a new process resumes |
| --- | --- | --- | --- |
| Codex | `codex` | One app server shared by threads in the same working directory | Codex thread ID via `thread/resume` |
| Claude Code | `claude` | One Node bridge, SDK query and CLI per thread | Claude Code session ID via `resume` |

The daemon starts each harness on demand and releases its processes after
two idle minutes. Running turns and pending decisions keep the process
alive. Opening the thread list or refreshing status does not extend this
timeout. After an idle release, your next message resumes the saved thread.
If a connection breaks during a send, check the thread before retrying.
Mimori never resends the message automatically.

The Nix runtime supports both harnesses. The `personal` and `business`
packages are aliases for `default`. A plain Go build supports Codex only.
Use a separate state directory for each account environment.

If the saved harness becomes unavailable, Mimori keeps your draft and
preference until you choose another harness. See the [adapter guide](providers/README.md)
for configuration, permissions and compatibility with earlier v2 threads.

## Working with threads

| Command | Action |
| --- | --- |
| `:Mimori`, `:MimoriAll` | Open the list of active and recent threads, or include archived threads. |
| `:MimoriWork [project]` | View work recorded by the CLI across threads, optionally filtered by project. |
| `:MimoriNew [text]` | Open a draft for the current directory. A range appends the selected lines. Nothing is sent yet. |
| `:MimoriSend [text]` | Draft a reply. With a line range, include the selected code from a project file. |
| `:MimoriProfile` | Pick the profile for new threads. In a new draft it also changes that draft's target. |
| `:MimoriStop` | Confirm interruption of the selected turn. |
| `:MimoriStatus`, `:MimoriRefresh` | Check the selected profile and connection errors, or refresh the views. |

| Buffer | Keys |
| --- | --- |
| Thread list | Enter opens a thread. `A` toggles archived rows. |
| Conversation | `i` opens a reply, Backspace returns to the list. `y` confirms one approval or answers a question. `d` explicitly declines. Cancel a question picker to leave it pending. |
| List and conversation | `n` starts a draft, `x` stops, `p` pins, `a` archives or restores, `m` marks the current result read, `r` refreshes, `q` hides. |
| Draft | Ctrl-S sends in insert or normal mode. In normal mode Enter also sends, `H` selects a harness for a new thread and `q` hides the draft. Use `:bwipeout!` to discard it. |

Drafts remain in this editor, one per reply target and one new draft per tab.
A thread that is already open in another tab takes you back to that tab.
To follow up on a piece of code, keep one conversation visible alongside
the file in the same tab. Select lines in the file and run
`:'<,'>MimoriSend Review this change`. The draft shows the target, relative
path, line numbers and selected text. Nothing is sent until you submit.
Files outside the thread's working directory are rejected.

A running or archived thread rejects additional sends. An ambiguous send
leaves the draft available for inspection. Check the thread before retrying.
If a harness reports failure, reply to edit the last input while the daemon
still has it. A failed launch without a native session opens a fresh draft.
After a stop request, the daemon gives the harness up to ten seconds to
acknowledge interruption before closing the connection.

Set `split` to `below`, `above`, `left` or `right`. Change local keys with
`keys = { submit = "<C-g>", stop = false }`. The other action names are
`send` (normal Enter), `profile`, `close`, `refresh`, `new`, `pin`, `archive`,
`read`, `open`, `toggle_archived`, `reply`, `list`, `allow` and `deny`.
The default highlight links are `MimoriRunning`, `MimoriWaiting`, `MimoriDone`,
`MimoriError`, `MimoriMuted` and `MimoriRole`. Restart Neovim to change the
configured state directory or bindings.

## Recording work

Use the packaged `mimori work` CLI to track a project across threads. Work
changes only when you explicitly record an action. Closing an editor,
finishing a turn or archiving a thread leaves the record in place.

Use the same absolute, private directory as the editor's `state_dir`. For
the setup above, run these commands from the checkout with `jq` on PATH.

```sh
export MIMORI_STATE_DIR="$HOME/.local/state/mimori-v2/personal"
export PATH="$PWD/result-mimori/bin:$PATH"
id=$(mimori work start --project editor --text 'Review the sidebar' | jq -r .id)
task=$(mimori work add --id "$id" --text 'Check the filter' | jq -r '.tasks[-1].id')
mimori work report --id "$id" --text 'Confirmed the project filter'
mimori work block --id "$id" --text 'Waiting for review'
mimori work resume --id "$id"
mimori work done --id "$id" --task "$task"
mimori work complete --id "$id"
mimori work list --project editor
mimori work history --id "$id"
```

All commands return JSON. Use `mimori work link --id "$id" --provider codex
--session "$session"` to record a known session reference on active work.
Mimori stores the pair as supplied without contacting the provider. Complete
all tasks before marking work complete. Use `resume` to edit completed work.
History is chronological. For a safe retry, supply a unique `--token` on
the first write and repeat the same command with that token. An identical
retry returns the latest summary. Reusing the token for another change fails.

In Neovim, run `:MimoriWork editor` for the example above or `:MimoriWork`
for all projects. The view shows up to 20 items with their tasks, session
links and five latest activities. Blocked work comes first, followed by
active and completed work, newest change first in each group. Use `r` or
`:MimoriRefresh` to refresh and `q` to close. The CLI lists all matches.
For a custom view, `require("mimori").list_work(project, callback)` calls
`callback(items, nil)` or `callback(nil, error)` asynchronously. Pass `nil`
for all projects. Reading the list never starts a harness or creates a database.

The CLI resolves `--state-dir` first, then `MIMORI_STATE_DIR`, then
`${XDG_STATE_HOME:-$HOME/.local/state}/${NVIM_APPNAME:-nvim}/mimori-v2`.
Set the directory explicitly if a wrapper changes the editor's app name.
The first `start` creates `work.db` in the private directory (0700). Work,
including activity text and retry tokens, is stored in plaintext even with
`history = false`. Keep credentials and transcripts out of it. Titles and
reports must be single lines of at most 1024 bytes. No v1 data is imported
automatically.

## Status API

```lua
local status = require("mimori.status")
local rows = status.rows(status.snapshot(), { width = 32, limit = 10 })
local release = status.subscribe(function(snapshot)
  rows = status.rows(snapshot, { width = 32, limit = 10 })
  -- Ask the consuming view to redraw here.
end)
-- On Enter, pass the chosen row's ref to require("mimori").open(ref).
-- When hiding the view, call release().
```

Snapshots are local copies with `threads`, `errors` and `warnings`. Rows contain
`text`, `hl` and an optional `ref` with both profile and thread ID. Thread
summaries expose status, unread and pinned flags, working directory, title,
and counts of pending questions and approvals. Prompt bodies, provider session
IDs and approval payloads stay out of this API. The title includes the first
72 characters of the initial prompt and may itself be sensitive.

The subscription receives a cached snapshot immediately, then updates.
Visible views share one refresh timer (`interval = 600` milliseconds).
Notifications track pending decisions and turn outcomes while the editor
is running, including when a known active thread is hidden. Set
`notify = false` to stop watching hidden work once views unsubscribe.

## State and recovery

Use one private state directory per account environment. The default is
`MIMORI_STATE_DIR` or `stdpath("state") .. "/mimori-v2"`. Set the same explicit
absolute path in Neovim and Nagi when their app names differ. The daemon
retains its launch environment.

Opening the list does not launch a harness. Goda communicates over a private
Unix socket. Closing an editor leaves active turns and pending requests in
the daemon. It exits after 30 minutes without client requests when idle.
On reconnect, a stale turn is marked disconnected. An answer is bound to
one thread, run and request. Mimori never replays it automatically.
The daemon checks the device and inode of the working directory before
resuming a thread, approving a request or answering a question. If the
directory was moved aside and replaced, restore it or start a new thread.
Older indexes acquire this identity on first resume.

The private `threads.json` includes titles, working directories, native
session IDs, activity timestamps, results and flags. The daemon keeps a bounded
recent transcript (up to 128 KiB per thread). By default the text disappears
when the daemon exits. Set `history = true` to include text from turns sent
by this editor in the index. This can include code, commands and tool output.
Stored text is plaintext, shared with all clients using that directory.
Turning the option off does not erase previously recorded turns. Question
answers are sent directly to the provider. Free-text answers use a temporary
buffer and stay out of Neovim's input history. Press Enter to submit or
Escape to leave the question pending. A provider may repeat sensitive
information in its output or retain separate history. Archive hides a thread
and leaves its history intact.

## Verification

Run `nix flake check` on a supported host. The editor tests use a temporary
home, the packaged Goda host and a simulated Codex server across three editor
processes. They cover approvals, questions, reconnection, pinning, archiving,
history, process reuse, resume, interruption and work updates from the CLI.
Run `go test -race ./...` for the CLI, storage and daemon.
The [Codex and Claude Code tests](providers/README.md#verification) use
local fixtures and require no paid model requests.
