# Mimori v2

Mimori runs coding sessions from Neovim and Nagi. Open a thread in an editing
split, send a message, switch tabs and come back to a pending approval or
question. An independent daemon owns each harness. Komado can display the
status of those threads, and is optional.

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

### Local availability

All Nix frontends use the same runtime. The `personal` and `business` package
names are aliases for `default`. Choose a separate state directory for each
account environment. The editor configuration needs no harness settings.

| Harness | Local requirements for the picker |
| --- | --- |
| Codex | `codex` on PATH |
| Claude Code | `claude` on PATH and a runtime built with the Claude SDK |

The Nix runtime includes Node and the Claude SDK. A direct Go build without
the SDK supports only Codex. The picker checks local prerequisites without
launching a session. Each CLI uses its own authentication, provider and model
configuration, including the environment inherited from its daemon. Set up
Bedrock in Claude Code, then choose Claude Code in Mimori. Use separate
state directories for different accounts. A saved choice identifies the
harness and does not lock it to an account.

If a saved harness becomes unavailable, Mimori keeps the preference and
draft. Pick another harness explicitly to change the destination. Earlier v2
threads using the separate personal Claude or Bedrock adapters still resume
through those adapters. If either was your saved default, the next new draft
asks you to choose a harness. Cancelling leaves the old preference intact.

For the authentication and tool boundaries see the [Claude adapter](providers/claude/README.md).
Codex runs its app server with workspace-write and on-request approvals.
This adapter enables user input in default mode for that process. File
approvals show the latest matching patch. Mimori declines missing, ambiguous,
oversized or superseded patches. The Codex integration tests used CLI
0.177.3. Actual account eligibility,
organization policies and billing have not been verified.

## Working with threads

| Command | Action |
| --- | --- |
| `:Mimori`, `:MimoriAll` | Open the list of active and recent threads, or include archived threads. |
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
history, resume and interruption. Run `go test -race ./...` for the daemon
and `npm ci --ignore-scripts && npm test` in `providers/claude` for SDK fixtures.
The tests do not require a paid model request.
