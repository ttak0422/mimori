# Mimori v2

A local service for managing Codex and Claude Code on Amazon Bedrock.
This branch is under development. It has no release or migration step yet.

The daemon owns provider processes. Closing an editor should leave the work
running. An editor reconnects to the daemon for current state and pending
decisions. Sessions started outside Mimori are outside its control.

## Design

- Go manages thread identity, turn state and pending requests. A provider
  thread ID is scoped to its provider and configuration.
- Codex uses App Server over stdio. Claude uses the official Agent SDK in a
  separate Node process with Bedrock selected explicitly.
- Provider events drive state. No hooks, transcript scans or manual progress
  commands are required. Never infer completion from elapsed time.
- Keep personal and business configuration, storage and credentials separate.
  Never retry a failed Bedrock request against a personal provider.
- The planned Neovim client uses goda.vim and Komado. It must be possible to
  run and test the daemon independently of an editor.

The original Mimori installation and data remain separate. Do not point this
development version at its state directory.
