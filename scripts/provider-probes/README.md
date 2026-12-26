# Local provider probes

Run `sh scripts/provider-probes/run.sh` from the Mimori checkout with Go 1.26,
the Codex CLI, Node 24 and npm on `PATH`. The runner exercises the same v2
adapters as the [individual test suites](../../providers/README.md#verification).
It stops on the first failed suite. npm installs the locked Claude Agent SDK and
its platform binary in a temporary copy, leaving the checkout's dependencies
alone. No global Claude installation or real credentials are needed.

* [Codex](../../internal/codex/server_test.go) uses stdio with a temporary
  `CODEX_HOME` and a loopback Responses fixture.
  The fixture holds the request open. The probe steers and interrupts the turn, checks the
  terminal notification, replaces the app server, and resumes the same thread.
* [Claude Code](../../providers/claude/bedrock.test.js) uses temporary CLI
  fixtures to check process reuse, approvals and recovery after a lost CLI.
  The SDK also runs against a loopback Bedrock endpoint and a simulated AWS
  event stream to test denial, resume, an approved fixture write, questions,
  steering during a tool call, interruption of an open request and an HTTP 403 error.

These probes do not exercise live AWS, organization policy, installed skills,
MCP servers, actual model behavior, or Codex approval requests. Never substitute
production credentials. The probes do not install hooks or start a Mimori daemon.
