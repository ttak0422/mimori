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

The [review probes](../../internal/runtime/review_harness_test.go) run the Go
daemon logic with isolated CLI processes and loopback model endpoints. They
check application instructions, a delegated file read, a question, and the
parent's automatic continuation. They verify the next user messages on
both a warm connection and a reopened session in normal and Plan modes.
Each provider also delegates to the other with an explicit target. The
probes count parent and child requests at each endpoint, verify the child's
driver, and check the review text stays out of application instructions.
Claude uses the SDK's bundled platform CLI
and Mimori's in-process MCP server.

These probes do not exercise live AWS, organization policy, installed skills,
external MCP servers, actual model behavior, or Codex approval requests. Never substitute
production credentials. The probes do not install hooks or start a Mimori daemon.
