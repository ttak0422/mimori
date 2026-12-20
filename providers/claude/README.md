# Claude adapter

The Go daemon starts one Node 24 bridge per turn. The bridge uses the Claude
Agent SDK and exchanges structured messages with the daemon over stdio.
Loading the module starts no sessions.

## Accounts

- For `claude`, the Go adapter resolves the installed Claude Code CLI, checks
  its existing first-party Claude login using `claude auth status --json` and
  passes the same executable to the SDK. The allowed environment contains
  `HOME`, `PATH` and an optional absolute `CLAUDE_CONFIG_DIR`. An absent or
  incompatible login stops the turn.
- For `bedrock`, the daemon supplies a dedicated configuration directory,
  explicitly selected AWS environment variables, a region and a model.
  The SDK uses its bundled executable. Supply trusted endpoint configuration.

Keep the state roots separate. Neither path falls back to the other provider.
Project settings and automatic MCP discovery are disabled. Validate organization
requirements before using this configuration for work.

## Turns

Drain `messages()` once. Treat raw provider messages as sensitive. A successful
result with `is_error` false indicates completion. An interrupt request is
tracked separately from the outcome. The SDK calls `decide` for operations that
need approval. Only an explicit true approves. `AskUserQuestion` uses the
separate `ask` callback. Cancellation invalidates the pending request.
Call `close()` during shutdown.

Run `npm ci --ignore-scripts` and `npm test`. The tests use the real SDK,
dummy credentials, a loopback Bedrock endpoint, a fixture personal CLI and a
temporary working directory. They do not verify live AWS access, subscriptions,
organization policy, Skills or MCP.
