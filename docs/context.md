# Work context

Search for project material with `mimori context` and attach selected references
to a Work record for later use.

## Configure only the services you use

Supply credentials via the process environment. Keep secrets out of the
repository, Work titles and saved command lines.

| Source | Configuration |
| --- | --- |
| Git worktrees | `git` on PATH and a local checkout |
| GitHub | Authenticated `gh` on PATH. For Enterprise, set `GH_HOST` to the selected host. |
| Track | `track` on PATH. Defaults to `track vault current`. Set `MIMORI_TRACK_VAULT` or `--vault` to a registry name or absolute vault path. |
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
unavailable.
