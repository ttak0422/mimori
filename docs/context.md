# Work context

Open `:MimoriContext` from a project, or press `C` in the session list,
conversation or draft. Opening the menu makes no service request. Each lookup
runs the packaged `mimori` CLI in the source directory, independently of
Goda's command queue. Browsing requires no harness selection.

## Read and quote

| Command | Opens |
| --- | --- |
| `:MimoriPR` | GitHub PR for the checked out branch |
| `:MimoriPR 42` or `:MimoriIssue 9` | A GitHub PR or issue by number or full HTTPS URL |
| `:MimoriPRGraph https://github.com/owner/repo/pull/42` | Branch relationships for the selected PR |
| `:MimoriIssue` | Open GitHub issues in the repository |
| `:MimoriTrack design notes` | Track search results in the selected vault |
| `:MimoriContext track 101` | The saved body of Track note 101 |
| `:MimoriContext confluence 1234` | Confluence Cloud page by ID or page URL |
| `:MimoriContext linear APP-7` or `:MimoriContext jira APP-7` | Issue by key or URL |
| `:MimoriContext bitbucket 23` | Bitbucket Cloud PR by number or URL |
| `:MimoriContext worktree` | Git worktrees registered for this repository |

Use `:MimoriContext <source>` to browse a source. Track prompts for search
terms. Jira starts with assigned issues outside Done. The GitHub sources
are `github-pr` and `github-issue`. Search with `s` on a service or its
results. Narrow the query when more matches are available.

| Key | In the context buffer |
| --- | --- |
| Enter | Inspect a result, follow a reference or open the original |
| `s`, `r` | Search this service or refresh this view |
| `-`, `q` | Go back one page or return to the source view |
| `a` | Append the item, current comment, failed log or visual selection to the draft |
| `l`, `L` | Link the item or the originating saved session to Work |
| `W`, `n`, `x` | List Work, create a record there or confirm detaching a reference |
| `gV`, `gH` | Manage a Work task's acceptance check or see its verification history |
| `w`, `gL` | Toggle PR watching or load a failed GitHub Actions job on the selected row |
| `gP` | Trace a GitHub PR from a Work reference, list result or PR detail |
| `p` | Preview a GitHub write on a PR, issue or checked out branch |

Enter on a Track detail opens the local file in a separate tab. A worktree
opens in a new tab with its own working directory. An inline review comment
can jump to a current right-side line when the checkout matches the PR head.
Uncommitted changes can shift that line. Other remote details open an HTTPS
link. Refresh after switching checkouts or editing a note.

Quotes include the source and its identifier. The draft remains editable.
Review private text, paths and log output before sending. Quotes above the
64 KiB draft limit require a smaller visual selection. Service content
never triggers automatic replies or edits.

## Configure only the services you use

Mimori finds `mimori` beside the configured `mimori-goda`, or on PATH.
Set `context.cli` to override it. Supply credentials via the process
environment or `context.env` for Mimori CLI calls. Keep secrets out of the
repository, Work titles and saved command lines.

| Source | Configuration |
| --- | --- |
| Git worktrees | `git` on PATH and a local checkout |
| GitHub | Authenticated `gh` on PATH. For Enterprise, set `GH_HOST` to the selected host. |
| Track | `track` on PATH. Defaults to `track vault current`. Set `MIMORI_TRACK_VAULT` or `context.track_vault` to a registry name or absolute vault path. Set the Lua option to `false` to disable reads. |
| Linear | `MIMORI_LINEAR_API_KEY` for [Linear GraphQL](https://linear.app/developers/graphql). Search matches issue titles. |
| Jira and Confluence Cloud | `MIMORI_ATLASSIAN_SITE` such as `https://example.atlassian.net`, `MIMORI_ATLASSIAN_EMAIL` and `MIMORI_ATLASSIAN_TOKEN`. Set `MIMORI_ATLASSIAN_CLOUD_ID` for a scoped API token using the Atlassian gateway. |
| Bitbucket Cloud | `MIMORI_BITBUCKET_REPO` such as `workspace/repo` for lists and numbers. Use `MIMORI_BITBUCKET_TOKEN` for bearer auth, or also set `MIMORI_BITBUCKET_EMAIL` for basic auth with an API token. |

Track search is restricted to one vault even when multiple vaults are
registered. Opening a saved reference checks the canonical vault path
before reading the note ID. Select the original vault if it differs.
Search and `track cite` read saved content. An unsaved buffer may differ.
Jira and Confluence descriptions are plain text projections of Atlassian
Document Format. Open the original for media, embeds and formatting.

## Save a reference

Use `l` on a detail page to select existing work or start new work.
In `:MimoriWork [project]`, press Enter on a reference to fetch it or
on a session to reopen its conversation. Press `C` to manage links.
A completed record must be resumed to change it.
Work stores a source, target, optional title and the vault path for Track.
It keeps the activity history after detach. The Work database stores
these fields in plaintext, even with conversation history disabled.
Lookups alone never create work. Existing databases need no conversion.

```sh
export MIMORI_STATE_DIR="$HOME/.local/state/mimori-v2/personal"
mimori context track --query "release plan" --limit 10
mimori context github-pr
mimori context github-issue --list
mimori context jira --target APP-7
mimori context worktree --list

id=$(mimori work start --project editor --text 'Review the release plan' | jq -r .id)
note=$(mimori context track --target 101 | jq -e '.items[0]')
mimori work attach --id "$id" --source track --target 101 \
  --vault "$(echo "$note" | jq -r .vault)" --title "$(echo "$note" | jq -r .title)"
mimori work list --project editor
mimori work detach --id "$id" --source track --target 101 \
  --vault "$(echo "$note" | jq -r .vault)"
```

The context CLI returns JSON with `items`, optional `warnings` for partial
results and `more` for truncated lists. The default limit is 20, with a
range of 1–50. Use the returned `target` unchanged when attaching a remote
URL or absolute worktree path. Reads fail visibly when a service is
unavailable. A failed refresh keeps the last snapshot marked stale until
a successful refresh.

## Verify a Work task

Suppose a dashboard took 300 ms to open. Your target is at most 200 ms.
A 220 ms result is an improvement and still fails. A 200 ms result passes.
The numbers in this example are illustrative.

1. Press `W` on a session. Use `L` to link it to existing or new Work.
   The view is scoped to this profile and thread. Press `W` again to see
   all projects. From `:MimoriWork`, press Enter on a task to focus it in
   the context browser, or `C` to browse the project.
2. Press `gV` on the Work header to add a task with a condition. On an
   existing task, choose **Require verification for this task**.
   Choose pass/fail, an inclusive maximum, or an inclusive minimum.
   For a measurement, enter the unit, measured baseline and threshold.
3. Press `gV` on that task to record an observation. Identify the tester
   or run and include enough evidence to reproduce it, such as a revision,
   command and input size. Choose **Record unchecked** to record a missing
   prerequisite or invalidate a result after changing the code.
4. Press `gH` to see the task's conditions and observations, newest first.
   Press `-` to return. Press `a` on a current or historical record to
   quote just that check in an editable draft. In history, press `gV` on
   a repeated failure to compare it with the preceding failure under the
   same condition. The draft asks whether the two share a cause and how
   a regression test could catch it. With reviews enabled on the originating
   parent, `gV` on a task also offers an independent review draft. The
   reviewer can inspect the checkout and challenge the evidence. It
   cannot execute tests.
5. After a pass, choose **Mark this task done** in `gV`. A new failure,
   an unchecked observation or a changed condition reopens that task.
   Changing the condition starts a fresh count and preserves the history.
   Other tasks retain their existing completion rules.

With the same private `MIMORI_STATE_DIR` and CLI as the editor, the
equivalent numeric check looks like this.

```sh
id=$(mimori work start --project editor --text 'Dashboard startup' | jq -r .id)
task=$(mimori work expect --id "$id" --text 'Open 100 sessions' \
  --unit ms --before 300 --at-most 200 | jq -r '.tasks[-1].id')
mimori work verify --id "$id" --task "$task" --after 220 \
  --by 'local run 1' --text 'Cold start, 100 sessions'
mimori work verify --id "$id" --task "$task" --after 200 \
  --by 'local run 2' --text 'Same fixture after the change'
mimori work history --id "$id" --task "$task"
mimori work done --id "$id" --task "$task"
```

For an existing task, add `--task ID` to `expect`. Omit all measurement
flags for a behavior check. Supply `--result pass` or `--result fail`
instead of `--after`. Both kinds accept `--result unchecked` with a reason.
Decimals use a period, with no exponent or unit suffix. For retries, reuse
the same `--token` for one observation and a new token for a new run.
The editor also sends `--if-seq` with the latest `recent[0].sequence`
from the Work record. A concurrent edit requires a refresh. Scripts can
use the same guard for `expect`, `verify` and `done`.

`work list --provider PROFILE --session ID` returns linked, unfinished
Work. The board gets counts only for verification. Full records and
history contain plaintext user-supplied evidence, even when conversation
history is off. Keep secrets out. A source label is a claim by the person
recording the result. Mimori does not authenticate it, re-run a command,
track HEAD automatically, approve a PR or merge anything. Older clients
can read the original fields. They cannot overwrite a Work record that
has verification conditions.

## Follow a PR stack

Press `gP` on a PR or on a board session with a linked GitHub PR.
The dot marks the starting PR. Read the tree from the base toward its
dependent changes. A fork can depend on a branch in the base repository.
Its own branch cannot supply the base of a PR there. Multiple possible
parents are named explicitly. Cycles have a return arrow.

Rows show the signed-in GitHub user's direct review request, authorship or
assignment, then the CI rollup, review decision, conflicts and branch
when available. Enter opens a PR. Press `-` to go back a page, `r` to
re-read the graph, or `q` to return to the board or other source.
Following a relationship leaves Work links and watches unchanged.

Mimori uses the authenticated `gh` CLI. It follows matching open head
and base branches within the URL's repository and checks that their commit
IDs agree. Traversal stops at the default branch. A closed or merged starting
PR stands alone. The default is 20 PRs, with at most seven GitHub queries,
eight branch filters per query and 25 matches per filter. A partial graph
is labeled. Use `gP` on a boundary PR to continue. An inconsistent read
requires a refresh.

On the board `c` reads checks and review state for one explicitly linked
PR. It skips the discussion. A failed refresh keeps the last result marked
stale. Results also age out after five minutes. Press `c` to check again.
`r` on the board refreshes local sessions and Work only.

```sh
mimori work list --board
mimori context github-pr --target https://github.com/owner/repo/pull/42 --summary
mimori context github-pr --target https://github.com/owner/repo/pull/42 --graph --limit 30
```

## GitHub reviews and checks

The context view and the dashboard have independent watches. Use `gw` on a
dashboard PR link for monitoring that continues after the editor closes.
The parent owns the watch. `gW` opens activity and Enter shows the current
record. Watch changes reach the parent once per observed state. Unlinking,
stopping a watch and completing Work are separate actions. See
[PR monitoring](orchestration.md#pull-requests-and-issues).

Use `w` on an open or draft PR to check that PR every minute while the
view is visible. Changes to the head, state, checks, review decision or
discussion trigger a notification. Watching stops on navigation, a hidden
view, a failed lookup, a closed or merged PR, or editor exit. Inline review
comments include up to the latest 100 updates. `gL` checks the job's
repository and head, then shows up to the last 128 KiB of failed steps.

Use `p` to comment, reply to an inline review comment, review a PR,
approve, request changes, or close or reopen an issue. On a worktree
it creates a draft PR against the repository default branch. The published
branch must match the local commit. Push any new commits separately.
Review the account, target, revision and text in the confirmation dialog.
Cancel is the default. This context menu publishes to GitHub. The
`mimori issue` CLI also supports confirmed Linear and Jira writes.

For scripts, `mimori github prepare [PR_OR_ISSUE_URL]` returns the plan.
Omit the URL for the checked out branch. Give `mimori github publish --confirm`
one JSON object on stdin containing the original `plan`, an `action` and
any required fields. Actions are `comment`, `reply` (with `reply_to`),
`review`, `request-changes`, `approve`, `close-issue`, `reopen-issue` and
`create-pr` (with `title`). Include `body` for comments, replies, review
comments and change requests. The CLI rechecks the plan before making a
single write. Additional actions include `edit`, `ready`, `update-branch`,
`push`, `rerun`, `merge` and `queue`. Use `github prepare-push` for a push.
If delivery is uncertain, inspect GitHub and `mimori github writes` before
resolving the receipt. A watch notification never authorizes a write.

## Lua integration

```lua
require("mimori").setup({
  context = { track_vault = "research", watch_interval = 60000 },
  keys = { context = "C", context_publish = false },
})
require("mimori").context({ source = "track", query = "release plan" })
require("mimori").lookup({ source = "github-pr", list = true }, function(result, err)
  if err then return vim.notify(err, vim.log.levels.WARN) end
  vim.print(result.items)
end)
```

Set the options in your existing setup call. The watch interval is in
milliseconds with a minimum of 15000. The local key names are `context`,
`context_search`, `context_work`, `context_add`, `context_attach`,
`context_session`, `context_detach`, `context_watch`, `context_log`,
`context_publish`, `new`, `open`, `close`, `back` and `refresh`.
Set a key to `false` to disable it. On `User MimoriContextChanged`,
`require("mimori.context").summary()` returns display metadata for the
visible item, or nil. Reading a summary makes no network request.
