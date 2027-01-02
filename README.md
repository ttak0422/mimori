# Mimori v2

Mimori runs coding sessions from Neovim and Nagi. Open a thread in a dedicated
tab, send a message, switch tabs and come back to a pending approval or
question. A detached daemon keeps work running when the editor closes.
Komado can optionally display thread status.

Open `:MimoriDashboard` to see which conversations and workflows need you.
The [orchestration guide](docs/orchestration.md) covers delegation, the CLI,
automation and remote work. The [acceptance matrix](docs/acceptance.md)
links each requirement to a test and records what remains unverified.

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
  history = true,
  notify = true,
})
```

Open a project and run `:MimoriNew`. If there is no saved choice, select
a locally available harness, even if only one is available. Type a prompt
and press Ctrl-S. Cancelling the picker preserves the draft and leaves
the saved choice unchanged.

Mimori reads the local selection from `default-profile` in the state directory
for each new draft. Use `:MimoriProfile` or press `H` in a new draft to
change it. Existing conversations keep their own selection. An explicit
`thread configure` can replace the native session and change providers.
Opening the thread list, board or sidebar never chooses a harness.

### See which sessions need you

Run `:MimoriDashboard` (also `:MimoriBoard`) or press `B` in the list or a conversation.
The dashboard uses a Neovim scratch buffer, extmarks and a window-local winbar.
Press `gW` to cycle through activity, sessions and both. Activity includes
workflow runs, schedules, PR watches, remote tasks and transfers. On a
workflow approval, Enter opens the choices and asks for a reason.
Move by session with `j` / `k` or the arrow keys, or jump between groups
with `[` / `]`. Press Enter to visit the selected conversation. Press `B`
there to return to it on the board. A refresh follows the profile and
thread ID even if the row moves to a different group.

| Group | What to do |
| --- | --- |
| Needs you | Open the conversation for a question, approval, failed run or uncertain review. Answer with `y` in the conversation. |
| Done · unseen | Read the latest completed reply. Press `m` to mark that result read. The PR can still have failing checks. |
| Waiting | Inspect the parent with `gC`, visit a reviewer with `R` or check the reason from `mimori work block`. |
| Working | Inspect running or stopping turns. The shell count includes hidden local shells opened by this editor. |
| Idle | Revisit the remaining sessions. Archived sessions are available in `:MimoriAll`. |
| Offline | Check `:MimoriStatus` and retry with `r`. The board retains the last known rows separately. |
| Settled | Browse the five most recently settled conversations. Open **Show N more** to see the rest or **Show less** to collapse them. |

Use `gO` or `:MimoriOrganize` and choose **Mark settled** to move a conversation
to the bottom of the dashboard. For a running conversation, choose **Settle on success**.
Press Enter on **Show N more** to jump to the first additional conversation.
Choose **Reopen** or send a new message to return to the active groups.

The header summarizes active sessions. The age at right shows the time
since the last turn update. **Settled** rows use the time you marked
them settled for both ordering and age, falling back to the last turn
update for older records. Narrow panels put the title and references on
continuation lines. Use `?` for keys and `B` or Backspace for the flat list.
Press `gC` on a parent for the full tree, including children with pending
questions. Use `gJ` for background processes and native provider tasks.
A pending result delivery and an unread completion have separate counters.

Use `:MimoriDashboard!` to mount the component in the current window.
A host can supply its own window after setup.

```lua
local board = require("mimori").dashboard.mount(vim.api.nvim_get_current_win())
board.refresh()
-- When the host closes this component
board.unmount()
```

Mounting the same window again returns its existing handle. Unmount restores
the previous buffer, view and window options if the component still owns
the window. A window with `winfixbuf` must first allow buffer changes.
`require("mimori").dashboard.open()` uses the configured Mimori layout.

To show a PR or ticket, press `C` from a saved session, then `L` to link
the session to a Work record. Open the PR or ticket and use `l` to attach
it to the same record. The board reads unfinished Work locally. Use `o`
to open a link, `c` to fetch the selected PR's checks, or `gP` for its
[branch relationships](docs/context.md#follow-a-pr-stack). Opening the
board makes no requests to GitHub or other issue trackers.

Press `W` for the selected session's unfinished Work. For example, a
completed reply can still show `Work 0/1 · 1 failed`. The count compares
passing [acceptance checks](docs/context.md#verify-a-work-task) with all
required checks across linked Work. A repeat counts a currently failing
check with at least two recorded failures under the same condition.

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

### Draft an audit

Type `/audit slow dashboard startup` in a draft and press Enter. Choose
a topic, edit the request and send it when ready. Cancelling keeps the
original command and scope. The menu covers history and retention, CPU and
memory, tool delays, slow user actions, repeated failures, redundant code,
cost, PR and issue triage, test quality and the CI critical path.

Choosing a topic inserts text locally. It never collects logs, changes
retention or launches an agent. The request asks for a read-only assessment
with evidence, impact and risk. Permissions still come from the chosen
harness and mode. Use `/plan` for the harness's planning controls.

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
effort and mode. Press `Q` to edit, reorder, steer or remove a pending
message. Ctrl-S saves an edit in place with its settings and attachments.
A change in another editor invalidates the old selection. Stopping,
failure and disconnection pause the queue. Choose **Resume queue** to
continue. The daemon keeps pending text in memory by default. CLI callers
can retain a queued input until an explicit expiry time. Review retained
messages before resuming them after a restart.

### Asking another agent for a review

Start a new main conversation with `:MimoriNew` and ask, for example,
“Have a separate reviewer inspect the current diff for a regression.
Verify the finding and explain it to me.” Send the prompt as usual.
Mimori supplies the instructions and tools automatically. The model
decides whether to call them. A delegated review and the parent's
continuation can incur additional model charges. Set `reviews = false` in
`setup` to disable these tools for new threads. Older conversations keep
their original capabilities.

A parent can ask for several reviews or delegate implementation, research,
design, testing or general work. Specify the role, provider and whether each
worker needs its own Git worktree in your request. Use `gC` to visit a child
or sibling. To review unpublished changes from two workers, ask the parent
to give the reviewer both completed task IDs.

A simple review inherits the harness, model, effort, mode and working directory.
It starts with the task the parent wrote. Mimori does not copy the parent's
conversation, queued messages or drafts. The reviewer can list directories,
read text, inspect Git changes and ask you a question. It sees the current
checkout, including other people's edits. It cannot edit files, run shell
commands or delegate further through Mimori.

* Press `R` or run `:MimoriReview` on the parent to open its latest
  **↳ Review**. Use the same action on a reviewer to return to the parent.
* When **Reviewer asks** appears, open the reviewer and press `y` to answer
  or `d` to decline. You can close the editor and answer from another one
  using the same state directory.
* Press `x` on the reviewer to cancel just that review. Stopping an active
  parent also stops its running reviewer. If the parent already finished,
  `x` on the parent offers to stop the outstanding review.

The parent can collect a report during its turn. Otherwise Mimori batches
ready reports for the same parent run and continues it before queued
follow-ups. Reports that arrive during delivery join a later batch.
Opening the review or marking it read leaves delivery unchanged. A stopped
parent, a replaced working directory or an uncertain delivery prevents
automatic continuation. Check the review before submitting a new request.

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
Mimori keeps the draft separate from its application instructions and task data.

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

Codex and Claude Code receive a short instruction to use Markdown and
language tags on code examples unless you request a different format.
In Nagi with `:NagiInline`, Mimori passes the conversation text to
`nagi.render` as Markdown. The session keeps its `mimori` filetype and keys.
Tables and headings render in place. Closed `mermaid` and `html` fences
show diagrams and static HTML previews, even when other messages contain
image links. Nagi skips local and remote Markdown images. Incomplete fences
stay visible as source while the reply streams. Mimori suspends previews
while a decision is pending so the entire request stays readable.

The Darwin Nix build also previews standalone HTML blocks and attached
figures using Mimori's isolated viewer. Use `:MimoriFigures` to interact
with a figure. Older Nagi builds use the Markdown preview and Mimori's
HTML snapshots, and show source for transcripts with image references.

Other Neovim clients and the history above a panel draft use Tree-sitter
highlighting, including installed parsers for embedded languages. The draft
shows plain text if a parser is unavailable or the page needs more than
32 KiB of Markdown context.

Select lines and press `gM` to read that selection, or use `gA` for a complete
assistant answer. The disposable Markdown split leaves the chat and draft
intact. Press `q` to return. The reader also supports Nagi previews.
Use `gL` to choose an older run. On the Darwin Nix build, `gF` opens an
explicitly selected figure from the assistant in an isolated viewer.
Dashboard rendering always stays inside Neovim.

`:MimoriToggle` hides or restores the current view. Press `q` in a branch
to return to its parent. The main editing windows keep their files.

| Command | Action |
| --- | --- |
| `:Mimori`, `:MimoriAll` | Open the list of active and recent threads, or include archived threads. |
| `:MimoriDashboard[!]`, `:MimoriBoard` | Group sessions and activity. The bang embeds the dashboard in the current window. |
| `:MimoriAgents`, `:MimoriJobs` | Browse related agents (`gC`) or background tasks (`gJ`). |
| `:MimoriRuns`, `:MimoriOrganize` | Inspect runs and changes (`gL`) or manage visibility, names and groups (`gO`). |
| `:MimoriAnswer`, `:'<,'>MimoriMarkdown`, `:MimoriFigures` | Open a final answer, selected lines or an attached figure. |
| `:MimoriGoal`, `:MimoriRemote`, `:MimoriTransfer` | Control a goal (`gT`), delegate remotely (`gR`) or transfer a conversation (`gX`). |
| `:MimoriPRGraph <URL>` | Explore the GitHub PRs stacked above or below this PR. |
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
| `:MimoriReview` | Switch between a parent and its latest reviewer. |
| `:MimoriStop` | Confirm interruption of the selected turn. |
| `:MimoriStatus`, `:MimoriRefresh` | Check the selected profile and connection errors, or refresh the views. |

| Buffer | Keys |
| --- | --- |
| Thread list | Enter opens a thread. `A` toggles archived rows. |
| Board | `j` / `k` or arrows select, `[` / `]` jump groups, Enter opens, `T` opens the local shell, `o` follows a link, `c` checks a GitHub PR and `gP` shows the stack. |
| Linked Work | Press `W` in a conversation, list or board. In Work, `gV` manages a task's checks and `gH` opens their history. Use `a` to draft a request from one record, or `gV` in history to compare two failures. |
| Conversation | `i` opens a reply, Backspace returns to the list. `y` confirms one approval or answers a question. `d` explicitly declines. Cancel a question picker to leave it pending. |
| List, board and conversation | `B` switches to or from the board, `M` picks a reply model, `n` starts a draft, `R` switches between a parent and its reviewer, `x` stops, `p` pins, `a` archives or restores, `m` marks the current result read, `r` refreshes, `q` hides. |
| Draft | Type `/model` then Enter to choose a model and effort. Ctrl-S sends in insert or normal mode. In normal mode Enter also sends, `H` selects a harness for a new thread, `M` selects a model and `q` hides the draft. Use `:bwipeout!` to discard it. |

Drafts remain in this editor, one per reply target and one new draft per
editing tab. An editing tab and its Mimori tab share the same new draft.
A thread that is already open in another tab takes you back to that tab.
To follow up on code, leave the conversation open and switch back to the
editing tab that opened it (for example, with `:tabprevious`). In split mode, keep one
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
`mode`, `implement`, `queue`, `steer`, `review`, `diff`, `terminal`, `quote`, `changes_add`,
`changes_prev`, `changes_next`, `voice`, `history_up` and `history_down`.
The board uses `board`, `board_next`, `board_prev`, `board_down`, `board_up`,
`board_next_group`, `board_prev_group`, `board_help`, `board_link`,
`board_checks` and `pr_graph`. The context browser also uses `pr_graph`.
Use `linked_work` for `W` on a session and `work_verify`, `work_history`
and `context_add` for `gV`, `gH` and `a` in the Work context.
Set `keys.slash_btw = false` to disable insert-mode Enter for `/btw`.
Setting `keys.slash_model = false` keeps insert-mode Enter unmapped unless
you explicitly enable `keys.slash_btw`. The send key still recognizes both
commands on the current line.
The default highlight links are `MimoriRunning`, `MimoriWaiting`, `MimoriDone`,
`MimoriError`, `MimoriMuted` and `MimoriRole`. Restart Neovim to change the
configured state directory or bindings.
Board highlight groups use the `MimoriBoard` prefix with `Needs`, `Done`,
`Waiting`, `Working`, `Idle`, `Title`, `Link` and `Rule`.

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

For a task that needs evidence, `work expect` defines an observable
condition or numeric threshold. `work verify` records the outcome. Only
that task requires a passing result before `work done`. See the
[verification walkthrough](docs/context.md#verify-a-work-task) for examples.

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
Both side chats and reviewers include their parent's `ref` as `parent`.
`reviewer` identifies the read-only child. `review_child` links the parent
to its latest review. `review_state` and `review_delivery` separate progress
from return of the result. A compact panel can use `active_children`,
`pending_children`, `unknown_children`, `unread_reports`, `background`,
`waiting_jobs`, `needs_input`, `goal_state` and `retry_at`. Prompt bodies, provider session
IDs and approval payloads stay out of this API. The title is saved even when
history is off. Use `/name` before sending to keep the first 72 characters of
a sensitive prompt out of the title.

The subscription receives a cached snapshot immediately, then updates.
Visible views share one refresh timer (`interval = 600` milliseconds).
Mimori notifies you of approval requests, questions, failures and
disconnections, even for hidden active threads. The CLI can request a
first-result notification. Set `notify = false` to disable these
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
Older indexes acquire this identity on first resume or history recovery.

The first delegated review creates `orchestration.db` in the private state
directory. It holds request fingerprints, IDs, model settings, progress
and delivery decisions. Review tasks, reports and answers stay out of that
database. A daemon restart never replays an uncertain launch or delivery.
If the request was lost before launch, send it again from the parent.
Review transcripts follow the initiating turn's history setting below.

The first write to a legacy thread index creates `threads.v1.json` and
atomically installs the versioned `threads.json`. Stop older daemons before
upgrading. A backup may contain conversation history. Treat both files as private.
Work, workflow runs, access grants and publication receipts have separate
stores. Read the [retention and recovery guide](docs/orchestration.md#retention-and-recovery)
before enabling scheduled work or moving a conversation.

The private `threads.json` includes titles, working directories, native
session IDs, activity timestamps, results and flags. **Neovim saves conversation
history by default.** The index includes a recent transcript (up to 128 KiB
per thread) and separate bounded run records. These can include code, commands
and tool output. Stored text is plaintext, shared with all clients using that
directory. Open a conversation to read it without sending a message.

If a local Codex conversation has a session ID but no transcript, opening it
can start a short-lived Codex app server to read the saved conversation.
Mimori saves the recovered user and assistant text for later opens. It reads
up to 100 recent turns within the transcript limit. This does not resume the
session or start a turn. Side chats, delegated tasks and reviews are excluded.
If loading fails, use `:MimoriRefresh` in the conversation to retry.

Set `history = false` to skip Codex history recovery and keep new turns from
this editor in memory only. A private turn also prevents automatic imports
from that thread on later opens. The option does not erase prior records or
control a provider's own storage. Corrections are saved only when both the
original turn and the correction have history enabled. Question
answers are sent directly to the provider. Free-text answers use a temporary
buffer and stay out of Neovim's input history. Press Enter to submit or
Escape to leave the question pending. A provider may repeat sensitive
information in its output or retain separate history. Archive hides a thread
and leaves its history intact.

## Verification

Run `nix flake check` on a supported host. The pinned Neovim is 0.13.0.
The editor tests use a temporary
home, the packaged Goda host and simulated Codex servers across editor
processes. They cover review delegation, questions across editor restarts,
single delivery, approvals, reconnection, pinning, archiving,
history, process reuse, resume, interruption, steering, branching, Plan mode, queued
follow-ups and work updates from the CLI. Separate tests use interactive
completion, temporary Git repositories and a local shell for review and quoting.
The voice tests use a simulated recorder to check insertion, cancellation
and send guards without accessing a microphone.
Run `go test -race ./...` for the CLI, storage and daemon.
The [Codex and Claude Code tests](providers/README.md#verification) use
local fixtures and require no paid model requests.

After building, `python3 tests/bench_work_board.py ./result-mimori/bin/mimori`
creates 100 linked sessions with 800 acceptance checks in a temporary
database. It checks the counts and times 25 identical board reads after
one warm-up. Times include process startup and JSON output. The editor
render and fixture setup are outside the measurement.
