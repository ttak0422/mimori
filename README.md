# Mimori v2

Mimori is a local service for managing coding sessions from your editor.
The goal is to start a task, switch projects, and come back to the same
conversation and any pending approvals, even after restarting the editor.

**Development status.** The v2 branch is under development. The runtime and
editor integration are not yet available as a working release. The original
Mimori on `main` keeps its own installation and data.

## Accounts and providers

Choose the provider and account for each environment. Personal use does
not require an AWS account.

| Environment | Sign-in path | Current progress |
| --- | --- | --- |
| Personal Codex | Sign in to Codex with ChatGPT using an eligible plan. | The [App Server transport](https://github.com/ttak0422/mimori/pull/6) can read an existing ChatGPT login. A full turn billed against a subscription has not been tested. |
| Personal Claude Code | Sign in directly through the official Claude Code client with your own subscription. | Planned. Mimori does not yet run sessions using this sign-in path. |
| Work Claude Code | Use the AWS identity and region configured for Amazon Bedrock. | The [Claude Agent SDK adapter](https://github.com/ttak0422/mimori/pull/7) targets Bedrock only. Tests use a local fixture. Live AWS access and organization policies remain unverified. |

Mimori's design keeps credentials, settings, session IDs and storage separate
for each environment. If authentication fails, the operation must stop in
that environment. A work request must never fall back to a personal account.

See [Codex authentication](https://developers.openai.com/codex/auth/),
[Claude Code authentication](https://code.claude.com/docs/en/authentication)
and [Anthropic's credential policy](https://code.claude.com/docs/en/legal-and-compliance).
Mimori will not ask you to copy subscription tokens into its configuration.

## How sessions will work

- A Go daemon owns provider processes and tracks threads, turns and approvals.
  Disconnecting an editor leaves the daemon running. On reconnect, the editor
  requests the current state and outstanding decisions.
- Provider events determine progress and completion. Mimori requires no hooks,
  transcript scanning or manual progress reports. Sessions started outside
  Mimori stay under the original client's control.
- The planned Neovim client uses goda.vim and Komado. Other clients can use
  the same local service independently of Neovim.

## Running the development build

Build the goda.vim host with `nix build .#default` for personal Codex or
`nix build .#business` to include the Claude SDK and Node. The editor registers
`result/bin/mimori-goda` under the name `mimori`. The host starts a local
daemon on demand. The daemon exits after 30 minutes without a client when
no turns are active. Restarting the editor while a turn runs is safe.

Use a ChatGPT login in the Codex CLI on PATH. Codex turns request
`workspace-write` with on-request approvals. Review commands before accepting.
For Bedrock, supply AWS credentials, `AWS_REGION` and `MIMORI_BEDROCK_MODEL`
in the environment that starts the daemon. The daemon retains its launch
environment. Use a separate state root for each account or profile.

The private provider index stores the cwd, title (first 72 characters of the
first prompt), provider session ID, timestamp, status, pin and archive flags.
Recent chat output is held in daemon memory only. After a daemon restart the
next message resumes the provider session without loading old chat into the UI.
Providers may maintain their own history independently. Archiving hides a
thread, it does not delete provider history. A lost connection is shown as
disconnected. No prompt is automatically retried.
