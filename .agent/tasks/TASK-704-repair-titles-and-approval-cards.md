# TASK-704: A repair pull request keeps the title of the change, and an approval card always shows the decision

**Status**: ⏳ **12-28 22:30Z: the card of PR 7316 was read in Slack after the click: APPROVED, the task and the name of the decider. The path of the button is proved. Open: one decision through the console with the next pull request of Pilot (founder: yes), and the release with #7306.** Before: ⏳ **12-28 18:22Z: all tickets are on main. #7306 is merged ([PR 7320](https://github.com/qf-studio/pilot/pull/7320)), reviewed with no defect found; it waits for the next release. The approval test on the box: the scope gate held PR 7316 at 16:46Z, the card went to Slack at 16:47:43Z, the founder approved it with the button 4 seconds later, the decision was stored with no warning on the card, and autopilot merged. Open: what the card shows (the founder), and one decision through the console, the path on which the card said CANCELLED. Cards from before v2.348.4 keep their buttons; a click on them changes nothing and gives no answer.** Before: 🚧 **12-28 16:45Z: T2 (#7306) stopped at 16:24Z in its pre-PR review, with no pull request. Points 1 to 4 have no defect. Point 5 used task.SourceRepo, which buildTaskFromExecution never sets, so gh got no --repo on the normal path. The ticket now names resolveOwnerRepoForBasePresence; it waits for #7300 (same folder). The approval test runs on [PR 7316](https://github.com/qf-studio/pilot/pull/7316): the title of its ticket #7313 has the type docs for a short time, so the scope gate holds it after CI.** Before: 🚧 **12-28 15:13Z: S1 (#7295) is merged (PR 7309) and in v2.348.4, with T1. T2 (#7306) is in the queue. Open: one real approval on the box.** Before: 🚀 **12-28 13:10Z: T1 is merged (PR 7301, 12:27Z). Its review found three gaps → T2 [pilot#7306](https://github.com/qf-studio/pilot/issues/7306) dispatched (founder's choice). S1 (#7295) is in work.** Before: **BOTH LEGS DISPATCHED 12-28 10:29Z (founder's word) → T1 [pilot#7294](https://github.com/qf-studio/pilot/issues/7294), S1 [pilot#7295](https://github.com/qf-studio/pilot/issues/7295) (`pilot` + `no-decompose`).**
**Created**: 2026-12-28
**Assignee**: Pilot

---

## Context

**Problem** (both from PR 7290, 12-27 and 12-28):
1. The CI of PR 7288 failed on one rule for test code. The repair pull request 7290 got the title of the repair ticket, "fix(ci): resolve CI failure from PR #7288". The scope gate compared it with the title of the first ticket, "fix(executor): …", and held a correct repair for an approval from 12-27 12:55Z to 12-28 09:33Z. At 24 hours the default action is a rejection. The release notes also show only the repair title, and the change for the user is not named. By the rule of the titles, 14 merged repairs before this one would have met the same hold.
2. The daemon restarted with v2.348.2 while the request was open. It restored the request without the id of the Slack message. The card then kept its buttons after the decision, and the click of the founder changed nothing, with no line in the log. Also with no restart, a decision through the API makes the card say CANCELLED.

**Goal**:
A repair of a pull request is merged under the title of the change that it repairs, with no false hold. An approval card shows the decision, who made it, and no buttons, also after a restart and when the decision came from another place.

---

## Known Pitfalls & Patterns

- **LEARNING** (95%, mem-375): a ticket names each reader of the state that it changes. Both legs do.
- **DECISION** (90%, approvals-off-stage-auto-merge): the size, scope and test-evidence gates stay the checks by a person. Leg T1 gives the gate the right title and does not weaken the gate.
- **PITFALL** (95%, slack-approval-socket-mode-unroutable and box-slack-socket-mode-config-false-but-socket-mode-starts): the clicks of the box come over Socket Mode, which gives no response URL. Leg S1 answers a click with PostEphemeralToUser.
- **PITFALL** (from the research of 12-28): RegisteredViaFixIssue is not stored, and IssueNumber of the PR state is different after a restart. So the gate must not depend on them; leg T1 changes the title and not the gate.

---

## Acceptance Criteria

- [ ] A repair pull request on the branch of a closed pull request has the title of that pull request, with its own ticket number in front.
- [ ] The scope gate does not hold such a pull request.
- [ ] After a decision from Slack, the console or MCP, the card shows the decision and has no buttons, also after a restart of the daemon.

---

## Route

### Phase 1: The repairs
- [x] 1. A repair pull request keeps the title of the change that it repairs. (#7294)
- [x] 2. An approval card shows each decision, also after a restart. (#7295)
- [x] 4. A repair that could not be pushed never becomes a pull request without the repair, and a repair takes no title from a merged or foreign pull request. (#7306, needs 1)

### Phase 2: After the release
- [ ] 3. One real approval on the founder box shows the decision on its card. (operator, needs 2)

### Waits for you
- [x] The dispatch of the two tickets.

---

## Out of Scope

- The scope gate itself. For a pull request of the runner it compares a title with the title that it was made from, so it finds almost nothing; a change there is its own decision.
- A reminder for an approval request that nobody answers. There is none today, and after 24 hours the request is rejected.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| How the false hold ends | the gate compares with the repair ticket; the repair takes the title of the change | the title of the change | It also repairs the squash subject, the release notes and the version bump; the first option leaves them wrong |
| Which tickets take the title | each task on a borrowed branch; only the two titles that autopilot makes | only the two titles | A person who writes a revision ticket chose its title |
| How the card gets the decision | the cancel path with a different text; an own method | an own method | A real cancel must still say cancelled |

---

## Verify

The commands are in the Acceptance section of each leg.

---

## Done

- [ ] Both tickets are merged and reviewed after the merge.
- [ ] A release holds them, and one real card shows its decision.

---

## Legs

### LEG T1 — repo: qf-studio/pilot — title: fix(executor): a repair on the branch of a closed pull request keeps its title — the scope gate does not hold it and the release notes name the change

probe: present qf-studio/pilot func[[:space:]]normalizeTitle\(
probe: present qf-studio/pilot func[[:space:]]\(f[[:space:]]\*FeedbackLoop\)[[:space:]]generateTitle\(
probe: absent  qf-studio/pilot func[[:space:]]IsGeneratedRepairTitle\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

When the CI of a pull request fails, autopilot closes it and files a repair ticket with a title from generateTitle (`internal/autopilot/feedback_loop.go`), for example "fix(ci): resolve CI failure from PR #7288". A review that asks for changes gives "fix(review): address review feedback on PR #7288". The run of that ticket goes on with the branch of the first pull request, and Task.FromPR holds its number. The new pull request has the whole change on it, but its title is the one of the repair ticket.

Two things go wrong. ScopeDriftReason (`internal/autopilot/scope_guard.go`) compares this title with the ticket of the branch, "fix(executor): …", and holds the pull request for a person. And the squash subject, the release notes and the version bump show only a CI repair; a feat becomes a patch. This occurred with PR 7290.

## Scope

1. In `internal/executor/title.go`, a new exported function IsGeneratedRepairTitle is true only for the two titles above: the text "fix(ci): resolve CI failure from PR #" with a number and nothing else, and "fix(review): address review feedback on PR #" with a number and nothing else. The titles for a failure after the merge, a merge conflict, a deployment and the minors of a review are not in it, because those runs do not go on with a branch.
2. In `internal/executor/git.go`, a new method on GitOperations reads the title of a pull request by its number with gh pr view and --json title. Build it like FindMergedPRByBranch: ghDirForDaemonRepo and withGhCredentials. It reads only standard output as JSON and sets a wait delay of 5 seconds on the command.
3. A new method on Runner gives the title for a pull request of a task. When IsGeneratedRepairTitle(task.Title) is true, task.FromPR is above 0 and the run goes on with the commits of that pull request, it reads the title of the pull request FromPR, with a context of 30 seconds that is not ended by the context of the task (context.WithoutCancel). It takes the ticket number at the front away with StripIssuePrefix and returns the rest. In each other case it returns task.Title with no call to GitHub.
   The run goes on with those commits when task.FixFromSHA is not empty and is an ancestor of HEAD (git merge-base --is-ancestor) after the branch or the worktree is made and before the first call of the backend. executeWithOptions checks this once, beside the read of preAttemptSHA, and keeps the answer in an unexported field on Task, because the session can rebase the branch later. When the branch was cut again from the base branch, or the check fails, the answer is false: the pull request then holds only the repair and must keep the title of the repair. createSubtasks does not copy the field; the parent of a split task sets it before the split, or does not have it and keeps the title of today.
4. When the title cannot be read, is empty, or does not pass validatePRTitle after the prefix is away, the method returns task.Title and logs a warning with the task and the number of the pull request. The pull request is then made with the title of today.
5. Each place that gives task.Title to normalizeTitle for the title of a pull request uses the new method: the direct path and the timeout salvage in `internal/executor/runner.go`, and the parent of a split task in `internal/executor/runner_decompose.go`. The ticket number of the repair stays in front, as today: "GH-7289: fix(executor): …". The epic path does not change, because an epic does not go on with a branch.
6. task.Title itself does not change. recordTitleRejection, the prompts, the ledger, the dashboard rows of the run and the search for an earlier repair ticket read it.

### Who reads the new title
- The scope gate: it now compares the first title with the ticket of the branch and finds no difference.
- The squash subject, the release notes and the version bump: they show the change.
- The approval card, Telegram and the dashboard: they show the title of the change with the number of the repair ticket.
- A second repair of the same branch: the pull request before it already has the right title, so it stays.

### What ends it
- The read of the title: gh ends it, or the context of 30 seconds and then the wait delay of 5 seconds. The run waits for it before it opens the pull request. At the limit the run goes on with task.Title.

## Tests

- A table test for IsGeneratedRepairTitle: both titles; the other titles of generateTitle; a title with more text after the number; a title with a ticket number in front.
- A test in `internal/autopilot/feedback_loop_test.go`: the title of generateTitle for a CI failure before the merge and for a review that asks for changes makes IsGeneratedRepairTitle true, and each other failure type makes it false. A later change of the words then fails a test.
- With a fake gh on PATH, as other tests of the executor package do it: a repair ticket with FromPR opens its pull request with the ticket number of the repair and the title of the first pull request. The first title has its own ticket number in front, and that one is not in the result.
- gh fails, gives an empty title, gives a title with no conventional form, or hangs, with a short limit (make the limit a variable that the test can set): the title is the one of today, and there is a warning.
- The branch was cut again from the base branch and does not hold FixFromSHA, once with a worktree and once without: the title of the repair stays.
- The session rebases the branch: the title is the one of the first pull request.
- A revision ticket that a person wrote, with FromPR and its own title: the title stays, and gh pr view is not called for a title.
- The timeout salvage with a repair ticket: the title is the one of the first pull request.
- In the autopilot package: handleCIPassed with the branch pilot/GH-7285, the ticket title "fix(executor): a" and the pull request title "GH-7289: fix(executor): a" does not ask for an approval.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run RepairTitle` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ -run RepairTitle` passes; paste the output into the PR body.
- [ ] Give task.Title to normalizeTitle on the direct path again -> the test with the repair ticket fails
- [ ] Leave out the check of FixFromSHA -> the test with the branch that was cut again fails
- [ ] Change the words of the CI title in generateTitle -> the test in the autopilot package fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The scope gate, the title of the repair ticket, and pull requests that are open now. A first pull request that has a wrong title itself: the repair takes it, and the gate holds it as it does today.

## Refs

- #7288 and #7290 (the case) · Navigator TASK-704 in this repo

### LEG S1 — repo: qf-studio/pilot — title: fix(approval): the card of an approval request shows each decision — also after a restart of the daemon and when the decision came through the API

probe: present qf-studio/pilot func[[:space:]]\(h[[:space:]]\*SlackHandler\)[[:space:]]Rehydrate\(
probe: present qf-studio/pilot func[[:space:]]\(m[[:space:]]\*Manager\)[[:space:]]RecordDecisionWithReason\(
probe: absent  qf-studio/pilot func[[:space:]]\(h[[:space:]]\*SlackHandler\)[[:space:]]NotifyDecision\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

A request for an approval is a card in Slack or Telegram with buttons. A decision can also come through the API (`internal/gateway/approvals.go`), from the console or from an MCP client. Two faults:

- The Slack handler (`internal/approval/slack.go`) keeps the id of the message only in memory (slackPending.TS). Rehydrate restores the request after a restart with an empty TS, and each update of the card is left out when TS is empty, with no line in the log. After a restart, no decision, no expiry and no cancel changes the card, and the buttons stay.
- RecordDecisionWithReason in `internal/approval/manager.go` does not tell the handler about the decision. With no restart it ends the waiting goroutine, which calls CancelRequest, so the card says CANCELLED for an approved request. After a restart there is no such goroutine, and nothing changes the card.

## Scope

1. The table approval_pending gets two columns with an empty default, message_channel and message_ts, with ALTER TABLE in the list of migrations of `internal/memory/store.go`, as the column project has it. PendingApproval in `internal/memory/approval_store.go` gets both fields, and LoadPendingApprovals reads them. A new method on Store sets both for one id. InsertPendingApproval does not write them, also not on a conflict.
2. After a send that worked, the Slack handler stores the channel and the id of the message from the answer of Slack through its store. A failure is a warning and does not fail the request. Put the new method in an optional interface beside PendingApprovalStore in `internal/approval/telegram.go`, so that other stores and test doubles do not change.
3. Rehydrate of the Slack handler restores both. When the row has none (an old row, or a stop of the daemon between the send and the write), it uses the channel of today and an empty id. It still posts no new message.
4. A new optional interface in the approval package, DecisionNotifier, has the method NotifyDecision with the request id, the decision and the name of the decider. SlackHandler and TelegramHandler have it. Manager.RecordDecisionWithReason calls it on each registered handler that has it, only after the state writer stored the decision with no error, and before it ends the waiting goroutine.
5. NotifyDecision takes the request out of the pending map of the handler. When it is not there, it does nothing: the click handler took it out before and shows the result itself. Else it closes ResponseCh as CancelRequest does and changes the card in a goroutine of its own (logging.SafeGo), so that the API call and the decision never wait for Slack or Telegram. The card gets the text of a decision with the name of the decider: buildResponseBlocks and formatResponseText in Slack, formatResponseMessage and deliverResponseCard in Telegram. A failure is a warning. For Telegram, an approved decision is also put into the map resolved, as the click handler does, so that the later message about the merge still comes.
6. buildResponseBlocks and formatResponseMessage get a case for DecisionChangesRequested with the words CHANGES REQUESTED. Today it gives TIMEOUT. In the Slack text the name of the decider and the title have the characters &, < and > escaped, because the name can come from the caller of the API.
7. resetApprovalForReescalation in `internal/autopilot/controller.go` calls Cancel with the id of the old request in place of CancelPending with the task. Cancel also reaches a request that was restored after a restart, and it refuses a later decision on it. Today such a request stays open after a push moved the pull request, and an approval of it is answered with success although nothing is stored.
8. When the Slack handler has to change a card and its message id is empty, it logs a warning with the request id. After a click, it also sends the result to the person who clicked with PostEphemeralToUser.

### Who reads this state
- approval_pending: the restore of the handlers, the list of the API and the prune of expired rows. The new columns are not in the answer of the API.
- The pending map of a handler: a click after NotifyDecision finds no request and is logged as "already-processed", as today. PruneExpired does not see the request any more.
- CancelRequest after NotifyDecision finds no request, so the text of the decision stays. A real cancel (the pull request was closed) still says CANCELLED.
- When the state writer gives ErrApprovalAlreadyDecided, the first decider already changed the card, so there is no call. When it gives a different error, the request stays open with its buttons, as today.

- A decision on a request that no pull request in the daemon carries: the state writer gives no error, and the API answers with success, as today. The card then shows the same answer as the API. Point 7 removes the known way to such a request.

### What ends it
- The change of a card in NotifyDecision: the answer of Slack or Telegram ends it, or a context of 10 seconds of its own. Nothing waits for it. At the limit the card keeps its buttons, there is a warning, and a click on it changes nothing.

## Tests

Each new test has DecisionCard in its name.

- Slack: send, then a new handler with the same store and Rehydrate, then a click: the update goes to the stored channel and message id, and the text shows APPROVED and the person.
- The same restart, then a decision through Manager.RecordDecision: the card shows APPROVED and the decider, and not CANCELLED.
- The same restart, then the expiry in PruneExpired, and the same restart, then CancelRequest: the card shows EXPIRED and CANCELLED.
- No restart, a decision through Manager.RecordDecision: exactly one update of the card, with the decision. Run it with -race and with a waiting goroutine. The same for Telegram.
- An update that hangs: RecordDecision returns at once.
- A click in Slack: exactly one update of the card.
- The state writer fails with a different error: no update, and the request is still pending.
- The decision request_changes: the card shows CHANGES REQUESTED.
- A row with no message id: a warning, no update, and the person who clicked gets the result.
- The name "<!channel>" as the decider: it is escaped in the text.
- The store: the two values are there after a load; a second InsertPendingApproval of the same id keeps them; a database from before the migration opens.
- A request that was restored after a restart, then resetApprovalForReescalation: the card says CANCELLED, a decision on the old id gives ErrRequestCancelled, and the new request can be decided. This test is in the autopilot package.
- Telegram: after a decision through the API, NotifyMerged still sends its message.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/approval/ -run DecisionCard` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/memory/ -run PendingApproval` passes; paste the output into the PR body.
- [ ] Leave the message id out of Rehydrate -> the test with the restart and a click fails
- [ ] Leave out the call of NotifyDecision -> the test with a decision through RecordDecision fails
- [ ] End the waiting goroutine before NotifyDecision -> the test with exactly one update fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The GitHub review handler and the console handler: they have no card. A reminder for an open request. The expiry with no restart: its card still says CANCELLED, as today.

## Refs

- #7290 (the case) · Navigator TASK-704 in this repo

### LEG T2 — repo: qf-studio/pilot — title: fix(executor): a failed push counts as done only when the remote branch holds the commit of the run — and a repair takes a title only from an open or closed pull request of its own repository

probe: present qf-studio/pilot func[[:space:]]pushFailureForgiven\(
probe: present qf-studio/pilot func[[:space:]]\(r[[:space:]]\*Runner\)[[:space:]]pullRequestTitle\(
probe: absent  qf-studio/pilot func[[:space:]]TestPushFailureForgiven_NeedsTheCommitOfTheRun\(

Depends on: #7294

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It is the follow-up of #7294, which gives a repair pull request the title of the first pull request. The review of #7294 found three gaps:

- pushFailureForgiven in `internal/executor/secret_gate.go` accepts a failed push when the branch only exists on the remote (RemoteBranchExists). A repair whose session rebased the branch cannot fast-forward. The timeout salvage (pushAndCreatePRAfterTimeout in `internal/executor/runner.go`) and finalizeDecomposedParentPR in `internal/executor/runner_decompose.go` push with no lease, accept the refused push, and open a pull request that does not hold the repair. #5729 repaired this for the direct path only: pushBranchWithRetry compares the head of the remote and has a lease on task.FixFromSHA. Before #7294 the title of the repair made the scope gate hold such a pull request by accident. Now it can merge.
- pullRequestTitle in `internal/executor/repair_title.go` also takes the title of a first pull request that is already merged. The release notes then name the change two times, and a feat raises the version two times.
- GetPRTitle in `internal/executor/git.go` gives gh only a number. In a clone with the remotes origin and upstream, gh can choose the repository upstream and read a different pull request.

## Scope

1. In pushFailureForgiven, with no daemon repository, the head of the branch on the remote (RemoteBranchHead) must be equal to the local HEAD (LocalHead). A remote that cannot be read, or a local HEAD that cannot be read, is not accepted. The rules for a gate stop, for a failed hand-over and for an agent workspace stay. Its four callers get the new rule with no change of their own code.
2. pushAndCreatePRAfterTimeout and finalizeDecomposedParentPR push with pushBranchCounting (the body of pushBranchWithRetry) in place of git.Push and their own loop. It already has the retries, the lease on task.FixFromSHA, the lease on an auto-preserve commit and the strict compare. Each keeps its present steps for IsPushRefused, for IsPushNothingNew and for a push that failed: the salvage holds the branch for a person, and the split task fails with its present error text, which names the number of pushes that really ran and not gitPushRetryAttempts.
3. leasePushFixContinuation in `internal/executor/runner.go` pushes with the lease only when task.continuesFixPR is true: the run started on the commits of the first pull request. When it is false (the branch was cut again from the base, for example a split task with no worktree), a push over task.FixFromSHA would erase the first change from the remote. It then returns an error that holds nonFastForwardTaskBranchMarker and says that the branch does not start from the footer SHA. With the marker the final status is failed and not infra, so the dispatcher does not run the same paid session again. The rule is in this one function, so the direct path, the salvage and the split task have it.
4. GetPRTitle also reads the state (--json title,state). pullRequestTitle returns task.Title with a line in the log (level info) when the state is MERGED. OPEN and CLOSED are as today.
5. GetPRTitle takes the repository as an argument and gives it to gh with --repo. pullRequestTitle gets the repository from resolveOwnerRepoForBasePresence (task.SourceRepo or, when it is empty, the remote origin; no --repo when origin is not on github.com). Corrected 12-28 after the pre-PR review: a task from the queue never has SourceRepo. When ghDirForDaemonRepo already gives a --repo argument, that one stays, because it comes from the repository of the daemon. When both are empty, the call is as today.

### Who reads this state
- pushFailureForgiven: the epic parent, the hold of a branch, the timeout salvage and the split task. For the epic parent and the hold, a branch on the remote with an older head is now a failed push. The epic then ends with "epic branch push failed", and the hold says that the push failed too and keeps the worktree. Both are the present steps for a failed push, and the commits stay in the clone.
- The case of #1389 (git reports an error and the data is on the remote) is still accepted, because the two heads are equal.

### What ends it
- pushBranchWithRetry: its present number of retries (gitPushRetryAttempts) with their pause, and the context of the caller. The salvage had one try before and now has the same number as the direct path; its finalization context ends it.
- The compare in pushFailureForgiven: one git ls-remote more or less than today, with the context of the caller.
- The read of the title: no change, 30 seconds and the wait delay.

## Tests

- A table test TestPushFailureForgiven_NeedsTheCommitOfTheRun: the remote head is equal to HEAD; it is an older commit; the branch is not there; the remote cannot be read; a gate stop with an equal head.
- The timeout salvage of a repair whose session rebased the branch and committed the fix: the branch on the remote holds the fix, and the pull request has the title of the first one. Read the files of the branch on the remote and not only the title.
- The same for a split task.
- The same salvage, and the remote branch moved to a commit that is not task.FixFromSHA: no pull request is made, the remote branch is not overwritten, and the task is on hold.
- A split task with no worktree, with FromPR and FixFromSHA, and the remote still at FixFromSHA: the branch is cut from main, no push replaces the remote branch, its head is still FixFromSHA, and the task fails with no pull request. TerminalStatus of its result is failed, and its error text says 1 push. The direct path of a repair that started on FixFromSHA and rebased still pushes with the lease.
- The hold of a branch with an older head on the remote and a push that fails: the text says that the push failed.
- pullRequestTitle with a first pull request in the state MERGED: the title of the repair stays. With CLOSED: the title of the first pull request.
- With a fake gh: --repo has task.SourceRepo. With a daemon repository there is exactly one --repo, the one of the daemon.
- Change `internal/executor/push_refused_test.go` where it expects that a branch with a different head is accepted.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run RepairTitle` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run Push` passes; paste the output into the PR body.
- [ ] Accept each branch that exists on the remote again -> TestPushFailureForgiven_NeedsTheCommitOfTheRun fails
- [ ] Use git.Push in the timeout salvage again -> the test with the rebased repair fails
- [ ] Push with the lease when task.continuesFixPR is false -> the test of the split task with no worktree fails
- [ ] Leave out the check of the state MERGED -> its test fails
- [ ] Leave out --repo -> the test with the fake gh fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The scope gate, the other gh calls of the executor that go by a branch name, and a lease for the epic parent, which does not go on with the branch of a different pull request.

## Refs

- #7294 (the title) · #5729 (the same rule for the direct path) · #1389 (the case that stays accepted) · Navigator TASK-704 in this repo

## Refs

- T1 → https://github.com/qf-studio/pilot/issues/7294
- S1 → https://github.com/qf-studio/pilot/issues/7295
- T2 → https://github.com/qf-studio/pilot/issues/7306

- [PR 7288](https://github.com/qf-studio/pilot/pull/7288) (closed) · [PR 7290](https://github.com/qf-studio/pilot/pull/7290) (merged 12-28 09:34Z)

---

**Last Updated**: 2026-12-28
