# TASK-695: A person can restart a stalled ticket — the trigger label starts the re-arm check, a parked ticket is not counted toward the stop, and the stop leaves true labels

**Status**: ✅ **COMPLETE, archived 12-24 21:15Z. The repeat on the canary (engine 2.347.1, test ticket 75, 12-24) closed the open question: the second run ended at 20:53:55Z as declined, and Pilot wrote the comment and `pilot-blocked` at 20:59:10Z. The block is written at the next offer of the poller, about 5 minutes after the start of the run, not at its end. KNOWN LIMIT: for that time the console shows the ticket as queued or running, and a restart soon after a stop can also wait some minutes.** Before: ✅ **12-24 20:47Z: the button is proved on the canary (engine 2.347.0, test ticket 68, 12-24): declined and stalled at 09:58:58Z, the console label cycle at 10:02:08Z left the trigger label and no `pilot-blocked`, the daemon accepted the restart at 10:04:28Z (the stalled row became `failed`), and the second run started at 10:04:32Z. A restart soon after a stop can take about 6 minutes (the wait of the poller, read in the code). OPEN: the second run ended as `declined` at 10:04:45Z and no `pilot-blocked` and no comment came until the issue was closed at 10:09:49Z; one repeat with 15 minutes of wait is approved.** Before: ✅ **12-23 07:18Z: all four tickets are merged (#7188, #7189, #7190, #7200 by [PR 7205](https://github.com/qf-studio/pilot/pull/7205)) and released in v2.347.0 (12-23 07:11Z, with the founder's word); the founder box runs it since 07:17Z. Open: the console session proves its button on a stalled ticket of the canary. KNOWN LIMITS (founder decisions 12-22 and 12-23, no ticket): (1) a GitHub token that can comment and cannot add labels makes Pilot repeat the escalation comment on a stalled ticket; (2) a stalled ticket with an old retry label and no `pilot-blocked` can be counted by the sweep and the poller at the same time, so the comment can come early or two times; (3) a parked ticket that is not stalled reacts up to 16 minutes or more after its reason ends; (4) the trigger label does not restart a ticket that stopped at the repick, stall or infra cap; (5) the check reads the first 100 events of an issue; (6) the stop comment does not restart a ticket that the model refused; (7) the cleaner still removes `pilot-blocked` from a stalled ticket in three rare cases (the same issue number in a different repository, one failed store read, a newer declined row).** Before: 🚧 **12-22 18:52Z: #7188, #7189 and #7190 are merged (PR 7192, PR 7199, PR 7193). The session review of PR 7199 found four faults (a skip with no end and no word; the stored counts stay after a daemon start; a parked issue costs one model call each 5 to 6 minutes; two lookups compare the project path differently). Founder decision (12-22, option A): one follow-up ticket for the four, dispatched as [pilot#7200](https://github.com/qf-studio/pilot/issues/7200) (`pilot` + `no-decompose`, draft hold). NO release before #7200 is merged. KNOWN LIMITS (no ticket): the cleaner still removes `pilot-blocked` from a stalled ticket when a different repository of the box has a newer row with the same number, when the store read fails one time, or when a newer declined row hides the stalled row; the trigger label does not restart a ticket that stopped at the repick, stall or infra cap; the check reads the first 100 events of an issue only; the stop comment does not restart a ticket that the model refused.** Before: 🚧 **12-22 18:23Z: #7190 is merged ([PR 7193](https://github.com/qf-studio/pilot/pull/7193), 18:22Z) and #7188 is merged (PR 7192); #7189 runs with three added repairs of the review of PR 7192. NO release before #7189 is merged. KNOWN LIMITS of the cleaner (founder decision 12-22, no ticket): `pilot-blocked` is still removed from a stalled ticket when a different repository of the box has a newer row with the same issue number, when the store read fails one time, or when a newer declined row hides the stalled row; after #7189 the trigger label restarts such a ticket too. KNOWN GAP: the steps in the stop comment do not restart a ticket that the model refused.** Before: 🚀 **THREE TICKETS DISPATCHED 12-22 16:11Z (each `pilot` + `no-decompose`): [pilot#7188](https://github.com/qf-studio/pilot/issues/7188) a parked issue is not counted toward the stop, and the stop leaves true labels; [pilot#7189](https://github.com/qf-studio/pilot/issues/7189) the trigger label restarts an escalated stall (blocked by #7188); [pilot#7190](https://github.com/qf-studio/pilot/issues/7190) the cleaner keeps `pilot-blocked` on a parked ticket. Each pull request is held as a draft for a session review.** Before: 🚧 **12-22 16:10Z: planned with the founder's word of 12-22 ("Approved, go"). Three tickets; the founder approved that the stop adds `pilot-needs-human`.**
**Created**: 2026-12-22
**Assignee**: Pilot

---

## Context

**Problem**:
On a hosted canary box a person gave a parked ticket to Pilot again, and Pilot did not start it (the report of the console session, 12-22; the GitHub timeline of the issue; one research pass on main at v2.346.0).

- 12-09: the ticket stalled at the no-progress repick cap. Pilot added `pilot-blocked`, and the stalled re-arm sweep later added `pilot-needs-human`.
- 12-10: the stale-label cleaner removed `pilot-blocked` after 24 hours.
- 12-10 to 12-22: the poller offered the issue about each 20 minutes. Each skip counted as a lost claim, up to 863.
- 12-22 14:59Z: a person removed `pilot-needs-human` and added the trigger label again. 15:15Z: the daemon added `pilot-in-progress`, refused the dispatch, removed the trigger label and wrote "This issue was re-offered for dispatch 863 times". The issue kept `pilot-in-progress`, so the console showed it as in progress.
- 15:54Z: a person removed `pilot-in-progress`, added `pilot-blocked` and added the trigger label. The daemon re-armed the ticket in 17 seconds, and it shipped in 4 minutes with the same body.

Three faults:

1. A stalled row is re-armed only by `sweepStalledRearm` (`cmd/pilot/rearm_stalled.go`). The sweep looks only at issues with `pilot-blocked` or a retry-ready label. With no such label, the trigger label alone never starts the re-arm check: `HasCompletedExecutionReason` (`cmd/pilot/main.go`) does not count a stalled row as done and runs no check, and the dispatcher refuses the offer (`priorClaimWasEscalatedForOperatorAttention` in `internal/executor/dispatcher.go`).
2. A deliberate skip of a parked issue in `handleGithubIssueEventSDK` (`cmd/pilot/handlers.go`) calls `recordClaimLostDrop`. Three such counts are enough for the stop (`terminalDropPilotStripThreshold`). The stop removes the trigger label and leaves `pilot-in-progress`; its comment names steps that cannot work.
3. `cleanupLabel` (`internal/adapters/github/cleanup.go`) removes `pilot-blocked` after 24 hours also from a ticket that is parked for a person.

**Goal**:
A person restarts a stalled ticket with the trigger label alone. A parked ticket is not counted toward the stop. After a stop the labels of the issue say that it is stopped and waits for a person.

---

## Known Pitfalls & Patterns

- **PITFALL** (`terminal-status-without-rearm-probe-kills-operator-recovery`): a final state with no re-arm check blocks the recovery by a person. This task closes the same gap for an escalated stall.
- **PITFALL** (`stall-status-reused-as-hold-marker`): `stalled` has two meanings: a watchdog kill that the dispatcher retries, and a hold for a person. Ticket 2 touches only the hold.
- **PITFALL** (`poller-labels-in-progress-before-dispatcher-claim-wedge`): the handler adds `pilot-in-progress` before the claim; each refusal path must remove it.
- **PITFALL** (`stalled-rearm-sweep-ignores-body-edit-loops-forever`): a re-arm check with no throttle costs two GitHub calls on each poll tick.
- **PITFALL** (`issue-body-backticked-paths-not-on-main-trip-base-presence-hold`): each backticked path in an issue body must exist on main.
- **Pattern**: the evidence check of a stalled row is `tryRearmStalled` with `latestRearmEvent`: a labeled event of the trigger label, a reopen or a body edit newer than the stall.

---

## Acceptance Criteria

- [ ] An escalated stall with the trigger label, no `pilot-blocked`, no `pilot-needs-human`, and a labeled event of the trigger label newer than the stall gets a new run.
- [ ] The same ticket with no new event gets no run and no stop; the poller skips it with a wait.
- [ ] A skip of a parked issue (the needs-human label, an open pull request, an issue that is no longer eligible) does not grow the count that decides the stop.
- [ ] After a stop the issue has `pilot-needs-human`, has no trigger label and has no `pilot-in-progress`.
- [ ] The cleaner does not remove `pilot-blocked` from an issue with `pilot-needs-human` or from a ticket whose last row is `stalled`.

---

## Route

### Phase 1: The repair
- [x] 1. A skip of a parked issue is not counted toward the stop, and the stop removes `pilot-in-progress`, adds `pilot-needs-human` and names steps that work. (#7188)
- [x] 2. The poller runs the re-arm check for an escalated stall, so the trigger label alone restarts it. (#7189, needs 1)
- [x] 3. The cleaner keeps `pilot-blocked` on a ticket that is parked for a person. (#7190)

- [x] 5. A check with no evidence ends in `pilot-needs-human` and a comment, a restart after a daemon start clears the stored counts, and a parked issue waits longer each time. (#7200, needs 2)

### Phase 2: The proof
- [x] 4. After a release: send the release number to the console session; it proves the button "Give to Pilot again" on a stalled ticket of the canary. (operator, needs 1, 2, 5)

---

## Implementation

### Phase 1: LEG R1
**Files**: `cmd/pilot/handlers.go`, `cmd/pilot/repick_backoff.go`

### Phase 1: LEG R2
**Files**: `cmd/pilot/main.go`, `cmd/pilot/rearm_stalled.go`, `internal/executor/dispatcher.go`, `cmd/pilot/handlers.go`, `cmd/pilot/repick_backoff.go`

### Phase 1: LEG R3
**Files**: `internal/adapters/github/cleanup.go`

---

## Out of Scope

- The retry route of the control API (`cmd/pilot/task_retry.go`); it already applies the right labels for a stalled row.
- A control token for hosted boxes.
- The stalls of the repick hard cap, the stall cap and the infra cap: ticket 2 reports in its pull request whether they have the same dead end; it does not change them.
- The text of the stall comment "the issue body needs a rescope", which is wrong when the cause was the state of the box (seen on 12-09: a rejected GitHub token).
- The console; its label cycle works with no change after tickets 1 and 2.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Where the re-arm check runs | Widen the sweep to each issue with the trigger label; run the check in the poller path | The poller path (`HasCompletedExecutionReason`) | The sweep escalates on a miss, so a wider sweep would park real watchdog stalls. The poller path already runs the checks for canceled, superseded and held rows. |
| Which stalls | Each stalled row; only the stalls the dispatcher refuses | Only the escalated stalls (`priorClaimWasEscalatedForOperatorAttention`) | The dispatcher retries a watchdog stall by itself; a check there would hold a ticket that needs no person. |
| The count of a parked skip | Keep the count and raise the stop limit; a wait with no count | A wait with no count | The stop is for a claim that is lost again and again. A park is a decision, not a lost claim. |
| The label after a stop | Remove only `pilot-in-progress`; also add `pilot-needs-human` | Also add `pilot-needs-human` (founder, 12-22) | The console reads the labels. With the label the ticket shows as stopped and waits for a person. |
| Two tickets or one for the handler | One ticket for the count and one for the stop; one for both | One (ticket 1) | Both change `handleGithubIssueEventSDK`. |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./cmd/pilot/ -run 'Rearm|RepickBackoff|TerminalDrop|TerminalCompletionChecker|NeedsHuman'
go test -race -count=1 ./internal/adapters/github/ -run 'Cleaner'
go test -race -count=1 ./internal/executor/ -run 'Escalat|NoProgress'
```

---

## Done

- [x] The three tickets are merged and released.
- [x] The console session proved its button on a stalled ticket of the canary, and the result is recorded here.

---

## Legs

### LEG R1 — repo: qf-studio/pilot — title: fix(dispatch): a parked issue is not counted toward the stop, and the stop leaves true labels — a wait with no count for a deliberate skip, and the stop removes pilot-in-progress and adds pilot-needs-human

probe: present qf-studio/pilot func[[:space:]]handleGithubIssueEventSDK\(
probe: present qf-studio/pilot func[[:space:]]stripPilotLabelAndCommentSDK\(
probe: present qf-studio/pilot func[[:space:]]unwindGithubStartedLabel\(
probe: present qf-studio/pilot \)[[:space:]]recordClaimLostDrop\(
probe: present qf-studio/pilot func[[:space:]]shouldStripPilotAfterTerminalDrops\(
probe: absent  qf-studio/pilot \)[[:space:]]recordPar[k]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-695. `handleGithubIssueEventSDK` in `cmd/pilot/handlers.go` skips an issue before the dispatch in three cases, and each one calls `repickBackoff.recordClaimLostDrop`: the live admission check (the issue is closed, lost the trigger label or got a label that blocks admission), the needs-human check (the issue has the label pilot-needs-human), and the open pull request check (`FindOpenPRByBranch`). `recordClaimLostDrop` (`cmd/pilot/repick_backoff.go`) grows the count `claimLostDrops` and the wait.

Later in the same function, a refused dispatch reads that count. When it is 3 or more (`terminalDropPilotStripThreshold`, `shouldStripPilotAfterTerminalDrops`), the function calls `stripPilotLabelAndCommentSDK`: it removes the trigger label and writes the comment "Pilot stopped retrying this issue". In the other case it calls `unwindGithubStartedLabel`, which removes the label pilot-in-progress that `applyGithubInProgressLabelSDK` added before the claim.

Two faults were seen on a hosted box. A ticket that was parked with pilot-needs-human for 12 days reached a count of 863 from the needs-human skip alone, with no lost claim. Then a person started it again, the dispatch was refused one time, and the stop fired at once. The stop branch does not call the unwind, so the issue kept pilot-in-progress with no trigger label and no run. Its comment says "To retry, re-add the label (or close and reopen the issue)"; with pilot-in-progress on the issue the poller never takes it.

## Scope

1. In `cmd/pilot/repick_backoff.go`, add a method recordPark on the tracker, beside `recordClaimLostDrop`: it sets the time of the next try to now plus a duration that the caller gives, in memory and in the persisted row, and it changes no count (`claimLostDrops` and the consecutive drop count stay as they are). Use the persister method that `recordClaimLostDrop` uses, with the count unchanged.
2. In `handleGithubIssueEventSDK`, the three skips named in the Context call recordPark with the top wait of the tracker (the base interval shifted by `repickBackoffMaxShift`) where they call `recordClaimLostDrop` today. Keep each log line and each skip reason.
3. Do not change the calls of `recordClaimLostDrop` in `cmd/pilot/main.go` and the function `recordClaimLostDropForOwner`.
4. In the stop branch of `handleGithubIssueEventSDK` (the branch that calls `stripPilotLabelAndCommentSDK`): the stop also removes the label pilot-in-progress and adds the label pilot-needs-human (`labelPilotNeedsHumanSDK`). Order: add pilot-needs-human, remove the trigger label, remove pilot-in-progress, then the comment. A failed label call is logged as today, and the next steps still run.
5. The comment of the stop says what is true: Pilot stopped, the count, which labels it changed, and the steps of a person: remove pilot-needs-human and add the trigger label again. Remove the sentence about close and reopen.
6. `shouldStripPilotAfterTerminalDrops` and `terminalDropPilotStripThreshold` stay as they are.

## Tests

- `cmd/pilot/repick_backoff_test.go`: recordPark sets the wait, also in the persisted row, and leaves both counts as they were; five parks in a row leave `claimLostDrops` at its start value.
- `cmd/pilot/gh5072_needs_human_repick_backoff_test.go`: the needs-human skip still gives a wait, and the claim-lost count stays 0 after it. Update the cases of this file that assert a growth of that count.
- `cmd/pilot/github_sdk_terminal_drop_strip_test.go`: after the stop, the mock GitHub server saw the add of pilot-needs-human, the removal of the trigger label and the removal of pilot-in-progress, and one comment. `TestGithubHandlerSDK_TerminalDropStripWired` checks the order of calls in the source; update it for the new calls.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ -run 'RepickBackoff|TerminalDrop|NeedsHuman|LabelUnwind'` passes; paste the output into the PR body.
- [ ] Make recordPark grow claimLostDrops -> the test of five parks fails
- [ ] Remove the removal of pilot-in-progress from the stop branch -> the stop test fails
- [ ] The PR body quotes the new comment text of the stop.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The re-arm checks in `cmd/pilot/main.go`. The stalled re-arm sweep. The stale-label cleaner. The limit of the stop. The retry route of the control API.

### LEG R2 — repo: qf-studio/pilot — title: fix(dispatch): the trigger label restarts an escalated stall — the poller runs the stalled re-arm check when the issue has no pilot-blocked label

probe: present qf-studio/pilot \)[[:space:]]HasCompletedExecutionReason\(
probe: present qf-studio/pilot \)[[:space:]]tryRearmStalled\(
probe: present qf-studio/pilot \)[[:space:]]sweepStalledRearm\(
probe: present qf-studio/pilot \)[[:space:]]priorClaimWasEscalatedForOperatorAttention\(
probe: present qf-studio/pilot func[[:space:]]latestRearmEvent\(
probe: absent  qf-studio/pilot func[[:space:]]ClaimedRowIsEscalatedStal[l]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Blocked by: #7188

Navigator TASK-695. A row that the dispatcher stalled for a person (an "escalated stall": status stalled, and an error text with one of the four prefixes that `priorClaimWasEscalatedForOperatorAttention` in `internal/executor/dispatcher.go` reads) is re-armed only by `sweepStalledRearm` in `cmd/pilot/rearm_stalled.go`. The sweep looks only at open issues with the label pilot-blocked or a retry-ready label, and it skips an issue with pilot-needs-human. For each candidate it calls `tryRearmStalled`, which reads the evidence (`latestRearmEvent`: a labeled event of the trigger label or of a retry-ready label, a reopen or a body edit, newer than the stall) and then makes the stalled rows failed, clears the repick state and removes pilot-blocked.

When the issue has the trigger label and NOT pilot-blocked (the stale-label cleaner removes pilot-blocked after 24 hours; a person or the hosted console can remove it too), no code runs that check:

- The SDK poller takes the issue as a candidate and calls `HasCompletedExecutionReason` (`cmd/pilot/main.go`). `executor.HasTerminalCompletion` does not count a stalled row as done, so the function returns "not done" with no check.
- The dispatcher then refuses the claim: `priorClaimWasEscalatedForOperatorAttention` is true, `escalateStalledTask` returns on its already-stalled path, and the handler counts a lost claim. After three counts the handler removes the trigger label.

Seen on a hosted box on 12-22: a person removed pilot-needs-human and added the trigger label again on such a ticket; no run started, and Pilot stopped the ticket. With pilot-blocked added by hand the same ticket was re-armed in 17 seconds. The comment block above `tryRearmStalled` says why the check is not reachable from `HasCompletedExecutionReason`; its second reason (the poller never sees a blocked issue) is not true when pilot-blocked is gone.

The issue named in the line "Blocked by" adds the tracker method recordPark (a wait with no count) in `cmd/pilot/repick_backoff.go`. This issue uses it.

## Scope

1. In the `executor` package, add one exported function ClaimedRowIsEscalatedStall that takes the store, the task id and the project path and says whether the claimed row is an escalated stall. Move the row lookup and the prefix check of `priorClaimWasEscalatedForOperatorAttention` into it; that method calls the new function and keeps its return values. No change of behaviour in the dispatcher.
2. In `HasCompletedExecutionReason`, in the branch where the task is not done, before the daily cap check: when the checker has a GitHub client and the claimed row is an escalated stall, call `tryRearmStalled`.
   - It re-armed the task: return "not done" with an empty reason, so the dispatch goes on.
   - It did not re-arm the task: call recordPark with the park wait of item 8 (2 minutes) and return a skip with the reason "stalled: awaiting re-arm evidence".
   - It gave an error: write one Warn line, call recordPark with the same wait, and return the same skip.
   - A row that is stalled and NOT an escalated stall (a watchdog stall) passes through as today, with no GitHub call.
3. `tryRearmStalled` itself refuses (returns false with no error, before it reads the events) when the issue has the label pilot-needs-human. Today only the sweep has that filter. The sweep keeps its own filter.
4. The accepted evidence does not change. In particular this state must re-arm: the issue is open, has the trigger label, has no pilot-blocked and no pilot-needs-human, and has a labeled event of the trigger label newer than the stall. `tryRearmStalled` removes pilot-blocked only when the label is on the issue; make sure that a missing label is no error.
5. Update the comment block above `tryRearmStalled` and the comment of `HasCompletedExecutionReason` so that they describe the new call.
6. In the pull request body, say for the stalls of the repick hard cap, of the stall cap and of the infra cap: which reason text each one writes, whether `priorClaimWasEscalatedForOperatorAttention` matches it, and what a later offer of such an issue with no pilot-blocked does. Do not change these paths.
7. Do not widen the candidate filter of `sweepStalledRearm`.
8. Park wait. The three skips of `handleGithubIssueEventSDK` in `cmd/pilot/handlers.go` (the live admission check, the label pilot-needs-human, the open pull request) call recordPark with the constant repickBackoffTopWait (16 minutes), also on the first skip. A short label state or pull request state then delays an issue for 16 minutes. Replace that constant with one park wait of 2 minutes in `cmd/pilot/repick_backoff.go`, and use it for the three skips and for the miss path of item 2. Remove repickBackoffTopWait when nothing uses it.
9. The stop resets its count. In the stop branch of `handleGithubIssueEventSDK` (the branch that calls `stripPilotLabelAndCommentSDK`), when the stop took the issue out of the queue (item 10), set the claim-lost count of the key to 0, in memory and in the persisted row, with a new method of the tracker. Keep the consecutive drop count. Without this, a person who follows the comment of the stop is stopped again after one refused dispatch and not after three (`terminalDropPilotStripThreshold`).
10. The comment of the stop is written only when the issue is out of the queue: the add of pilot-needs-human succeeded, or the removal of the trigger label succeeded. When both failed, `stripPilotLabelAndCommentSDK` writes no comment and returns the errors, and the count stays; the next refused dispatch tries the stop again. Today the comment is written in each case, so a token that can comment and cannot change labels repeats it without end. The removal of pilot-in-progress is tried in each case, as today.

## Tests

- `cmd/pilot/terminal_completion_checker_test.go` (or a new test file beside it), with the mock GitHub server of the tests in `cmd/pilot/rearm_stalled_test.go`:
  - An escalated stall (the no-progress prefix), an open issue with the trigger label only and a labeled event of the trigger label newer than the stall: the function returns "not done", the stalled rows are failed, and the repick state of the key is cleared.
  - The same with no event newer than the stall: a skip with the reason "stalled: awaiting re-arm evidence", the rows stay stalled, the claim-lost count does not grow, and a wait is set.
  - The same with a newer event AND the label pilot-needs-human: a skip, the rows stay stalled.
  - A stalled row with no escalation prefix: "not done", and the mock server got no request.
  - No GitHub client: "not done", as today.
- `cmd/pilot/repick_backoff_test.go`: the new reset method sets the claim-lost count to 0 in memory and in the persisted row and keeps the consecutive drop count.
- `cmd/pilot/gh5072_needs_human_repick_backoff_test.go`: the first needs-human skip gives a wait of 2 minutes at most.
- `cmd/pilot/github_sdk_terminal_drop_strip_test.go`: a mock server that refuses each label call and accepts comments gets no comment; a server that refuses only the add of pilot-needs-human gets one comment. After a stop that succeeded, the claim-lost count of the key is 0, and one more refused dispatch does not stop the issue again.
- `internal/executor`: a table test of ClaimedRowIsEscalatedStall for the four prefixes, a stalled row with a different text, and a failed row.
- `cmd/pilot/rearm_stalled_test.go`, `cmd/pilot/gh5272_stalled_rearm_test.go` and `cmd/pilot/gh5381_stalled_rearm_test.go` pass; change a case only where it asserts that `tryRearmStalled` re-arms an issue with pilot-needs-human.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ -run 'Rearm|TerminalCompletionChecker|RepickBackoff'` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'EscalatedStall|NoProgress|Escalat'` passes; paste the output into the PR body.
- [ ] Remove the new call of tryRearmStalled from HasCompletedExecutionReason -> the test of the re-arm with the trigger label only fails
- [ ] Remove the needs-human refusal from tryRearmStalled -> the test with the label pilot-needs-human fails
- [ ] Make the miss path call recordClaimLostDrop -> the test of the claim-lost count fails
- [ ] `go test -race -count=1 ./cmd/pilot/ -run 'TerminalDrop|NeedsHuman|OpenPR|Admission'` passes; paste the output into the PR body.
- [ ] Remove the reset of the count from the stop branch -> the test of one more refused dispatch after a stop fails
- [ ] Write the comment also when both label changes failed -> the test with the server that refuses each label call fails
- [ ] The PR body has the report of Scope item 6.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

Each other part of the handler `handleGithubIssueEventSDK`. The limit of the stop and the text of its comment. The stale-label cleaner. The retry route of the control API. The re-arm checks of canceled, superseded and needs_human rows. A change of the stalls of the three caps.

### LEG R3 — repo: qf-studio/pilot — title: fix(cleanup): the stale-label cleaner keeps pilot-blocked on a ticket that is parked for a person — an issue with pilot-needs-human or a stalled last row

probe: present qf-studio/pilot \)[[:space:]]cleanupLabel\(
probe: present qf-studio/pilot func[[:space:]]TestCleaner_Cleanup_StaleBlockedLabelsRemoved\(
probe: absent  qf-studio/pilot func[[:space:]]TestCleaner_Cleanup_BlockedKeptOnParkedIssu[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-695. `cleanupLabel` in `internal/adapters/github/cleanup.go` removes a stale label from an open issue: pilot-in-progress, pilot-failed and pilot-blocked, each after its threshold. For pilot-in-progress it already keeps the label when the latest execution of the task has a terminal status (GH-5299), and for pilot-failed it keeps the label on an issue with the exhausted label (GH-5078). For pilot-blocked it has no such rule: after 24 hours it removes the label and writes a comment that the issue is available again.

The dispatcher adds pilot-blocked when it stalls a ticket for a person (`surfaceStalledIssue` in `internal/executor/dispatcher.go`), and the stalled re-arm sweep (`sweepStalledRearm` in `cmd/pilot/rearm_stalled.go`) finds its candidates by that label. Seen on a hosted box: the cleaner removed pilot-blocked one day after a stall. The row stayed stalled, the issue kept the trigger label and pilot-needs-human, and the poller offered the issue each 20 minutes for 12 days. The comment of the cleaner said that Pilot can retry; that was not true.

## Scope

1. In `cleanupLabel`, for the label pilot-blocked: keep the label (no removal, no comment, one Debug line) when the issue has the label pilot-needs-human.
2. For the label pilot-blocked: keep the label also when the latest execution of the task has the status stalled. Use the lookup of the latest execution that the pilot-in-progress branch of this function uses; when the cleaner has no such lookup configured, the rule of item 1 still applies.
3. No change for pilot-in-progress and pilot-failed, and no change of the thresholds.
4. Update the comment of the function and the doc comment of the blocked threshold so that they name the two rules.

## Tests

- In `internal/adapters/github/cleanup_test.go`, add TestCleaner_Cleanup_BlockedKeptOnParkedIssue with three cases for a pilot-blocked issue older than the threshold: with pilot-needs-human (kept), with a stalled last row (kept), with neither (removed, as `TestCleaner_Cleanup_StaleBlockedLabelsRemoved` proves today).
- `TestCleaner_Cleanup_StaleBlockedLabelsRemoved` passes with no change.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/adapters/github/ -run 'Cleaner'` passes; paste the output into the PR body.
- [ ] Remove the pilot-needs-human rule -> the first case of the new test fails
- [ ] Remove the stalled-row rule -> the second case of the new test fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The rules for pilot-in-progress and pilot-failed. The startup recovery of the cleaner. The stalled re-arm sweep and the handler of the poller.

### LEG R4 — repo: qf-studio/pilot — title: fix(dispatch): the restart of a stalled ticket is complete — a check with no evidence ends in pilot-needs-human and a comment, a restart after a daemon start clears the stored counts, and a parked issue waits longer each time

probe: present qf-studio/pilot func[[:space:]]ClaimedRowIsEscalatedStall\(
probe: present qf-studio/pilot \)[[:space:]]recordStalledRearmMiss\(
probe: present qf-studio/pilot \)[[:space:]]recordPark\(
probe: present qf-studio/pilot \)[[:space:]]setPersister\(
probe: absent  qf-studio/pilot \)[[:space:]]recordGrowingPar[k]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-695. Since the pull request for issue 7189, `HasCompletedExecutionReason` in `cmd/pilot/main.go` runs `tryRearmStalled` for an escalated stall (`executor.ClaimedRowIsEscalatedStall`). With no evidence it calls recordPark with the constant repickParkWait (2 minutes) and returns a skip with the reason "stalled: awaiting re-arm evidence". The review of that change found four faults:

A. The skip has no end. An issue that has the trigger label, has no pilot-blocked and has no event newer than the stall is skipped each 2 minutes and nobody is told. `sweepStalledRearm` does not see it (no pilot-blocked, no retry-ready label), and the stop after three lost claims is never reached, because a park counts nothing. The sweep has the right end for this case: `recordStalledRearmMiss` in `cmd/pilot/rearm_stalled.go` counts the misses and at its limit calls `escalateStalledRearmNoEvidence`, which writes one comment and adds pilot-needs-human.

B. The tracker repickBackoff gets its persister only when the first issue is handled (`setPersister` calls in `cmd/pilot/handlers.go` and `cmd/pilot/handler_common.go`). The check of issue 7189 runs before that. After a daemon start, `recordSuccess` then clears only the memory, and the stored row keeps its counts; the dispatcher reads them and can stall the restarted task again with no run. recordPark makes an entry with counts of 0, and a later write puts these over the stored counts.

C. The three deliberate skips in `handleGithubIssueEventSDK` (`cmd/pilot/handlers.go`: the live admission check, the label pilot-needs-human, the open pull request) wait 2 minutes each time. Before the handler runs, the SDK poller has already called the pre-flight judge (a model call) for the issue. A parked issue thus costs one model call each 5 to 6 minutes, without end. A wait of 16 minutes from the first skip was too long; a wait that never grows is too short.

D. `ClaimedRowIsEscalatedStall` finds the row by the canonical project path (`LatestClaimGeneration`), and `tryRearmStalled` finds it with `LatestStalledExecution`, which compares the stored path as it is. When the path in the config changed its form after the stall, the first finds the row and the second does not, so the task is skipped each time and its new label is never read.

## Scope

1. Fault A. In the branch of `HasCompletedExecutionReason` for an escalated stall, when `tryRearmStalled` returned false or an error:
   - When the issue has the label pilot-needs-human, or is closed, or has no trigger label: call recordPark with repickParkWait, count nothing, and return the skip as today.
   - In each other case call `recordStalledRearmMiss` in place of recordPark, with the error text of the claimed row, and return the same skip. The limit, the comment and the label are the ones of the sweep.
   - `tryRearmStalled` must tell the caller which case it was. Give it one more return value or a small result type, and adapt `sweepStalledRearm`; the behaviour of the sweep does not change.
2. Fault B. In `cmd/pilot/poller_github.go`, where the poller builds its `terminalCompletionChecker` and the store is not nil, set the persister of repickBackoff to a storeRepickBackoffPersister of that store, before the poller and the sweep start. The later `setPersister` calls stay.
3. Fault C. Add a method recordGrowingPark to the tracker in `cmd/pilot/repick_backoff.go` and use it for the three skips in `handleGithubIssueEventSDK`. The wait is repickParkWait for the first park of a key and doubles for each next park, up to 16 minutes (2, 4, 8, 16, 16). The number of parks is in memory only. It starts again at the first wait after `recordSuccess`, and when the last wait of the key ended more than 30 minutes ago. The method changes no drop count. The branch of Scope item 1 keeps the flat wait: it costs one GitHub read and no model call.
4. Fault D. The check uses the project path of the claimed row for `tryRearmStalled`. Make `ClaimedRowIsEscalatedStall` give the claimed execution back to its caller (the dispatcher method `priorClaimWasEscalatedForOperatorAttention` keeps its own return values), and pass the ProjectPath of that row. The backoff key stays the one that `HasCompletedExecutionReason` computes today.
5. In the pull request body, say what a later offer of an issue does when its last row has one of the reason texts "repick backoff hard cap reached", "stall repick cap reached" and "infra repick cap reached", and the issue has the trigger label and no pilot-blocked. Do not change these paths.

## Tests

Use the mock GitHub server of `cmd/pilot/gh7189_escalated_stall_rearm_test.go`.

- A: an escalated stall with the trigger label, no hold label and no newer event: after three checks (open the wait between them) the server saw one comment and the add of pilot-needs-human; a fourth check with that label on the issue adds no comment and grows no count.
- A: the same issue with a newer labeled event on the second check is re-armed, and no comment is written.
- B: a store with a repick row (consecutive drops 5) and a tracker as after a daemon start, with the wiring of Scope item 2: a check with evidence re-arms the task, and the stored row is gone. Put the wiring into a function that the test can call.
- C: `cmd/pilot/repick_backoff_test.go`: five parks of one key give waits of 2, 4, 8, 16 and 16 minutes; the counts of drops stay; after `recordSuccess`, and after a pause of more than 30 minutes, the next wait is 2 minutes. Use an injected clock or set the entry in the test, no sleep.
- D: a stalled row stored with a path that is a symlink to the path of the checker, with a claim, and a newer labeled event: the task is re-armed.
- `cmd/pilot/rearm_stalled_test.go`, `cmd/pilot/gh5272_stalled_rearm_test.go`, `cmd/pilot/gh5381_stalled_rearm_test.go` and `cmd/pilot/gh7189_escalated_stall_rearm_test.go` pass. Change a case only where it asserts that a check with no evidence counts nothing.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ -run 'Rearm|EscalatedStall|RepickBackoff|TerminalCompletionChecker|NeedsHuman|TerminalDrop'` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'EscalatedStall|Escalat|NoProgress'` passes; paste the output into the PR body.
- [ ] Call recordPark in place of recordStalledRearmMiss in the case with no evidence -> the first test of A fails
- [ ] Remove the wiring of the persister at the poller start -> the test of B fails
- [ ] Make recordGrowingPark return the first wait each time -> the test of C fails
- [ ] Pass the project path of the checker to tryRearmStalled -> the test of D fails
- [ ] The PR body has the report of Scope item 5.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The stalls of the three caps. The page limit of the issue events (100). The stale-label cleaner. The order of the pre-flight judge and of the checks in the SDK poller. The text of the stop comment.

---

## Refs

- The report of the console session of 12-22 (the canary issue and its label events).
- Research pass of 12-22 on main at v2.346.0 (the three faults, the earlier repairs GH-5212, GH-5272, GH-5381, GH-5414, GH-4961, GH-5300, GH-6171, GH-5800).

---

**Last Updated**: 2026-12-22

## Refs

- R1 → https://github.com/qf-studio/pilot/issues/7188
- R2 → https://github.com/qf-studio/pilot/issues/7189
- R3 → https://github.com/qf-studio/pilot/issues/7190
- R4 → https://github.com/qf-studio/pilot/issues/7200
