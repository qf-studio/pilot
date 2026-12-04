# TASK-663: Roadmap refresh follow-ups of 11-30 — the Jev acceptance gate is ready for enforce mode, the open approval item, the execution-time split

**Status**: ✅ **2026-12-04 10:41Z: CLOSED AND ARCHIVED.** The five wizard checks (Linear, Jira, GitLab, Azure DevOps, Asana) are DROPPED until a user asks for one (founder, 12-04). Each other step is released in v2.332.0. Before: ✅ **12-02 15:15Z: the evidence runner fix (#6887) and the daemon's two test points (#6891 → PR#6897) are released in v2.332.0; the box runs it.** Open: the five wizard checks (no ticket written). Before: ✅ **12-02 12:33Z: the evidence runner fix merged (#6887 → PR#6890, 12:30Z, `6ae408fa5`) and is reviewed after the merge (https://github.com/qf-studio/pilot/pull/6890#issuecomment-7345516860): four mutations each fail the intended test, no defect.** A go test command with a pipe inside a single-quoted -run pattern is run now; double quotes, an open quote and a newline stay refused. The daemon filed two small test points as [#6891](https://github.com/qf-studio/pilot/issues/6891) (in the queue). Not in a release yet. Open: the five wizard checks (no ticket written). Before: 🚀 **12-02 11:48Z: the first ten pull request bodies after the switch are read (26 Pilot pull requests merged since 11-30 15:32Z).** One class of line is wrong: the evidence runner refuses a pipe inside a single-quoted -run pattern and writes "Not verified: shell operators are not allowed in evidence commands" for a valid command (5 of the first 10 bodies: PR 6808, 6809, 6814, 6817, 6819). The runner starts no shell, so the refusal has no use there. The fix ticket is DISPATCHED 11:49Z → [pilot#6887](https://github.com/qf-studio/pilot/issues/6887) (`pilot` + `no-decompose`). No other wrong line: mutation bullets read "freeform mutation, run manually", PR 6826 hit the real 10-minute limit of the executor package, PR 6867 names a context file that it did not change. Before: ✅ **11-30 15:32Z: the Jev acceptance gate runs in enforce mode on the box (one config line, a restart with an empty queue; details in the Jev gates roadmap). Open: the look at the first ten pull request bodies after the switch.** Before: **11-30 15:09Z: release v2.330.0 (15:05Z) holds each merge of 11-30 (`git tag --contains` for the eight merge commits) and runs on the founder box (build metric 2.330.0; hot restart 15:09Z).** **Each ticket of this task is merged, reviewed and released. Open: the founder decision on enforce mode for the Jev acceptance gate (config key `executor.acceptance_evidence.classifier.shadow: false` on the box, then a restart); the five wizard sources with no real check; the macOS parallel-read observation.** Before: **2026-11-30 13:24Z — real wizard checks for GitHub and Slack merged ([#6796](https://github.com/qf-studio/pilot/issues/6796) → PR#6800) and is reviewed after the merge, no defect.** Before: **2026-11-30 12:56Z — the macOS test case (10 of 10 runs pass on a Mac) merged ([#6795](https://github.com/qf-studio/pilot/issues/6795) → PR#6799) and is reviewed after the merge, no defect.** Before: **2026-11-30 12:24Z — no agent-user check for `pilot version` merged ([#6794](https://github.com/qf-studio/pilot/issues/6794) → PR#6797) and is reviewed after the merge, no defect.** Before: **2026-11-30 11:57Z — three small tickets dispatched: no preflight for `pilot version` ([#6794](https://github.com/qf-studio/pilot/issues/6794)), the macOS test case ([#6795](https://github.com/qf-studio/pilot/issues/6795)), real wizard checks for GitHub and Slack ([#6796](https://github.com/qf-studio/pilot/issues/6796)). The wizard checks of five other sources need a real adapter check first (five tickets, not written).** Before: **2026-11-30 11:09Z — the approval change merged ([#6788](https://github.com/qf-studio/pilot/issues/6788) → PR#6789) and is reviewed after the merge (the tests pass, three mutations each fail the intended test; no defect). Both tickets of this task are merged; neither is in a release yet. Open: the release, the box version, the founder decision on enforce mode for the Jev acceptance gate.** Before: **2026-11-30 10:22Z — the approval ticket is dispatched ([#6788](https://github.com/qf-studio/pilot/issues/6788)): the Manager writes the pending-approval row before the send. The execution-row read is done (numbers in the throughput roadmap).** Before: **2026-11-30 09:54Z — the Jev path fix merged ([#6782](https://github.com/qf-studio/pilot/issues/6782) → PR#6784) and is reviewed after the merge (21 tests pass, two mutations each fail the intended case; no defect). Not in a release yet. Next: the release, the box version, then the founder decision on enforce mode.** Before: 2026-11-30 09:21Z — the ticket for the Jev path (allowlisted command spans) is dispatched: [#6782](https://github.com/qf-studio/pilot/issues/6782). Two side steps need a read before a ticket.
**Created**: 2026-11-30
**Assignee**: Pilot (the ticket), the session (the reads)

---

## Context

**Problem**:
The roadmap refresh of 2026-11-30 (`.agent/system/jev-gates-roadmap.md`, `.agent/system/approval-architecture-roadmap.md`, `.agent/system/throughput-roadmap.md`) left three small follow-ups:

1. The Jev acceptance classifier (gate 1) meets the bar for enforce mode: 94 of 95 shadow overrides are correct, 0 errors in 3486 items. One defect stands in front of the switch. When Jev upgrades a regex `other` item to `paste_output`, `applyKindOverride` in `internal/executor/acceptance_classifier_jev.go` takes every backticked span of the item as a command (`extractInlineCommands`). The regex path in `internal/executor/acceptance_evidence.go` prefers the allowlisted spans (`extractAllowlistedCommandSpans`). The evidence runner validates each command of an item before it runs one; a prose span (a flag, a function name) fails the allowlist check and the whole item goes to "Not verified", although its real command is allowed.
2. The approval roadmap has one open code item: each approval handler writes the pending-approval row itself after the send (`internal/approval/slack.go`, `telegram.go`, `github.go`, `console.go`); the window between the send and the write is open.
3. The throughput baseline has no split of "pickup → pull request" into agent time and gate time. The histograms `pilot_execution_duration_seconds` and `pilot_ci_wait_duration_seconds` are observed on the live path (`internal/executor/runner.go`, `internal/autopilot/controller.go`) but hold only the samples since the last process start; the other histograms are filled from the store at the start.

**Goal**:
The acceptance gate can be switched to enforce mode with no known defect. The approval item and the execution-time split each get a read, then a ticket or a recorded "no ticket".

---

## Known Pitfalls & Patterns

- **PITFALL** (95%, box-logs-info-debug-lines-never-land): the box daemon logs at INFO; a line that matters for a flip decision must be INFO. Reflected: the ticket changes no log level, and the flip is judged from the INFO lines "Acceptance classification" that exist.
- **PATTERN** (mem-352, mem-357): write a ticket against the production caller. Reflected: the ticket names `applyKindOverride`, the one place where a Jev verdict becomes an item.

---

## Acceptance Criteria

- [ ] An item that Jev upgrades to `paste_output` and that holds an allowlisted command span and a prose span runs only the allowlisted command.
- [ ] An item with no allowlisted span keeps the behaviour of today (every span, so that the runner reports the allowlist reason).
- [ ] The approval item has a ticket or a recorded reason for none.
- [ ] The throughput roadmap holds the agent-time and gate-time split, or the reason why the box cannot give it.

---

## Route

### Phase 1: The acceptance gate before enforce mode
- [x] 1. The Jev path prefers the allowlisted command spans, as the regex path does (#6782)
- [x] 2. The founder decides the switch of the acceptance gate to enforce mode: a config change on the box with a restart (operator, needs 1)
- [x] 3. After the switch: read the first ten pull request bodies for wrong "Not verified" lines (needs 2) — read 12-02: 5 of 10 bodies have a wrong line for a go test command with a pipe inside a quoted -run pattern; the other lines are right (mutation bullets "run manually", one real 10-minute limit)
- [x] 4. The evidence runner accepts an operator character inside a single-quoted argument (#6887, needs 3)

### Side tracks
- [x] Read how each approval handler writes the pending-approval row: no field comes from the sent message, so the Manager can write the whole row before the send
- [x] The Manager writes the pending-approval row before the send (#6788)
- [x] Read the execution rows on the box for the retry share and the run durations; the numbers are in the throughput roadmap (15 % of tickets have a second run; a run is 18 minutes at the median; 93 % of runs are one complexity class)

- [x] `pilot version`, `pilot help` and `pilot completion` run no run_as_user preflight (#6794)
- [x] The cancelled-context test case cancels by read count, so it passes on macOS (#6795)
- [x] The wizard checks a GitHub token and a Slack token with a real API call (#6796)
- [x] The wizard checks for Linear, Jira, GitLab, Azure DevOps and Asana: DROPPED 12-04 until a user asks for one (founder)

- [x] Seen on macOS only, explained 11-30 21:08Z, no ticket: in the subtest "good reads cost nothing" of TestMemoryGraphBudgetCountsOnlyFailedReads (20 parallel workers, 1000 reads) one read comes back as "file does not exist" in about one run of three on a Mac. The captured Warn line gives the cause: `run_as_user: read … as the agent user: exit status 4: not a regular file`. The read script (agentReadRegularScript in `internal/executor/agent_files.go`) opens the file on descriptor 3 and tests `[ -f /dev/fd/3 ]`; on macOS that test of the descriptor file system sometimes says no under a heavy process load. On Linux /dev/fd/3 is a link to the open file and the test is stable. The run_as_user preflight fails on each host that is not Linux, so no production path uses this script on macOS: it is an effect of the test on a Mac only. CI on Linux is green

### Waits for you
- [x] The switch of the acceptance gate to enforce mode, after step 1 is on the box

---

## Implementation

### LEG J1 — repo: qf-studio/pilot — title: fix(executor): the Jev acceptance classifier takes the allowlisted command spans of an item — a prose span no longer sends the item to "Not verified"

probe: present qf-studio/pilot func[[:space:]]applyKindOverride\(rx[[:space:]]AcceptanceItem
probe: present qf-studio/pilot func[[:space:]]extractAllowlistedCommandSpans\(
probe: present qf-studio/pilot func[[:space:]]extractInlineCommands\(
probe: absent  qf-studio/pilot func[[:space:]]TestAcceptanceClassifier_JevPasteOutputPrefersAllowlistedSpan[s]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-663. The acceptance-evidence step gives each acceptance item of an issue a kind: paste_output, mutation or other. A regex decides (ParseAcceptanceItems in `internal/executor/acceptance_evidence.go`), and the Jev classifier in `internal/executor/acceptance_classifier_jev.go` can override the kind.

When the regex finds a paste_output item, it takes the commands from extractAllowlistedCommandSpans: only the backticked spans whose first token is a default-allowlisted tool. It falls back to every span (extractInlineCommands) only when no span is allowlisted, so that the runner still reports the allowlist reason.

When Jev upgrades a regex other item to paste_output, applyKindOverride takes rx.Commands, which is empty for an other item, and then extractInlineCommands: every backticked span. For an item such as "`go test ./internal/x/` shows the `--topo-order` flag in the output" the spans are a real command and a flag. The evidence runner validates each command of an item before it runs one; the flag is not on the allowlist, so the whole item goes to "Not verified" and the real command never runs.

What a caller must not get: an item with at least one allowlisted span must never carry a span that is not allowlisted in its Commands.

## Scope

1. `internal/executor/acceptance_classifier_jev.go`, function applyKindOverride, the case for paste_output: when rx.Commands is empty, take extractAllowlistedCommandSpans of the item text first; only when that is empty take extractInlineCommands. The rest of the case stays: a regex mutation item is not overridden; an item with no span at all is not overridden.
2. Tests in `internal/executor/acceptance_classifier_jev_test.go`, in the form of TestAcceptanceClassifier_JevMerge (a fake asker, not shadow): a new test TestAcceptanceClassifier_JevPasteOutputPrefersAllowlistedSpans with three cases:
   - an item with one allowlisted span and one prose span: Commands holds only the allowlisted command;
   - an item with two allowlisted spans and one prose span: Commands holds the two commands in the order of the text;
   - an item with only spans that are not allowlisted: Commands holds every span (the behaviour of today).
3. Change no log line and no other file on purpose.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'TestAcceptanceClassifier|TestClassifyAcceptanceItem|TestRunPasteOutputItem'` passes; paste the output into the PR body.
- [ ] Take the commands from extractInlineCommands with no allowlisted step in applyKindOverride -> TestAcceptanceClassifier_JevPasteOutputPrefersAllowlistedSpans fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The regex path. The allowlist and its config key. The shadow switch and the box config. The base-presence classifier and the CI failure classifier. The "Not verified" text.

### LEG A1 — repo: qf-studio/pilot — title: fix(approval): the Manager writes the pending-approval row before the send — a crash between the send and the write no longer leaves a message with no row

probe: present qf-studio/pilot func[[:space:]]\(m[[:space:]]\*Manager\)[[:space:]]SubmitApprovalRequest\(ctx
probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]InsertPendingApproval\(
probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]DeletePendingApproval\(
probe: present qf-studio/pilot func[[:space:]]\(m[[:space:]]\*Manager\)[[:space:]]WithStateWriter\(
probe: absent  qf-studio/pilot func[[:space:]]TestSubmitApprovalRequest_PersistsBeforeSen[d]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-663 (the open item of `.agent/system/approval-architecture-roadmap.md`). An approval request is sent by Manager.SubmitApprovalRequest in `internal/approval/manager.go`: it finds the handler of the channel and calls handler.SendApprovalRequest. The row of the table approval_pending (InsertPendingApproval in `internal/memory/approval_store.go`) lets a restarted daemon arm the request again (the Rehydrate functions of the handlers read it with LoadPendingApprovals).

Today each handler writes that row itself. The Slack handler (`internal/approval/slack.go`), the Telegram handler (`internal/approval/telegram.go`) and the GitHub handler (`internal/approval/github.go`) write it AFTER the message is sent. A crash between the send and the write leaves a live message with no row; after the restart nobody listens for its answer. The console handler (`internal/approval/console.go`) writes the row before it returns and returns the error of the write; for the console the row is the request itself.

The row holds only fields of the request (ID, TaskID, Stage, Title, Description, Metadata, Approvers, PreferredChannel, Project, CreatedAt, ExpiresAt). No field comes from the sent message. So the Manager can write the whole row before the send.

What must not happen: a sent message with no row; two rows or a failed second insert for one request; a row that stays after a failed send.

## Scope

1. `internal/approval/manager.go`: an optional store on the Manager with a setter in the form of WithStateWriter (name it WithPendingStore; the type is the interface PendingApprovalStore that the handlers use). In SubmitApprovalRequest, after the handler is found (after the two fail-closed returns for a missing handler, which stay as they are) and before handler.SendApprovalRequest: when the store is set and the handler is not the console handler (its Name() is the console channel name), insert the row. An insert error is a Warn with the request ID and the send goes on (the behaviour of the three handlers today). When SendApprovalRequest returns an error, delete the row (a delete error is a Warn) before the error return.
2. `internal/approval/slack.go`, `internal/approval/telegram.go`, `internal/approval/github.go`: remove the insert of the row from SendApprovalRequest. Each handler keeps its store for Rehydrate and for the deletes. A Rehydrate path must not write a second row.
3. `internal/approval/console.go`: no change (it keeps its own insert and its error return).
4. `cmd/pilot/main.go`: at each place that builds the approval Manager for production and gives a handler its store with WithStore, give the Manager the same store with WithPendingStore. Name each place in the PR body.
5. Tests in the directory of `internal/approval/manager.go` (a fake store that records the order of calls, a fake handler):
   - TestSubmitApprovalRequest_PersistsBeforeSend: the insert is recorded before the send, with the eleven request fields.
   - TestSubmitApprovalRequest_SendFailureDeletesRow: the handler returns an error; the row is deleted; the error is returned.
   - TestSubmitApprovalRequest_NoHandlerWritesNoRow: no handler for the stage; no insert.
   - TestSubmitApprovalRequest_ConsoleHandlerNoManagerInsert: with the console handler the Manager makes no insert (the handler makes its one).
   - TestSubmitApprovalRequest_InsertErrorStillSends: the insert fails; the send happens.
   Change the handler tests that assert the insert in a handler so that they assert no insert there. The Rehydrate tests pass unchanged.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/approval/` passes; paste the output into the PR body.
- [ ] Move the insert in SubmitApprovalRequest after the SendApprovalRequest call -> TestSubmitApprovalRequest_PersistsBeforeSend fails
- [ ] Remove the delete after a failed send -> TestSubmitApprovalRequest_SendFailureDeletesRow fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The table and its columns. The decision path (RecordDecision, the state writer). The metric pilot_approval_persist_misses_total (it counts updates of the executions table). The expiry sweep. The console handler. New message fields in the row.

---

### LEG V1 — repo: qf-studio/pilot — title: fix(cli): `pilot version`, `pilot help` and `pilot completion` run no run_as_user preflight — no Error line from a command that starts no agent

probe: present qf-studio/pilot func[[:space:]]rootPersistentPreRun\(cmd
probe: present qf-studio/pilot func[[:space:]]setReadGuardConfigFromFile\(cfgPath
probe: present qf-studio/pilot func[[:space:]]TestDoctorLogsFailedRunAsUserCheckOnce\(
probe: absent  qf-studio/pilot func[[:space:]]TestVersionLogsNoRunAsUserErro[r]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-663. The root command runs rootPersistentPreRun in `cmd/pilot/main.go` before each subcommand that has no pre-run of its own. It calls applyReadGuardConfigFromFile, which sets the read guard config and then runs the run_as_user preflight (executor.PreflightRunAsUser in `internal/executor/agent_command.go`). On a host where that check fails (each host that is not Linux, when run_as_user is set), the preflight logs an ERROR line "run_as_user preflight failed: no model process and no tool of the model will run".

So `pilot version` prints that Error line, although it starts no agent. `pilot doctor` already has its own pre-run that sets the read guard config with no preflight (issue 6772, in `cmd/pilot/doctor.go`): setReadGuardConfigFromFile returns the preflight and the caller decides.

What must not happen: a command that can start an agent (start, task, and each other command not in the list below) loses the preflight; the read guard config is not set for a command.

## Scope

1. `cmd/pilot/main.go`, rootPersistentPreRun: always call setReadGuardConfigFromFile; run the returned preflight unless the command starts no agent. A command starts no agent when it, or one of its parents below the root, has one of these names: version, help, completion, __complete, __completeNoDesc. Put the names in one small function (name it startsNoAgent) with a comment that a new name goes in only for a command that never starts an agent.
2. Tests in the directory of `cmd/pilot/doctor_run_as_test.go`, in the form of TestDoctorLogsFailedRunAsUserCheckOnce (a root command with PersistentPreRun rootPersistentPreRun, a config file with run_as_user set, the log captured):
   - TestVersionLogsNoRunAsUserError (the real version command: zero lines "run_as_user preflight failed").
   - TestCompletionLogsNoRunAsUserError (a subcommand of a command named completion: zero lines).
   - TestOtherCommandStillRunsPreflight (a plain test subcommand: the preflight function is called once; replace the preflight seam of the package the way the existing tests do).
   - TestReadGuardConfigStillSetForVersion (after the version command, the read guard config of the file is in effect).

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ -run 'TestVersionLogsNoRunAsUserError|TestCompletionLogsNoRunAsUserError|TestOtherCommandStillRunsPreflight|TestReadGuardConfigStillSetForVersion|TestDoctorLogsFailedRunAsUserCheckOnce|TestEveryEntrypointAppliesReadGuardConfig|TestReadGuardConfigRunsRunAsUserPreflight'` passes; paste the output into the PR body.
- [ ] Take the name version out of the list in startsNoAgent -> TestVersionLogsNoRunAsUserError fails
- [ ] Make startsNoAgent return true for each command -> TestOtherCommandStillRunsPreflight fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The preflight itself and its text. The doctor command. The start path. The behaviour of the check on a host that is not Linux.

---

### LEG T1 — repo: qf-studio/pilot — title: test(executor): the cancelled-context case of TestMemoryGraphBudgetCountsOnlyFailedReads cancels by read count — it passes on macOS

probe: present qf-studio/pilot func[[:space:]]TestMemoryGraphBudgetCountsOnlyFailedReads\(
probe: present qf-studio/pilot func[[:space:]]mockSudoSlow\(t
probe: present qf-studio/pilot func[[:space:]]readMemoryGraphFile\(ctx

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-663. The test TestMemoryGraphBudgetCountsOnlyFailedReads in `internal/executor/gh_repo_arg_test.go` has the subtest "a cancelled context of the delivery ends the reads". It cancels the context with time.AfterFunc after 500 ms and asserts that some reads, and not all, were good before the cancel. Each read starts several processes (the mock sudo, sleep, the second sudo, a shell). On macOS the first read takes more than 500 ms. Measured on a Mac on 2026-11-30 at commit 172085a75, three runs of three: "gh_repo_arg_test.go:568: good reads before the cancel = 0, want some and not all". CI on Linux is green.

The function under test, readMemoryGraphFile in `internal/executor/git.go`, returns the error of the context at its first check, before it starts a process.

## Scope

1. `internal/executor/gh_repo_arg_test.go`, only the subtest "a cancelled context of the delivery ends the reads": remove time.AfterFunc; call cancel() in the loop when three reads were good, before the next read. Assert: exactly three good reads; the error is context.Canceled and not a not-exist error; no part of the read budget is used after the cancel (the same budget check that the subtest "good reads cost nothing" makes, if the type gives one). No sleep and no clock in the subtest.
2. No change to `internal/executor/git.go` and to the other subtests.

## Acceptance

- [ ] `go test -race -count=3 ./internal/executor/ -run 'TestMemoryGraphBudgetCountsOnlyFailedReads'` passes; paste the output into the PR body.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The other tests with a clock (for example TestMemoryGraphCancelledContextIsTheContextError). The subtest "good reads cost nothing": on the same Mac one run of three gave "1 of 1000 good reads gave no content" (line 494); name that in the PR body as seen and not fixed. A macOS job in CI.

---

### LEG W1 — repo: qf-studio/pilot — title: fix(onboard): the wizard checks a GitHub token and a Slack token with a real API call — a wrong token is refused

probe: present qf-studio/pilot func[[:space:]]validateGitHubConn\(token
probe: present qf-studio/pilot func[[:space:]]validateSlackConn\(token
probe: present qf-studio/pilot func[[:space:]]validateTelegramConn\(token
probe: absent  qf-studio/pilot func[[:space:]]TestValidateSlackConnRejectsNotO[k]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-663. The first-run wizard asks for the credentials of a ticket source (`cmd/pilot/onboard_ticket.go`) and of a chat (`cmd/pilot/onboard_notify.go`) and "tests the connection". For Telegram the test is real: validateTelegramConn calls GetMe through the package variable newTelegramClient, which a test replaces with a client against an httptest server (`cmd/pilot/onboard_test.go`). For Plane it is real too.

For GitHub and Slack it is not: validateGitHubConn only checks that the token is not empty; validateSlackConn only checks the prefix of the token and returns the fixed name "pilot-bot". Each text passes. The adapters have real checks: for GitHub the verifier of `internal/adapters/github/verify.go` (NewVerifier, Verify: the authenticated user, with the installation-token fallback); for Slack the method Verify of the client in `internal/adapters/slack/client.go` (the auth.test call).

What must not happen: the wizard accepts a token that the API refuses; a token or a part of it in an error text or a log line; a test that calls the real GitHub or Slack API.

## Scope

1. `cmd/pilot/onboard_ticket.go`, validateGitHubConn: after the empty check, build the GitHub client through a package variable in the form of newTelegramClient (name it newGitHubOnboardClient) and call the verifier with a context that has a time limit of ten seconds. Return an error that says the token was refused, with the cause of the API and without the token.
2. `cmd/pilot/onboard_notify.go`, validateSlackConn: keep the prefix check; build the Slack client through a package variable (name it newSlackOnboardClient) and call Verify with a time limit of ten seconds. Return the bot name that the API gives when the call gives one; otherwise keep the name of today. An API refusal is an error without the token.
3. Tests in `cmd/pilot/onboard_test.go`, in the form of the Telegram test there (an httptest server, the package variable replaced and put back):
   - TestValidateGitHubConnAcceptsValidToken, TestValidateGitHubConnRejectsBadToken (the server answers 401), TestValidateGitHubConnErrorHasNoToken.
   - TestValidateSlackConnCallsAuthTest, TestValidateSlackConnRejectsNotOk (the server answers ok false), TestValidateSlackConnErrorHasNoToken.
   Use the fake tokens of `internal/testutil/tokens.go`. Change an existing wizard test that passes only because the check is a stub so that it uses the server.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ -run 'TestValidateGitHubConn|TestValidateSlackConn|TestValidateTelegramConn|TestOnboard'` passes; paste the output into the PR body.
- [ ] Return nil from validateGitHubConn after the empty check with no API call -> TestValidateGitHubConnRejectsBadToken fails
- [ ] Return the fixed name from validateSlackConn after the prefix check with no API call -> TestValidateSlackConnRejectsNotOk fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

Linear, Jira, GitLab, Azure DevOps and Asana (their adapters have no real check yet; each needs its own ticket). The wizard prompts and their text. The preflight of the daemon. Telegram and Plane.

---

### LEG E1 — repo: qf-studio/pilot — title: fix(executor): the evidence runner accepts an operator character inside a single-quoted argument — a go test command with -run 'A|B' is no longer "Not verified"

probe: present qf-studio/pilot func[[:space:]]hasDisallowedShellOperators\(
probe: present qf-studio/pilot func[[:space:]]splitCommandFields\(
probe: present qf-studio/pilot func[[:space:]]TestHasDisallowedShellOperators\(
probe: absent  qf-studio/pilot func[[:space:]]TestHasDisallowedShellOperators_SingleQuoted

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-663. The evidence runner in `internal/executor/acceptance_evidence_run.go` runs the command of an acceptance bullet and pastes its output into the PR body. validateEvidenceCommand first calls hasDisallowedShellOperators. That function refuses a command when the whole text holds one of these bytes: a semicolon, an ampersand, a pipe, a backtick, a greater-than sign, a less-than sign or a newline, or one of the two expansion sequences, or a comment start. The refusal came with GH-5442, when the runner gave the line to a shell. The runner starts no shell now: splitCommandFields splits the line into arguments, keeps a single-quoted or double-quoted span as one argument, and the runner starts the program with those arguments.

The byte scan does not look at quotes. A command such as go test with a -run pattern of two test names, joined by a pipe inside single quotes, is refused with the reason "Not verified: shell operators are not allowed in evidence commands". Five of the first ten PR bodies after 2026-11-30 15:32Z have that line for a valid command.

This is a change of a security check. Keep it narrow: only the items below, only the two files named in the scope.

## Scope

1. hasDisallowedShellOperators does not count a byte or a sequence that is inside a single-quoted span. Inside single quotes a POSIX shell gives no character a special meaning, and splitCommandFields keeps the span as one argument.
2. Each character outside a single-quoted span is checked as today. This includes each character inside a double-quoted span: a double-quoted span keeps the refusal of today for each listed byte and sequence.
3. A command with a single quote that has no closing quote is refused with the reason of today.
4. A newline is refused at each place, also inside a single-quoted span.
5. The comment check (hasShellCommentStart) uses the same rule: a number sign inside a single-quoted span is no comment start.
6. validateEvidenceCommand, isCommandAllowed, splitCommandFields and the runner do not change. The first token of the command is still checked against the allowlist.
7. Tests in `internal/executor/acceptance_evidence_run_test.go`. A new table test with a name that starts with TestHasDisallowedShellOperators_SingleQuoted has these rows. Accepted: a go test command with a pipe inside a single-quoted -run pattern; a single-quoted argument that holds a semicolon; a single-quoted argument that holds a number sign after a space. Refused: a pipe outside quotes after a single-quoted argument; two ampersands outside quotes after a single-quoted argument; a pipe inside a double-quoted argument; a command substitution sequence inside a double-quoted argument; a single quote with no closing quote and a pipe after it; a newline inside a single-quoted span; a single-quoted span that closes, then a semicolon. Add one row to TestRunPasteOutputItem_ShellOperatorRefusal or a new test beside it: a go test command with a pipe inside a single-quoted -run pattern reaches the injected runner with the pattern as one argument.

A caller must NOT be able to do these things after the change: start a second program from one evidence command; send output to a file; get an expansion of a variable or of a command; pass the allowlist with a first token that is not allowlisted.

When a test fails for a reason that this change cannot cause, do not change that test and do not change code outside the scope. Name the test and its output in the PR body.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run TestHasDisallowedShellOperators` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run TestRunPasteOutputItem` passes; paste the output into the PR body.
- [ ] Skip the check also inside a double-quoted span -> the row "a pipe inside a double-quoted argument" fails.
- [ ] Accept a single quote with no closing quote -> the row for the open quote fails.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A shell. Backslash escapes. A change of the allowlist. A change of splitCommandFields. Any file other than `internal/executor/acceptance_evidence_run.go` and `internal/executor/acceptance_evidence_run_test.go`.

## Refs

- Navigator TASK-663 in this repo · GH-5442 (the refusal of shell operators) · GH-5437 (the allowlist)

---

## Out of Scope

- Gate 2 (base-presence) stays in shadow: its sample is 14 distinct cases.
- The throughput program milestones (lanes, parallel runs, repo primer): they wait for the founder decision with the baseline table.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Where to filter the spans | In the evidence runner; in `applyKindOverride` | `applyKindOverride` | The regex path filters at classification; one rule for both paths; the runner keeps its whole-item validation |
| A ticket for the two short histograms | Fill them from the store at the start; read the execution rows once | Read once | The split is needed one time for a decision; a ticket follows only when the read shows a lasting need |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/executor/ -run 'TestAcceptanceClassifier|TestClassifyAcceptanceItem|TestRunPasteOutputItem'
```

---

## Done

- [ ] The ticket of LEG J1 is merged and released, and the release is on the box
- [ ] The founder decision on enforce mode is recorded in `.agent/system/jev-gates-roadmap.md`
- [ ] The two side tracks each have a result in their roadmap

---

## Refs

- `.agent/system/jev-gates-roadmap.md` (state 2026-11-30: the labelled overrides, the enforce-mode read)
- `.agent/system/approval-architecture-roadmap.md` (state 2026-11-30)
- `.agent/system/throughput-roadmap.md` (baseline of 2026-11-30)

---

**Last Updated**: 2026-11-30

## Refs

- J1 → https://github.com/qf-studio/pilot/issues/6782
- A1 → https://github.com/qf-studio/pilot/issues/6788
- V1 → https://github.com/qf-studio/pilot/issues/6794
- T1 → https://github.com/qf-studio/pilot/issues/6795
- W1 → https://github.com/qf-studio/pilot/issues/6796
- E1 → https://github.com/qf-studio/pilot/issues/6887
