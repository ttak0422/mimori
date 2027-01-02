# Orchestration acceptance checks

The 74 IDs below match the Track note *mimori のオーケストレーション実装項目と受け入れ試験*.
Each link opens a representative local test. For Go, prefix the link text
with `Test` when using `go test -run`. See [the operator guide](orchestration.md)
for the corresponding commands.

The first demonstration covers A1–A8, B1–B6, B8, C1, C4, D3 and F1–F2.
The other checks cover production concerns such as migration, revocation,
latency and recovery as well as additional features. The local tests
exercise Mimori's behavior. They do not establish compatibility with the
T3 wire format or guarantee that a paid model will choose a particular tool.

## Reproduce

```sh
go vet ./...
go test -count=1 -race -timeout 150s ./...
sh scripts/provider-probes/run.sh
nix flake check --no-write-lock-file --print-build-logs
nix build .#default .#neovim --out-link result-mimori
python3 tests/bench_orchestration.py ./result-mimori/bin/mimori-goda --samples 25
python3 tests/bench_work_board.py ./result-mimori/bin/mimori
```

To test Nagi integration, set `NAGI_RUNTIME` to the application's
`Contents/MacOS/Runtime` directory or a Nagi checkout's `src/Nagi/Runtime`.
These checks use Nagi's Lua layout code with simulated native callbacks.

```sh
nvim -u NONE -i NONE -n --headless -l tests/nagi_session.lua "$PWD" "$NAGI_RUNTIME"
nvim -u NONE -i NONE -n --headless -l tests/nagi_reader.lua "$PWD" "$NAGI_RUNTIME"
```

The [provider probes](../scripts/provider-probes/README.md) use the real Codex CLI
and the SDK's Claude Code CLI with loopback responses. All four combinations
of review owner and child ran in default and Plan modes. The probes check
which CLI handles each request, the read-only tool set, the question,
delivery and ordinary turns on both a warm and a reopened connection.

The packaged editor checks use Neovim 0.13.0, a temporary home and Goda.
After a fresh daemon and editor start, [the embedded dashboard test](../tests/e2e/editor.lua)
opens the board over an unsaved buffer. Closing it restores the text, modified
flag, window bar and cursor without opening another tab or window.

The local run on Apple silicon also included 21 Node adapter tests,
an isolated WebKit snapshot and the Nagi Lua reader. The latter checks the
selected Markdown text, table extmarks, Mermaid request, blocked file and
URL images and return to the chat. Linux amd64 and arm64 were cross-compiled
with CGO disabled. Repeat the native UI and integration tests on each host
where they will be used.

External services in these tests are fixtures. Separate account testing
would be needed for real model choices, provider billing, enterprise Git
permissions, live CI and issue transitions, SSH between physical machines
and an externally delivered webhook. No credentials, production messages,
repository pushes or merges are required for the local suite.

## Local measurements

On 2026-12-30 JST the same Go 1.26.8 toolchain built the starting working
tree (based on `a7ba703a0446`, including the earlier local changes) and this
implementation. Three pairs ran in alternating order. Each cell below is the
median of the three per-run statistics. Each run issued 25 summary reads
and 25 interrupt trials with two readers using the editor socket protocol.

The fixture restores a legacy 11,114,682-byte file with 50 parents, 50 side
chats and 500 archived sessions. A mock provider streams more than 1 MiB
of Japanese text, then asks a question. Notification latency ends when a
poll first sees the question. Stop acknowledgement ends when the command
returns. Completion waits for a terminal interrupted state. This excludes
Neovim's refresh interval, drawing and actual model latency.

| Metric | Starting tree | Updated tree |
| --- | ---: | ---: |
| Summary median / p95, ms | 1.052 / 2.567 | 1.385 / 2.774 |
| Question observed median / p95, ms | 15.412 / 17.103 | 17.708 / 18.372 |
| Stop accepted median / p95, ms | 1.636 / 3.072 | 1.926 / 3.389 |
| Stop completed median / p95, ms | 19.438 / 22.075 | 12.088 / 14.110 |
| List response, bytes | 179,253 | 179,266 |
| One detailed response, bytes | 283,261 | 283,274 |
| Child process CPU time, seconds | 1.321 | 0.969 |
| Peak resident memory, MiB | 258.81 | 81.92 |
| State growth including migration backup, bytes | 56,787 | 11,184,056 |
| State growth excluding the one-time backup, bytes | 56,787 | 69,374 |

The updated version used less peak memory and finished interruption sooner.
Summary reads, question detection and initial stop acknowledgement took
slightly longer. The original index is kept once for recovery. The runtime
streams each checkpoint and caches at most 16 MiB of encoded restored text
per daemon. A change to the retained text invalidates its cache. Data such
as visibility and expiry is recomputed on every checkpoint.

The socket reserves separate capacity for 8 detail reads, 8 summaries,
16 control requests, 64 waits and 24 other calls. One saturated group
cannot use another group's slots. The overload test blocks readers and
then answers one thread and interrupts another.

In a separate 25-read trial of 100 Work records with 800 checks, both
builds returned 14,992 bytes. The median CLI time was 6.374 ms initially
and 8.629 ms after the change. This includes process startup and excludes
fixture creation, the warm-up read and editor rendering. These figures
describe one host and workload. They are not release thresholds.

## A · Identity, persistence and access

| ID | Expected behavior | Representative checks |
| --- | --- | --- |
| A1 | Keep environment, provider, thread, connection, turn and attempt identities separate. | [ReviewScopeAcrossStateRootsAndProviders](../internal/orchestration/store_test.go), [AdmitConcurrentReplayAndInterrupt](../internal/runtime/control_test.go) |
| A2 | One writer per state root. A cold summary creates no DB or daemon. | [ReadOnlyAndVersion](../internal/orchestration/store_test.go), [CLISummaryReadsDoNotInitialize](../cmd/mimori/operations_test.go), [ConcurrentAdmissionHandoffAndPrivacy](../internal/orchestration/store_test.go) |
| A3 | Commit a receipt, event, state and launch together. Reject changed input for an existing key. | [AdmissionRollsBackWithOutbox](../internal/orchestration/store_test.go), [AtomicAdmission](../internal/journal/journal_test.go), [ConcurrentDelegationRetryAtCapacity](../internal/runtime/budget_test.go) |
| A4 | Dispatch only accepted work. Recover known-unsent requests and hold uncertain delivery. | [ColdMigrationAndAdmissionBoundaries](../internal/runtime/control_test.go), [LostReplyAndAbruptExit](../internal/orchestration/store_test.go), [MissingOrConsumedCommandPreventsDispatch](../internal/orchestration/store_test.go) |
| A5 | Versioned transport, separate wait, history, summary and control capacity. A disconnected wait leaves the run alive. | [SlowReadersAndWaitDisconnectDoNotStopOrBlockWork](../internal/runtime/socket_limits_test.go), [ReadOnlyAndVersion](../internal/orchestration/store_test.go) |
| A6 | Strip unapproved text. Recover retained requests only within consent and expiry. | [ConcurrentAdmissionHandoffAndPrivacy](../internal/orchestration/store_test.go), [RetainedQueueAttachmentScopeAndExpiry](../internal/runtime/control_test.go), [OutputContractsAcrossTurnsRestartAndExpiry](../internal/runtime/control_test.go) |
| A7 | Inherit an instance's model and effort, clear overrides, reject unsupported values and empty allowlists. | [NamedInstanceInheritsItsOwnModel](../internal/runtime/workspace_test.go), [ProviderFiltersAndCorruptRegistryFailClosed](../internal/project/project_test.go), [CodexModels](../internal/runtime/codex_server_test.go) |
| A8 | Recheck Plan, project, instance, actor and tool restrictions at use. | [ProjectOverridesAndUserUpdates](../internal/runtime/updates_test.go), [PeerScopeIsCheckedAtUse](../internal/runtime/application_test.go), [ConnectorApprovalRechecksScope](../internal/runtime/connector_test.go) |
| A9 | Migrate the legacy array once. Check backup, restart, rollback, version refusal and invalid files. | [ColdMigrationAndAdmissionBoundaries](../internal/runtime/control_test.go), [IndexRejectsUnexpectedFilesAndMalformedStream](../internal/runtime/control_test.go), [ReadOnlyAndVersion](../internal/orchestration/store_test.go) |

## B · Delegation and delivery

| ID | Expected behavior | Representative checks |
| --- | --- | --- |
| B1 | Bind a task to its live caller without copying parent history. Pin the chosen checkout. | [ReviewDirectResultAndReplay](../internal/runtime/review_test.go), [DelegateWorktreeAndFollowUp](../internal/runtime/delegation_test.go), [CrossProviderRoles](../internal/runtime/delegation_test.go) |
| B2 | Return a failed receipt even before a native ID. Distinguish requested and observed models. | [FailedLaunchBeforeNativeID](../internal/orchestration/store_test.go), [CodexModelSwitch](../internal/runtime/codex_server_test.go), [ClaudeModelSwitch](../internal/runtime/claude_test.go) |
| B3 | Wait for completion or input. Timeout and disconnection preserve progress and delivery. | [TaskWaitDoesNotSpendTheReceipt](../internal/runtime/delegation_test.go), [SlowReadersAndWaitDisconnectDoNotStopOrBlockWork](../internal/runtime/socket_limits_test.go) |
| B4 | A reply alone cannot settle a pending question, grandchild or required job. Detach optional work. | [GrandchildQuestionDelaysResult](../internal/runtime/delegation_test.go), [ExplicitBackgroundWaitReleaseAndScopedCancellation](../internal/runtime/background_test.go) |
| B5 | Keep the last usable report, evidence, tests and responsible run. Reject missing reports. | [DelegatedReportAndUnrelatedContinuation](../internal/runtime/delegation_test.go), [ReviewNoReport](../internal/runtime/review_test.go) |
| B6 | Batch sibling reports. Race direct collection against notification without consuming on inspection. | [SiblingCollectionAndDelivery](../internal/runtime/delegation_test.go), [OnlyOneResultConsumer](../internal/orchestration/store_test.go), [SiblingQuestionsAndCompetingReaders](../internal/runtime/contention_test.go) |
| B7 | A follow-up gets a fresh receipt. An unrelated later turn cannot replace the earlier report. | [DelegateWorktreeAndFollowUp](../internal/runtime/delegation_test.go), [DelegatedReportAndUnrelatedContinuation](../internal/runtime/delegation_test.go), [PurgeKeepsClosedTaskIdentityWithoutReusingResults](../internal/runtime/delegation_test.go) |
| B8 | Stop only the selected task, run or verified family, including background dependencies. | [FamilyStopAfterChildReplyAndPendingBackground](../internal/runtime/delegation_test.go), [ReviewStopAndHumanDecisions](../internal/runtime/review_test.go), [CancellationRacingLastAnswer](../internal/runtime/contention_test.go) |
| B9 | A single slot can move from child to grandchild. Enforce depth, total, concurrent, time, token and instance limits. | [DelegationCapacityHandsOffSingleSlot](../internal/runtime/budget_test.go), [DelegatedUsageAndDeadline](../internal/runtime/budget_test.go), [RateLimitOnlyPausesSpecificInstance](../internal/runtime/context_test.go) |

## C · Providers and human input

| ID | Expected behavior | Representative checks |
| --- | --- | --- |
| C1 | Bind provider tools to the current session and caller. Reject stale and unrelated tool calls. | [LiveApplicationTools](../internal/runtime/application_test.go), [ApplicationNotInherited](../internal/runtime/application_test.go), [ReviewSettingsAndUnavailableConnections](../internal/runtime/review_test.go) |
| C2 | Correlate early native child events. Do not stop unrelated Codex turns on the shared server. | [EarlyNativeChildEventsAndUnrelatedTurn](../internal/runtime/background_test.go), [SharedCodexServer](../internal/runtime/codex_server_test.go) |
| C3 | Keep Claude task starts, child streams and terminal notifications distinct. | [tasks.test.js](../providers/claude/tasks.test.js), [ClaudeReuseAndIsolation](../internal/runtime/claude_test.go) |
| C4 | Keep private inputs and execution approvals out of public answers. Check changed patches and one-shot decisions. | [QuestionQueryAndScopedReplyExcludePrivatePrompts](../internal/runtime/contention_test.go), [FileApproval](../internal/runtime/file_changes_test.go), [OneShotQuestions](../internal/runtime/session_test.go) |
| C5 | Use expiring one-use stdin. Decline, timeout, stop and report progress without recording the secret. | [SecretIsOneShotAndSeparate](../internal/runtime/secret_test.go), [ProjectOverridesAndUserUpdates](../internal/runtime/updates_test.go) |
| C6 | Track jobs, select which block settlement and stop the requested process family or provider task. | [ExplicitBackgroundWaitReleaseAndScopedCancellation](../internal/runtime/background_test.go), [CancellationDoesNotTerminateUnrelatedProcesses](../internal/job/job_test.go), [tasks.test.js](../providers/claude/tasks.test.js) |
| C7 | Run both same-driver and cross-driver combinations. Reject missing or unsafe adapters. | [CrossProviderReviewCLIs](../internal/runtime/review_harness_test.go), [CodexReviewAppServer](../internal/runtime/review_harness_test.go), [ClaudeReviewSDK](../internal/runtime/review_harness_test.go), [CrossProviderRoles](../internal/runtime/delegation_test.go), [ReviewRequiresConfirmedIsolation](../internal/runtime/review_test.go), [ReviewSettingsAndUnavailableConnections](../internal/runtime/review_test.go) |

## D · Conversations and outputs

| ID | Expected behavior | Representative checks |
| --- | --- | --- |
| D1 | Start with or without a prompt, in a chosen project, scratch directory or read-only role. | [AdmitConcurrentReplayAndInterrupt](../internal/runtime/control_test.go), [ControlReviewAndReadOnlyRoots](../internal/runtime/control_test.go), [CLIWaitAndPartialLaunchReplay](../cmd/mimori/thread_test.go) |
| D2 | Retry a partially successful batch. Keep separate worktrees for isolated sessions. | [CLIWaitAndPartialLaunchReplay](../cmd/mimori/thread_test.go), [WorkspaceProjectBatch](../cmd/mimori/projects_test.go) |
| D3 | Read summary pages, search, separate activity, continue Unicode text and retain unread state. | [ControlStableContextAndPrivateData](../internal/runtime/control_test.go), [ScopedQuestionsAndQueueOperations](../internal/application/application_test.go), [RestoredHistoryCheckpointKeepsCurrentMetadata](../internal/runtime/transcript_test.go) |
| D4 | Use normal, steer, queue or retry routing and retain unconfirmed corrections. | [SteerQueuedUnconfirmedPauses](../internal/runtime/steer_test.go), [AdmittedQueueRunAndCorrectionReceipts](../internal/runtime/control_test.go), [CLIWaitAndPartialLaunchReplay](../cmd/mimori/thread_test.go) |
| D5 | Edit, reorder, cancel and promote versioned queue items. Preserve attachments and a reserved run ID. | [ContendedPromotionOrEdit](../internal/runtime/contention_test.go), [RetainedQueueAttachmentScopeAndExpiry](../internal/runtime/control_test.go), [AdmittedQueueRunAndCorrectionReceipts](../internal/runtime/control_test.go) |
| D6 | Wait on a run, descendants or output. Report the satisfying run and reject stale stops. | [ControlOutputLateSubmissionAndHistory](../internal/runtime/control_test.go), [AdmitConcurrentReplayAndInterrupt](../internal/runtime/control_test.go), [AgentLaterResultAndMissingVersion](../internal/flow/flow_test.go) |
| D7 | Validate the request and submission. Reject external references and incompatible resumed sessions. | [OutputContractsAcrossTurnsRestartAndExpiry](../internal/runtime/control_test.go), [RejectExternalSchemaReferences](../internal/output/schema_test.go), [OutputRegistrationOnResumedCodex](../internal/runtime/updates_test.go) |
| D8 | Separate provider forks, historical branches and incremental imports. Prevent duplicate or unrelated imports. | [DormantBranchRewindAndModelSelection](../internal/runtime/control_test.go), [ControlStableContextAndPrivateData](../internal/runtime/control_test.go), [CodexFork](../internal/runtime/codex_server_test.go) |
| D9 | Switch sessions explicitly. Keep the original constraints and latest public answer in bounded context. | [ContextBudgetPreservesPublicInstructionsAndLatestAnswer](../internal/runtime/context_test.go), [DormantBranchRewindAndModelSelection](../internal/runtime/control_test.go), [ClaudeModelSwitch](../internal/runtime/claude_test.go) |
| D10 | Verify attachment ownership, expiry, identity and reference-only payloads. | [RetainedQueueAttachmentScopeAndExpiry](../internal/runtime/control_test.go), [AttachmentReferencesAreNotConversationImports](../internal/runtime/control_test.go) |

## E · Checkouts and change history

| ID | Expected behavior | Representative checks |
| --- | --- | --- |
| E1 | Bind a repository, checkout, directory identity, owner and base. Reject shared or replaced directories. | [IndependentCheckoutMoveAndRecovery](../internal/runtime/workspace_test.go), [AroundTurnCheckpointsAndSharing](../internal/runtime/workspace_test.go) |
| E2 | Exclude dirty, staged and untracked changes. Review commits from two unpublished worktrees. | [TreeIsolation](../internal/workspace/workspace_test.go), [TwoUnpublishedCommitReviews](../internal/runtime/review_commits_test.go) |
| E3 | Choose project root, existing checkout or a worktree pinned to an explicit local or remote base. | [TreeIsolation](../internal/workspace/workspace_test.go), [IndependentCheckoutMoveAndRecovery](../internal/runtime/workspace_test.go) |
| E4 | Persist preparation, initialization, allocation and failure states. Require the approved command digest. | [WorkspaceDigestResultsAndHiddenChanges](../internal/workspace/materialize_test.go), [WorkspaceProjectBatch](../cmd/mimori/projects_test.go), [IndependentCheckoutMoveAndRecovery](../internal/runtime/workspace_test.go) |
| E5 | Move an idle conversation once and check identity again before resuming. Preserve old edits. | [IndependentCheckoutMoveAndRecovery](../internal/runtime/workspace_test.go) |
| E6 | Diff run checkpoints and protect staged files, later edits, sharing and unsupported restores. | [AroundTurnCheckpointsAndSharing](../internal/runtime/workspace_test.go), [SnapshotCASLeavesStageUntouchedAndRestores](../internal/workspace/snapshot_test.go), [CheckpointRefusesFiltersAndEscapes](../internal/workspace/snapshot_test.go) |
| E7 | Track partial multi-repository success, sparse checkout, submodules, filtered clones, PRs and safe release. | [WorkspaceProjectBatch](../cmd/mimori/projects_test.go), [SparseModulesAndPartialClone](../internal/workspace/materialize_test.go), [WorkspaceDigestResultsAndHiddenChanges](../internal/workspace/materialize_test.go) |

## F · Neovim and Work

| ID | Expected behavior | Representative checks |
| --- | --- | --- |
| F1 | Group parents, prioritize input and preserve selection at 32 and 40 cells with 50 parents and 50 children. | [agents.lua](../tests/agents.lua), [board_screen.lua](../tests/board_screen.lua) |
| F2 | Navigate between parent, delegated worker, native activity and side chat. Preserve the draft. | [agents.lua](../tests/agents.lua), [panel.lua](../tests/panel.lua), [review.py](../tests/e2e/review.py) |
| F3 | Preserve title history, pin order, groups and snooze. Defer settling until the family finishes. | [OrganizeTitlePinOrderAndGroup](../internal/runtime/organize_test.go), [OrganizeAfterSuccessAndStop](../internal/runtime/organize_test.go), [agents.lua](../tests/agents.lua) |
| F4 | Link tasks, PRs, issues and vault-qualified notes explicitly. Keep Work completion independent. | [DelegationAndVaultReferences](../internal/work/delegation_test.go), [verification.lua](../tests/verification.lua), [context.lua](../tests/context.lua) |
| F5 | Read summary subscriptions, open run detail, avoid duplicate interruption and resume a question in a second editor. | [editor.lua](../tests/editor.lua), [review.py](../tests/e2e/review.py), [agents.lua](../tests/agents.lua) |

## G · Pull requests and issues

| ID | Expected behavior | Representative checks |
| --- | --- | --- |
| G1 | Link a stack atomically. Distinguish a review reference, PR watch and issue state. | [AtomicStackAndReviewOnlyWrites](../internal/application/application_test.go), [LinkIndependenceAndMonitorBoundaries](../internal/flow/watch_test.go) |
| G2 | Save the baseline and verify the current head before consuming a change. | [MonitorRejectsInconsistentHeadAndPartialObservations](../internal/integration/monitor_test.go), [WatchDropsObsoleteCheckWhileParentIsBusy](../internal/flow/watch_test.go) |
| G3 | Reconcile after lost acknowledgement, retry read failures and stop a retired watch. | [WatchResolvesLostNotificationBeforeNewChanges](../internal/flow/watch_test.go), [LinkIndependenceAndMonitorBoundaries](../internal/flow/watch_test.go) |
| G4 | Prepare and confirm PR writes, review, merge, stack, hook and guide. Hold uncertain effects for reconciliation. | [PullActionsAndGuide](../internal/integration/ledger_test.go), [PushApprovesOnlyVerifiedHookAndDestination](../internal/integration/branch_test.go), [LedgerCrashAndUnconfirmedPublication](../internal/integration/ledger_test.go) |
| G5 | Bind log and rerun actions to a job and commit. Stream a bounded, redacted tail. | [FailedLogStream](../internal/integration/ledger_test.go), [LogRedactionAndSize](../internal/integration/ledger_test.go), [PullActionsAndGuide](../internal/integration/ledger_test.go) |
| G6 | Check capabilities, actor, destination, transition and Jira audience. Refuse unsupported issue writes. | [JiraTransitionAndCommentBoundaries](../internal/integration/issue_test.go), [LinearTargetBinding](../internal/integration/issue_test.go), [GitHubIssueActions](../internal/integration/issue_test.go) |

## H · Schedules, workflows and goals

| ID | Expected behavior | Representative checks |
| --- | --- | --- |
| H1 | Version schedule changes. Handle civil time, daylight saving, pause, replay, missed runs and overlap. | [ZonedTimes](../internal/flow/schedule_test.go), [ScheduleModesOverlapAndRecovery](../internal/flow/schedule_test.go), [CLIWorkflowAndSchedule](../cmd/mimori/operations_test.go) |
| H2 | Create, continue or reset a session and revalidate the target. Queue admission is not completion. | [ScheduleModesOverlapAndRecovery](../internal/flow/schedule_test.go), [ScheduledFixReviewRestartAndSinglePublication](../internal/flow/sequence_test.go) |
| H3 | Rotate webhook credentials. Verify size, time, signature, filter, deduplication, aggregation and rate. | [WebhookAuthenticationAndAggregation](../internal/flow/schedule_test.go) |
| H4 | Keep immutable definitions and idempotent starts. Preserve a run if its version becomes unavailable. | [VersionsApprovalsAndSignals](../internal/flow/flow_test.go), [AgentLaterResultAndMissingVersion](../internal/flow/flow_test.go) |
| H5 | Run code, agents, waits, sleeps, children, conditional branches and cleanup. Reconcile a crash after effects. | [CodeTrustRetryAndChild](../internal/flow/flow_test.go), [RecoveryAfterCommandAndApprovalExpiry](../internal/flow/flow_test.go), [VersionsApprovalsAndSignals](../internal/flow/flow_test.go) |
| H6 | Wait for descendants and validated output with separate quiet and overall deadlines. | [AgentLaterResultAndMissingVersion](../internal/flow/flow_test.go), [GrandchildQuestionDelaysResult](../internal/runtime/delegation_test.go) |
| H7 | Bind choices and reasons to the correct ticket. Record withdrawal, expiry, early signals and duplicates. | [VersionsApprovalsAndSignals](../internal/flow/flow_test.go), [AddressScopedToDefinitionAndEarlyDelivery](../internal/flow/queries_test.go), [dashboard.lua](../tests/dashboard.lua) |
| H8 | Reacquire slots, serialize resources and propagate nested cancellation. Reject resource cycles. | [SlotsCancellationAndSignalReplay](../internal/flow/flow_test.go), [CodeTrustRetryAndChild](../internal/flow/flow_test.go) |
| H9 | Baseline issue and PR feeds. Search runs, values and questions with stable cursors. | [NewIssueAndPullOnlyAfterBaseline](../internal/flow/watch_test.go), [WorkflowCursorQuestionAndValues](../internal/flow/queries_test.go), [WebhookAuthenticationAndAggregation](../internal/flow/schedule_test.go) |
| H10 | Persist bounded goals. Distinguish manual resume, stop, limit, expiry and ordinary notifications. | [GoalContinuationAndLimits](../internal/runtime/goal_test.go), [ExplicitGoalStopVersusOrdinaryWake](../internal/runtime/goal_test.go), [GoalBudgetAndExpiry](../internal/runtime/goal_test.go) |

## I · External clients and other machines

| ID | Expected behavior | Representative checks |
| --- | --- | --- |
| I1 | Use the real CLI with JSON, human summaries, partial success and distinct exit codes. | [CLIWaitAndPartialLaunchReplay](../cmd/mimori/thread_test.go), [CLIInputRestrictionsAndHumanRendering](../cmd/mimori/thread_test.go), [CLIWorkflowAndSchedule](../cmd/mimori/operations_test.go) |
| I2 | Scope and revalidate external MCP access. Subscribe, detect missing updates, revoke and reject escalation. | [MCPScopesSubscriptionsAndRevalidation](../internal/gateway/mcp_test.go), [MCPBoundWritesCannotEscalate](../internal/gateway/mcp_test.go), [MCPStreamAndExpiry](../internal/gateway/mcp_test.go), [CLIGrantRestrictedToApprovedProject](../cmd/mimori/operations_test.go) |
| I3 | Register, configure, clone and unregister projects. Respect environment and instance restrictions. | [ProjectChangeRetainsNameAndSupportsExplicitClearing](../internal/project/project_test.go), [ProjectOverridesAndUserUpdates](../internal/runtime/updates_test.go), [SparseModulesAndPartialClone](../internal/workspace/materialize_test.go) |
| I4 | Check the destination identity before forwarding credentials. Refuse expired, unintended or transitive use. | [PeerRequiresPinnedIdentityBeforeSendingCredential](../internal/gateway/peer_test.go), [RemotePermissionAndRepositorySelection](../internal/flow/remote_test.go), [CLIGrantRestrictedToApprovedProject](../cmd/mimori/operations_test.go) |
| I5 | Record the local task, match a repository and recover the same remote thread after a lost reply. | [RemotePermissionAndRepositorySelection](../internal/flow/remote_test.go), [RemoteRecoveryAnswerResultAndCancellation](../internal/flow/remote_test.go) |
| I6 | Reconcile remote questions, follow-ups, cancellation and a single result delivery. | [RemoteRecoveryAnswerResultAndCancellation](../internal/flow/remote_test.go), [dashboard.lua](../tests/dashboard.lua) |
| I7 | Bind transfer proof to both inventories. Freeze the source, recover a lost receipt or withdraw a late delivery. | [TransferInventory](../internal/workspace/repository_test.go), [TransferLostReceipt](../internal/flow/transfer_test.go), [TransferAbortLatePacket](../internal/flow/transfer_test.go) |

## J · Cross-cutting scenarios

| ID | Expected behavior | Representative checks |
| --- | --- | --- |
| J1 | Race terminal events, repeated replies, queue promotion, cancellation and late provider events. | [SiblingQuestionsAndCompetingReaders](../internal/runtime/contention_test.go), [ContendedPromotionOrEdit](../internal/runtime/contention_test.go), [CancellationRacingLastAnswer](../internal/runtime/contention_test.go) |
| J2 | Kill an independent writer at seven lifecycle points and reopen repeatedly. Exercise an actual SQLite full-database error. | [CoordinatorCrashWindows](../internal/orchestration/crash_test.go), [FullDatabaseCannotLeaveACommandWithoutAReceipt](../internal/orchestration/crash_test.go), [ColdMigrationAndAdmissionBoundaries](../internal/runtime/control_test.go) |
| J3 | Measure two readers, a large Japanese response, hidden work and a long archive. Check private history and selection. | [bench_orchestration.py](../tests/bench_orchestration.py), [bench_work_board.py](../tests/bench_work_board.py), [SlowReadersAndWaitDisconnectDoNotStopOrBlockWork](../internal/runtime/socket_limits_test.go), [agents.lua](../tests/agents.lua) |
| J4 | Exercise a timed fix, review, restart, decision and single publication with fixtures. Use isolated peers for transfer. | [ScheduledFixReviewRestartAndSinglePublication](../internal/flow/sequence_test.go), [TransferLostReceipt](../internal/flow/transfer_test.go), [run.py](../tests/e2e/run.py) |
