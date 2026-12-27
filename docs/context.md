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
| `w`, `gL` | Toggle PR watching or load a failed GitHub Actions job on the selected row |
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

## GitHub reviews and checks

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
Cancel is the default. Other services are read-only.

For scripts, `mimori github prepare [PR_OR_ISSUE_URL]` returns the plan.
Omit the URL for the checked out branch. Give `mimori github publish --confirm`
one JSON object on stdin containing the original `plan`, an `action` and
any required fields. Actions are `comment`, `reply` (with `reply_to`),
`review`, `request-changes`, `approve`, `close-issue`, `reopen-issue` and
`create-pr` (with `title`). Include `body` for comments, replies, review
comments and change requests. The CLI rechecks the plan before making a
single write. If the result is uncertain, inspect GitHub before retrying.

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
