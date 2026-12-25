# TASK-702: The end of a run reports a final stop — a declined ticket shows its answer at once and not at the next pickup

**Status**: 🚀 **12-25 21:04Z: dispatched with the founder's word as [pilot#7272](https://github.com/qf-studio/pilot/issues/7272) (`pilot` + `no-decompose`). After the release that holds it the console session repeats its test on the canary.** Before: 📝 **12-25: planned after a request of the pilot-console session; the cause is checked in the code. Waits for the founder: the dispatch.**
**Created**: 2026-12-25
**Assignee**: Pilot

---

## Context

**Problem**:
When Pilot declines a ticket, the comment and the label `pilot-blocked` come only when the poller offers the ticket again. On the canary (engine 2.347.1, 12-25, test ticket 82) the second run ended at about 14:50:23Z, and the comment came at 14:56:07Z. In that time the ticket has the label `pilot` and no other status label, so the console shows it as waiting. A person waits minutes for an answer that exists already. TASK-695 has this as a known limit.

**Goal**:
Each stop that is final when the run ends is reported when the run ends.

**What the code shows**:

1. beginWithGenerationRetry in `internal/executor/dispatcher.go` judges the last run when the ticket is offered again. Four checks there are final at the end of the run: a refusal of the model, a deterministic failure, a decline with a reason, and the cap of two runs with no progress. All four have the same delay.
2. The delay fits the 5-minute grace of the studio-sdk poller, which counts from the start of the run or of the last pickup (timeline of the test ticket 82): the pickup that wrote the stop was at 14:44:34Z and the restart at 14:45:15Z was picked up at 14:50:06Z; the second run started at 14:50:06Z and was offered again at 14:56:05Z. The backoff of Pilot is too short for it (30 seconds, then doubled). The first run was offered again after 10 seconds, because the poller forgets an issue after a failed result; why it did not do so after the second run is not known (the log of the canary is not read). The repair does not depend on it.
3. handleIssueGeneric waits for the end of the run (WaitForExecution). The studio-sdk writes no label after the handler returns.

---

## Known Pitfalls & Patterns

- TASK-695: the stop writes completed_at of the row, and a restart by a person must be newer than it. An early stop makes this time earlier, which is right.

---

## Acceptance Criteria

- [ ] A declined run has its comment and `pilot-blocked` within seconds after its end.
- [ ] The same is true for the other three final stops.
- [ ] No ticket gets the comment two times.

---

## Route

### Phase 1: The repair
- [ ] 1. The end of a run reports a stop that is final. (#7272)

### Phase 2: The proof
- [ ] 2. After a release: the console session repeats its test on the canary. (operator, needs 1)

### Waits for you
- [x] The dispatch.

---

## Out of Scope

- The stops that need the count of the pickup (the repick cap, the stall cap, the infra cap, equal failures).

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Where the early check runs | in the worker before the row is final; in the handler after its wait | in the handler | The handler reads the status of the row to build its result; a change before that read would turn "declined" into "stalled" there |

---

## Verify

The commands are in the Acceptance section of the leg.

---

## Done

- [ ] The ticket is merged and reviewed, a release holds it, and the proof on the canary passed.

---

## Legs

### LEG R1 — repo: qf-studio/pilot — title: fix(dispatch): a stop that is final is reported when the run ends — the comment and pilot-blocked of a declined ticket no longer wait for the next pickup

probe: present qf-studio/pilot func[[:space:]]\(d[[:space:]]\*Dispatcher\)[[:space:]]stallTaskAfterDecline\(
probe: absent  qf-studio/pilot func[[:space:]]\(d[[:space:]]\*Dispatcher\)[[:space:]]SettleFinishedRun\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. Navigator TASK-702.

beginWithGenerationRetry in `internal/executor/dispatcher.go` judges the last run of a task when the task is offered again. Four of its checks do not need the new offer, because their answer is known when the run ends: priorClaimWasRefusal, priorClaimWasDeterministicFailure, priorClaimWasDeclined, and consecutiveNoProgressOutcomes at dispatcherNoProgressRepickCap. The comment and the label pilot-blocked of these stops come only with that offer. On 12-25 a declined ticket had no answer for 5 minutes and 42 seconds.

handleIssueGeneric in `cmd/pilot/handler_common.go` waits for the run with WaitForExecution and builds its result from the row with classifyWaitedExecution. The poller of the studio-sdk changes no label after the handler returns.

## Scope

1. In `internal/executor/dispatcher.go` move the four checks with their escalations, in their present order, into one method that reports whether it stopped the task. beginWithGenerationRetry calls it at the place of the first of them. The checks before them (an operator cancel, a task that is escalated already) and after them stay where they are.
2. A new method SettleFinishedRun(task, execID) of Dispatcher calls it at the end of a run. It does nothing when the latest claim of the task is not execID (a newer run owns the task), when priorClaimWasOperatorCancelled, priorClaimWasEscalatedForOperatorAttention or priorClaimWasEscalatedRefusal is true, when HasTerminalCompletion says that the task is done or gives an error (an older row of the task can be completed while this run goes on), or when the context of the dispatcher has ended: then the next pickup after the restart judges the row as today.
3. handleIssueGeneric calls it one time after WaitForExecution returned a row and after classifyWaitedExecution has read it, so the result of the handler does not change. It does not call it after an error of the wait, for a dropped pickup, or with no dispatcher.
4. The pickup check stays as the fallback, for example after a restart of the daemon in the middle. The present protections (alreadyStalled in escalateStalledTask, the two "escalated" checks) keep a later pickup from a second comment. They do not cover a pickup at the same moment: both can read the row as declined before one of them writes it. So the write of the new status in escalateStalledTask and in escalateRefusal becomes conditional in the store: it changes the row only when its status and its error text are still the ones that were read, and reports if it did. Only the caller that changed the row writes the event, the comment, the labels and the alert. When the write gives an error, the behaviour stays as today (log it and go on).
5. No change of a text, a label, a cap, a backoff or a counter. SettleFinishedRun does not grow the backoff and does not claim a generation.

### What ends it
- The early report: the calls to GitHub in surfaceStalledIssue and surfaceRefusalIssue have their limit of 30 seconds each, as today. The handler, and with it one slot of the poller, waits for them; before, the pickup waited for them in the same way. An error is logged, and the row is stopped as today.
- A stop of the daemon: when it comes before the report, nothing is written, and the pickup after the start reports it. When it comes in the middle, the row can be stopped with no comment, as can happen at the pickup today.
- No lock is added; the conditional write is one SQL statement.

## Tests

In a test file of `internal/executor` beside the present tests of these stops, with the fake GitHub calls that they use:

- For each of the four stops: SettleFinishedRun at the end of the run writes the status, the comment and the labels that the pickup writes today; a following pickup of the same task starts no run and writes no second comment.
- One run with no progress and no reason: nothing happens (the cap is two); after the second one the stop is reported.
- A completed row, a failed row that is not deterministic, an infra row and an operator cancel: nothing is written.
- A newer claim of the task: nothing is written.
- An older row of the task became completed during the run, and the run is declined: nothing is written.
- The context of the dispatcher has ended: nothing is written, and a new dispatcher on the same store reports the stop at the pickup.
- SettleFinishedRun and a pickup of the same declined task at the same time, many rounds with -race: one comment, one event and one alert in each round.
- A person restarts the declined ticket after the early report (the label path of the present restart tests): the next pickup starts a run.

In `cmd/pilot`, beside the present tests of handleIssueGeneric: a run that ends as declined gives the same handler result as today, and the row is stopped when the handler returns.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'Settle|Decline|Refusal|Deterministic|NoProgress|Repick|Stalled'` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ -run 'HandleIssueGeneric|Repick|Rearm|Stalled'` passes; paste the output into the PR body.
- [ ] Remove the call in handleIssueGeneric -> the test in cmd/pilot fails
- [ ] Call it before classifyWaitedExecution reads the row -> the test of the handler result fails
- [ ] Remove the check of HasTerminalCompletion -> the test with the completed older row fails
- [ ] Write the status with no condition -> the test with both at the same time fails
- [ ] Do not compare the latest claim with execID -> the test with a newer claim fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The stops that depend on the count of the pickup: the repick cap, the stall cap, the infra cap, a streak of equal failures. A row that is stopped with no comment because the daemon stops in the middle. The two alerts of a stopped run (the end of the run and the stop), which now come close together. Runs with no handler that waits, for example after a restart of the daemon. The backoff after a restart of the ticket.

## Refs

- TASK-695 (the known limit), GH-6033, GH-5800, GH-5232, GH-4586.

---

**Last Updated**: 2026-12-25

## Refs

- R1 → https://github.com/qf-studio/pilot/issues/7272
