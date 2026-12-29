# Mimori v2

Mimori runs coding sessions from Neovim and Nagi. Open a thread in a dedicated
tab, send a message, switch tabs and come back to a pending approval or
question. A detached daemon keeps work running when the editor closes.
Komado can optionally display thread status.

Upgrading from v1 replaces the collector commands (`mimori ingest`, `daemon`,
`ensure` and `query`) with `mimori-goda`. Keep existing hooks on the previous
revision until their clients have migrated. Use a separate private state
directory for v2. The old SQLite history stays in place and is not imported.
Sessions started outside Mimori remain with their original client.

## Try it

Use Neovim 0.12 or later with [goda.vim](https://github.com/Shougo/goda.vim)
v0.23.0 on the runtime path to match the Go host and Nix tests.
From this checkout, build the runtime and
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
  split = "tab",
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

### From a question to a reviewed change

1. Open `:MimoriNew`. Type `/` for available commands. Narrow the list,
   select a command with the arrow keys and press Enter. In normal mode
   press `?` for the same menu. Use `/model` to select a model and effort.
2. Type `@` after a space to pick a project file, or use `/file`. The draft
   includes a relative path. The harness can read it from the checkout.
   Use a line range with `:MimoriSend` to include actual buffer text,
   including unsaved changes.
3. For a plan, type `/plan` and press Enter. Write the task and press Ctrl-S.
   You can also type `/plan explain this change` to keep the question in
   the draft. The header shows **Plan**. Press `I` on a completed plan to
   prepare an implementation request, edit it and press Ctrl-S. Use
   `/default` to leave Plan mode with your own instructions.
4. During a run, press `i` to write a follow-up. Press Ctrl-S to **queue**
   it for the next turn or Ctrl-Enter to **steer** the current work.
   Use `/btw` for a separate conversation that can run immediately.
5. Press `D` to review changes. Select a file with Enter, move between
   hunks with `[c` and `]c`, then press `a` to add a hunk or a visual
   selection to the original draft. Write your comment and send it.
6. Press `T` to run tests in a local shell. Use Ctrl-\\ then Ctrl-N for
   terminal normal mode. Select relevant output and press Enter to quote
   it in the draft, or press `q` to hide the shell. A visual selection
   followed by Enter in the chat also quotes the selected text.

Plan mode uses the harness's planning controls. Codex runs with a read-only
sandbox and Claude Code exposes only read, search and question tools.
Mode changes are staged until you send. A side conversation inherits the
parent's mode by default. The local terminal remains an ordinary shell
under your control in either mode.

The diff tab reads the current Git checkout under the session directory.
It includes your own edits and other sessions' changes. It separates
unstaged, staged, untracked and conflicted files. Press Enter on a patch
to open the working file, Backspace for the file list, `r` to refresh and
`q` to return. Previews are limited to 512 KiB. File suggestions use Git
or fall back to ripgrep outside a repository. Set `completion = false`
to disable automatic menus and keep explicit commands.

### Dictating a prompt

On an Apple silicon Mac with macOS 26 or later, the Nix Neovim package
includes a local Apple Speech recorder. In a new draft, a reply or a
`/btw` draft, press **F8** in insert or normal mode. You can also type
`/voice` on its own line and press Enter. Allow microphone access when
macOS asks. Wait for **● Recording** before speaking.

Press **F8** again to stop. The transcript appears where you started
dictating. You can keep typing while you speak. Review the result and
press Ctrl-S to send it. Sending and steering wait for you to finish or
cancel voice input. To discard the recording and keep your edits, run
`:MimoriVoice!` or leave the draft window. Recording stops after five
minutes.

The recorder uses the Mac's current locale by default. macOS may download
the language model on first use. Recognition runs on the Mac without an
API key or an agent request. Mimori keeps the audio in memory and sends
only your edited text when you submit. To choose Japanese or change the
shortcut, add these options to `setup`.

```lua
voice = { locale = "ja-JP" },
keys = { voice = "<F6>" },
```

Use `keys.voice = false` to keep only the commands or `voice = false` to
disable dictation. On other systems you can supply a trusted recorder
with `voice = { command = { "/absolute/path/to/recorder" } }`. Mimori runs
the argument list directly. The recorder writes `recording` on a line to
stderr when ready, reads `stop` on stdin and exits successfully with the
final UTF-8 transcript on stdout. On failure, it exits nonzero with an
error on stderr. A custom recorder controls where its audio is processed.

### Steering and queued follow-ups

During an active turn, press Ctrl-Enter in insert or normal mode in a
reply to send a correction. If your terminal treats Ctrl-Enter as Enter, use
`:MimoriSteer` or set `keys.steer` to another key. From the conversation,
Ctrl-Enter steers the first queued message. Press `Q` and choose **Steer**
to send a specific queued message while keeping the rest in order.

Steering keeps the current model, effort and mode. Resolve any approval or
question first. Use the queue for a different model or mode. Codex adds
input to the running turn. Claude Code can read the correction after its
current tool calls or in a subsequent response if the turn finishes first.
Steering does not stop commands or undo edits. Press `x` in the conversation
to request a stop.

Accepted corrections appear as **You · Steer**. If delivery is uncertain,
check the conversation and queue before retrying. An unconfirmed steer at
the end of a turn pauses automatic queue processing.

Each thread holds up to eight follow-ups in the running daemon. They run
one at a time after successful completion, with their selected model,
effort and mode. Press `Q` to edit or remove a queued prompt. Editing takes
it out of the queue and returns it to an empty draft. Stopping, failure
and disconnection pause the queue. Choose **Resume queue** to continue.
Pending text stays in memory and is lost when the daemon exits. A queue
keeps the idle daemon alive even after the editor closes.

Subagent views and a persistent Git and pull request sidebar are deferred.

### Harnesses

Install the CLI you want to use and configure its account, provider and
default model there. The harness picker checks availability without starting a session.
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

### Naming a session

By default, the first 72 characters of your first message become the title
after whitespace is collapsed. To choose a title before sending, type
`/name Fix login` on its own line and press Enter. In a reply, use
`/rename Login tests`. Omit the name to edit it in a prompt. Both commands
work in either draft and keep the rest of the draft intact. A new `/btw`
draft gets its own title.

Names take 1–72 characters on one line. Naming a draft does not start a
session. Renaming a saved session updates its metadata immediately, even
during a turn, without sending a message. In a single-window panel the
conversation and its reply draft show the title and model in the window bar.

### Choosing a model and effort

In a draft, type `/model` on its own line and press Enter. Choose a model,
then select a reasoning effort if the harness lists levels for that model.
Choose **Harness default** in the effort picker to leave the level unset.
Mimori removes the command line and keeps the rest of your text. Cancelling
either picker leaves the previous model and effort unchanged. Nothing is sent.

You can also press Esc then `M`, or run `:MimoriModel`. In a conversation
or on a thread list row, `M` opens a reply draft. An existing thread adopts
the new settings on the next send. Use `:MimoriModel <id>` to set a known
ID directly without fetching the catalog.

The draft header shows the selected model and any explicit effort. Conversations
and the thread list show the selected effort and the model reported by the
harness when available, such as `alias → resolved-id · high`. The conversation
window bar keeps this visible while you scroll. The harness may limit the
effective effort.

Mimori remembers the most recent model for each harness and the last effort
for each model. New drafts use those choices even if you have not sent the
previous draft. Existing drafts and threads keep their own settings. Use
`:MimoriModel default` in a new draft to follow the CLI configuration again.
A thread with an explicit model can switch to another ID. Codex also keeps
an explicit effort across turns. To use the CLI default again for either
of these settings, start a new thread.

Opening the picker briefly starts the selected CLI to read its catalog
without sending a prompt. If discovery fails you can still enter an ID.
Use the matching plugin and host build. An older daemon can reject an
override until it exits and the new host starts a replacement.

### Asking a separate question with `/btw`

Press `i` in a Codex or Claude Code conversation, type `/btw Why did we choose this approach?`
on its own line and press Enter. The answer opens on the right. The main
conversation can keep running or waiting for approval. Any other lines in
your original draft stay on the left.

Use `/btw` alone to open a separate draft for a longer question. You can
use `/model` there before sending with Ctrl-S. Press `i` in the right pane
to ask a follow-up, or `q` to return to the main conversation. Reopen the
branch from its **↳ BTW** row in the thread list.

The harness forks the main session when you send the first question. It
starts with the parent's available context, model and effort. Later turns
stay in their own conversations. Use visual mode to yank any text you want
to paste into the original reply. Both conversations use the same working
directory and tool permissions, so file edits are visible to both. Start
each new branch from the main conversation.

## Working with threads

By default, Mimori opens a full-size tab and keeps your editing layout intact.
The thread list and conversation share one window. Press `i` to reply in a
small pane at the bottom, up to five rows including its header. Press Esc
then `q` to hide the reply, or send it to restore the full conversation.
Press `q` in the conversation or list to return to the original editing tab.
Use `:MimoriNew` or press `n` in the list or a conversation to start a
thread. The first prompt opens in the middle of the session window.
As you write, it grows downwards and uses the space above when needed.
Only the text you enter is sent.

Use `:MimoriToggle` to switch between the editor and its existing session.
The first press opens the thread list. Switching back keeps the conversation,
unsent draft and any `/btw` column open. In split mode it moves focus between
the editor and Mimori. An insert-mode shortcut leaves you in normal mode.
For example, to bind Ctrl-Space in a GUI that forwards it to Neovim, add this
after setup.

```lua
vim.keymap.set({ "n", "i" }, "<C-Space>", require("mimori").toggle)
```

To host Mimori in a sidebar, pass a `panel` table to `setup`. Its `open(buf)`
function must display the supplied buffer, focus the panel and return its
window ID. `win()` returns the current panel window ID or `nil`, and `close()`
hides that window. The host manages the layout and leaves the buffers to
Mimori. This option takes precedence over `split`.

In panel mode the thread list, conversation, reply, `/btw`, diff and shell
share one window. Press `i` in a conversation to write below the transcript.
Page Up and Page Down scroll the messages while the cursor stays in the draft.
New output follows the latest page until you scroll back. Only the draft is
editable and sent. Press Esc then `q` to read or select text in the full
conversation, then `i` to resume the draft.

`:MimoriToggle` hides or restores the current view. Press `q` in a branch
to return to its parent. The main editing windows keep their files.

| Command | Action |
| --- | --- |
| `:Mimori`, `:MimoriAll` | Open the list of active and recent threads, or include archived threads. |
| `:MimoriWork [project]` | View work recorded by the CLI across threads, optionally filtered by project. |
| `:MimoriContext [source] [target]` | Browse worktrees, pull requests, issues and knowledge. Press `C` in a conversation or draft to keep it as the destination. |
| `:MimoriPR [number or URL]`, `:MimoriIssue [number or URL]` | Inspect the current GitHub PR or list issues. Supply a number or URL to go directly to one. |
| `:MimoriTrack [query]` | Search the selected Track vault and read saved notes. |
| `:MimoriNew [text]` | Open a draft for the current directory. A range appends the selected lines. Nothing is sent yet. |
| `:MimoriSend [text]` | Draft a reply. With a line range, include the selected code from a project file. |
| `:MimoriProfile` | Pick the profile for new threads. In a new draft it also changes that draft's target. |
| `:MimoriModel [id]` | Pick a model and effort for a draft or reply, or set the model ID directly. |
| `:MimoriRename [name]` | Name a draft or rename the open or selected session. |
| `:MimoriCommands`, `:MimoriFile` | Choose a local command or a project file to reference. |
| `:MimoriVoice[!]` | Start or stop dictation in a draft. From a thread, open a reply. Use `!` to cancel. |
| `:MimoriMode [plan\|default]` | Set the mode for the next send, or toggle it with `P`. |
| `:MimoriQueue`, `:MimoriDiff`, `:MimoriTerminal` | Manage follow-ups, review the current checkout or open a shell in the session directory. |
| `:MimoriSteer` | Send the current reply to the running turn. In the conversation, send the first queued message to that turn. |
| `:MimoriStop` | Confirm interruption of the selected turn. |
| `:MimoriStatus`, `:MimoriRefresh` | Check the selected profile and connection errors, or refresh the views. |

| Buffer | Keys |
| --- | --- |
| Thread list | Enter opens a thread. `A` toggles archived rows. |
| Conversation | `i` opens a reply, Backspace returns to the list. `y` confirms one approval or answers a question. `d` explicitly declines. Cancel a question picker to leave it pending. |
| List and conversation | `M` picks a reply model, `n` starts a draft, `x` stops, `p` pins, `a` archives or restores, `m` marks the current result read, `r` refreshes, `q` hides. |
| Draft | Type `/model` then Enter to choose a model and effort. Ctrl-S sends in insert or normal mode. In normal mode Enter also sends, `H` selects a harness for a new thread, `M` selects a model and `q` hides the draft. Use `:bwipeout!` to discard it. |

Drafts remain in this editor, one per reply target and one new draft per
editing tab. An editing tab and its Mimori tab share the same new draft.
A thread that is already open in another tab takes you back to that tab.
To follow up on code, leave the conversation open and switch back to the
editing tab that opened it (for example, with `gT`). In split mode, keep one
conversation visible alongside the file. Select lines in the file and run
`:'<,'>MimoriSend Review this change`. The draft shows the target, relative
path, line numbers and selected text. Nothing is sent until you submit.
Files outside the thread's working directory are rejected.

Archived threads reject sends. An ambiguous send
leaves the draft available for inspection. Check the thread before retrying.
If a harness reports failure, reply to edit the last input while the daemon
still has it. A failed launch without a native session opens a fresh draft.
After a stop request, the daemon gives the harness up to ten seconds to
acknowledge interruption before closing the connection.

To open beside your code, change `split` from `tab` to `below`, `above`,
`left` or `right`. Change local keys with
`keys = { submit = "<C-g>", stop = false }`. The other action names are
`send` (normal Enter), `profile`, `model`, `close`, `refresh`, `new`, `pin`, `archive`,
`read`, `open`, `toggle_archived`, `reply`, `list`, `allow`, `deny`, `commands`,
`mode`, `implement`, `queue`, `steer`, `diff`, `terminal`, `quote`, `changes_add`,
`changes_prev`, `changes_next`, `voice`, `history_up` and `history_down`.
Set `keys.slash_btw = false` to disable insert-mode Enter for `/btw`.
Setting `keys.slash_model = false` keeps insert-mode Enter unmapped unless
you explicitly enable `keys.slash_btw`. The send key still recognizes both
commands on the current line.
The default highlight links are `MimoriRunning`, `MimoriWaiting`, `MimoriDone`,
`MimoriError`, `MimoriMuted` and `MimoriRole`. Restart Neovim to change the
configured state directory or bindings.

## Bringing context into a thread

Press `C` in a draft, choose **Knowledge → Track**, enter a search term
and press Enter on a result. Press `a` to append a quote to your unsent
draft. To keep a reference for later, press `l` on the detail page and
choose a Work record. Open its link with Enter in `:MimoriWork`.

The [context guide](docs/context.md) covers GitHub, Bitbucket, Linear,
Jira, Track, Confluence, Git worktrees, account settings and the CLI.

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
`text`, `hl` and an optional `ref` with both profile and thread ID. Pass
`show_status = false` to `status.rows` to omit the status word and keep the
highlight, unread and pin markers, and title. Thread
summaries expose the requested `model` and `effort`, the last reported `actual_model`
(empty when unknown), status, unread and pinned flags, working directory, title,
counts of pending questions and approvals, `plan`, `can_steer`, the `queued` count and whether the session is resumable.
A BTW thread includes its parent's `ref` as `parent`. Prompt bodies, provider session
IDs and approval payloads stay out of this API. The title is saved even when
history is off. Use `/name` before sending to keep the first 72 characters of
a sensitive prompt out of the title.

The subscription receives a cached snapshot immediately, then updates.
Visible views share one refresh timer (`interval = 600` milliseconds).
Mimori notifies you of approval requests, questions, failures and
disconnections, even for hidden active threads. Completed and stopped
turns update their status silently. Set `notify = false` to disable these
notifications and stop watching hidden work once views unsubscribe.

## State and recovery

Use one private state directory per account environment. The default is
`MIMORI_STATE_DIR` or `stdpath("state") .. "/mimori-v2"`. Set the same explicit
absolute path in Neovim and Nagi when their app names differ. The daemon
retains its launch environment.

Opening the list does not launch a harness. Goda communicates over a private
Unix socket. Closing an editor leaves active turns and pending requests in
the daemon. It exits after 30 minutes without client requests when there
are no active turns or queued messages.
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
by this editor in the index. A correction is recorded only if both the
original turn and the correction opted in. This can include code, commands and tool output.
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
history, process reuse, resume, interruption, steering, branching, Plan mode, queued
follow-ups and work updates from the CLI. Separate tests use interactive
completion, temporary Git repositories and a local shell for review and quoting.
The voice tests use a simulated recorder to check insertion, cancellation
and send guards without accessing a microphone.
Run `go test -race ./...` for the CLI, storage and daemon.
The [Codex and Claude Code tests](providers/README.md#verification) use
local fixtures and require no paid model requests.

Run `./scripts/deslop` for an optional check of Go, the Claude JavaScript
provider, Python tests and the Swift voice helper. Nix supplies a pinned
[deslop-please](https://github.com/deterministic-machines/deslop-please).
Run `./scripts/deslop --all` to include known findings from `.deslop-please.allow`
(Go) and `.deslop-scripts.allow` (Python and Swift). Remove entries as you fix them.
