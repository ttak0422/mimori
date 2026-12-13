# Claude on Bedrock

This private Node 24 module wraps a single Claude Agent SDK query. The Go
daemon bridge will own the process, request IDs and persistence. This module
does not listen on a socket or start any work on import.

Pass an explicit business environment, working directory, model, tool list and
prompt to `start`. Use an isolated HOME and CLAUDE_CONFIG_DIR. The daemon must
supply trusted endpoint configuration. Settings from disk and automatic MCP
discovery are disabled for this first integration. Do not deploy it to a
workspace that requires existing project settings without validating them.

Drain `messages()` once. Treat raw provider messages as transient and sensitive.
Only a successful result with is_error false indicates completion. A missing
result throws. An interrupt request is tracked separately from the outcome.
The SDK calls `decide` for operations that need approval. The callback receives
a copy of the input and an abort signal. Only an explicit true approves.
Call `close()` during shutdown.

Run `npm ci --ignore-scripts` and `npm test`. The tests use the actual SDK,
dummy credentials, a loopback Bedrock fixture and a temporary working directory.
They do not validate live AWS access, organization policy, Skills or MCP.
