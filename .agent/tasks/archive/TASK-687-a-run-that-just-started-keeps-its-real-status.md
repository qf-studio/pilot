# TASK-687: A run that just started keeps its real status — the orphan sweep and the reconcile of a daemon start read the age of the row, and a bootstrap run writes its end event

**Status**: ✅ **COMPLETE 12-22 08:20Z, archived: released in v2.344.0.** Before: ✅ **12-16 13:30Z: released in v2.344.0 (12-16 13:29Z, a hand tag with the founder's word; the founder box runs it since 13:29Z, source: the box through MCP). CORRECTION: the first repair of the orphan sweep (#7097, PR 7101) was NOT in v2.343.1, as the records of 12-15 said; the tag v2.343.1 is commit `2bcd668b6`, and PR 7101 merged 17 seconds after the tag push. v2.344.0 is the first release with PR 7101, PR 7106 and each ticket of this task. Open: the box proof with the next bootstrap measurement (TASK-581, needs the founder's word and a spend limit).** Before: ✅ **12-16 10:58Z: each ticket of this task is merged: #7103 (PR 7106), #7107 (PR 7115, its rule removed again by #7121), #7108 (PR 7116), #7121 (PR 7124, 12-16 10:38Z: the self-upgrade waits for a bootstrap run). On main, in no release yet (the newest release is v2.343.1). Session review of PR 7124, verified on the pull request head: the upgrade of a daemon with no bootstrap run is unchanged (one more read of the running rows, the same timing). KNOWN LIMITS of PR 7124, no ticket by the founder's decision of 12-16 to stop the repair rounds: (1) one failed read of the running rows ends the wait, and the upgrade restarts under the bootstrap (from the ticket text of this session: a read error counts as no live row); (2) while the upgrade waits for a bootstrap row, admission of each project is paused, 12 minutes at most, also for the row of a bootstrap process that died; (3) a bootstrap that starts after the wait, while the release is downloaded, is not seen. Open: the release; the box proof of the Done section with the next bootstrap measurement (TASK-581, needs the founder's word and a spend limit).** Before: 🔎 **12-16 10:33Z: #7121 has its pull request (PR 7124, open, in a session review). Session review of PR 7116 (#7108), verified on main: 4 live points, 1 important: the check of the row and the write of the end event are two statements, so a different process can end the row between them. KNOWN LIMIT by the founder's decision of 12-16 (no ticket): after #7121 the case needs a hand restart or a crash inside a bootstrap session and a window of milliseconds. Also a known limit: a daemon restart that is not a self-upgrade (a hand restart, a crash) stalls the row of a live bootstrap session, and on a host with run_as_user the clean-up at the start removes its workspace.** Before: 🚀 **B2 DISPATCHED 12-16 09:10Z → [pilot#7121](https://github.com/qf-studio/pilot/issues/7121) (`pilot` + `no-decompose`; it waits for #7120): the self-upgrade waits for a bootstrap run in progress, and the bootstrap exemption of the daemon start reconcile is removed. Why: the session review of PR 7115 (#7107), level high, verified by one research pass (12-15 21:29Z), showed that the rule of LEG B1 was wrong. It came from the plan of this session, not from the executor: the prefix `bootstrap-` does not tell a hand bootstrap from a daemon bootstrap (`navigator.bootstrap: auto`), a row that the rule leaves alone is not checked again, and on a host with run_as_user the clean-up at a daemon start removes the workspace of a live session with or without the rule. Founder decision 12-15: "Remove it; the upgrade waits". PR 7115 merged at 21:43Z before the answer, so the removal is a part of B2. No release holds PR 7115 (the newest release is v2.343.1). Merged in the night of 12-15: #7108 (PR 7116, the end event follows the real state of the row) and #7107 (PR 7115). Open: the session reviews of PR 7116; a hand restart during a bootstrap session still loses the session (out of scope, the operator chooses that moment).** Before: 🚀 **B1 and A2 DISPATCHED 12-15 20:16Z → [pilot#7107](https://github.com/qf-studio/pilot/issues/7107) (the reconcile of a daemon start) and [pilot#7108](https://github.com/qf-studio/pilot/issues/7108) (the end event follows the real state of the row), each `pilot` + `no-decompose`. #7103 is merged (PR 7106, 20:14Z; on main, in no release yet). Nothing of this task is held.** Before: 🔎 **12-15 20:00Z: session review of PR 7106 (#7103), level high, verified by one research pass on the pull request head: the sweep part and the age helper have no finding; the new end event has one important fault (a completed event on a row that a different writer ended) and three small ones; two comments are wrong. No block for the merge: the fault needs a daemon restart inside a bootstrap session, and the row is stalled with or without the pull request. Repair: LEG A2, held with LEG B1 until #7103 is merged; then both go together (different files).** Before: 🚀 **A1 DISPATCHED 12-15 19:25Z → [pilot#7103](https://github.com/qf-studio/pilot/issues/7103) (`pilot` + `no-decompose`), with the founder's go ("Yes, one ticket after the release"). Held: LEG B1 (the reconcile of a daemon start) until #7103 is merged, because it uses the helper of A1; its default rule is in the decision table and the founder can change it before the dispatch. Deviation from the go: two legs in sequence, not one ticket.** Before: 📝 **12-15 19:25Z: planned from the session review of PR 7101 and one research pass on `origin/main`.**
**Created**: 2026-12-15
**Assignee**: Pilot (legs), the session (plan, reviews)
**Parent**: [TASK-549](../TASK-549-legacy-repo-navigator-bootstrap.md) (legacy repo bootstrap) · **Sibling**: [TASK-581](../TASK-581-bootstrap-unit-economics.md) (the cost measurement needs a bootstrap run with a true status)

---

## Context

**Problem**:
PR 7101 (GH-7097, released in v2.343.1) made the orphan sweep leave a young running row with no event alone, and gave a bootstrap run a start event. The session review of that pull request (level high) found no blocking fault and five leftovers. A research pass on `origin/main` (12-15) confirmed each of them:

1. The sweep (`sweepOrphanedRunningExecutions`, `internal/autopilot/controller.go`) reads the age of the row only when the row has no event. A row whose events are all older than the heartbeat window (120 minutes) and whose `started_at` is now can still be set to failed. The live set of the dispatcher excludes most rows, so this hits a run that a different process started, or a registration window.
2. The reconcile of a daemon start (`reconcileOrphanedExecutions`, `internal/executor/dispatcher.go`) sets each claimed running row to `stalled`. It reads no event and no age. Its comment assumes that each claimed row belongs to a dead daemon. That is false for `pilot navigator bootstrap`: a separate CLI process claims its row through `lifecycle.Begin`. A self-upgrade also runs the reconcile. A bootstrap run that overlaps a restart is `stalled`, and its `Finish` is refused.
3. A bootstrap row has the event `bootstrap_started` and no end event. `lifecycle.Finish` writes no event. The dashboard shows a finished bootstrap row at the first ladder position until `HealFrozenHistoryLadders` stamps it; a failed row never gets a stamp.
4. `orphanRowStart` (controller) is a copy of `staleReference` (`internal/memory/store.go`).
5. Two comments in the controller do not name the age rule.

**Goal**:
A run that just started keeps its real status in each sweep of the daemon. A bootstrap run that is in progress during a daemon restart ends with its true result. The history of a bootstrap run has a start and an end.

---

## Known Pitfalls & Patterns

- **LEARNING** (90%, board-stalled-timestamp-is-created-at-after-self-upgrade-reconciliation): after a hot self-upgrade the reconcile of the start stalled three claims. → LEG B has a test for the path of a start, and its rule is narrow (bootstrap rows only), so a real orphan is still picked again at once.
- **PITFALL** (nextretrygeneration-blind-to-dead-owner-nonterminal-claims, GH-4392): a claimed row of a dead owner that stays non-terminal blocks each later dispatch. → LEG B keeps the `stalled` result for each dispatcher row and puts a time limit on the bootstrap exemption, so no row stays `running` without an end.
- **PATTERN** (timestamp-hardening-parse-then-compare-in-go): compare times in Go, not as text in SQL. → the one age helper of LEG A is a Go method on `memory.Execution`; LEG B uses it.
- **Origin docs**: archive TASK-399 (the orphan sweep), gh-4412 (the floor of the heartbeat window).

---

## Acceptance Criteria

- [ ] The sweep leaves a running row alone when its start is younger than the heartbeat window, with old events or with no event.
- [ ] The sweep still resolves a row whose start and whose newest event are both older than the window.
- [ ] One method of `memory.Execution` gives the age reference (started_at, else created_at); `orphanRowStart` and `staleReference` do not exist.
- [ ] A bootstrap run writes one end event: `completed` on success, `failed` on a failure.
- [ ] The reconcile of a daemon start leaves a young bootstrap row `running`; an old bootstrap row and each dispatcher row get `stalled` as today.

---

## Route

### Phase 1: The sweep and the bootstrap history
- [ ] 1. The orphan sweep reads the age of the row for each row, one age helper exists, and a bootstrap run writes its end event (LEG A1)

### Phase 2: The start of the daemon
- [ ] 2. The reconcile of a daemon start leaves a bootstrap run in progress alone (LEG B1) (needs 1)
- [ ] 3. The end event of a bootstrap run follows the real state of its row (LEG A2) (needs 1)
- [ ] 4. The self-upgrade waits for a bootstrap run in progress; the exemption of step 2 is removed (LEG B2) (needs 2)

### Waits for you
- [ ] The rule of LEG B before its dispatch: the default is "bootstrap rows younger than the bootstrap time limit plus a margin". Say so if you want a different rule.

---

## Implementation

### Phase 1: LEG A1
**Goal**: one age rule in the sweep; one helper; a complete bootstrap history.

**Files**:
- `internal/autopilot/controller.go` - the sweep, two comments, the copy of the helper removed
- `internal/memory/store.go` - the method on `Execution`, `staleReference` removed
- `internal/executor/navigator_bootstrap.go` - the end event
- `internal/autopilot/orphan_sweep_test.go`, `internal/memory/store_test.go`, `internal/executor/navigator_bootstrap_test.go` - tests

### Phase 2: LEG B1
**Goal**: a daemon start does not stall a bootstrap run of a live CLI process.

**Files**:
- `internal/executor/dispatcher.go` - the exemption in `reconcileOrphanedExecutions`, the comment
- `internal/executor/dispatcher_test.go` - three table cases

---

## Out of Scope

- An owner process id for each row (a schema change): the exact answer, too large for this task.
- The dashboard ladder for a bootstrap row: the end event of LEG A makes the ladder correct with the code of today.
- The repeat of the cost measurement: TASK-581, with the founder's word and a spend limit.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Number of tickets | one ticket; two in sequence | **two in sequence** | LEG B uses the helper of LEG A and edits the path of each daemon start; a small pull request there gets a full review. The founder's go was for one ticket; this change is reported to the founder. |
| Age reference in the sweep | the last list entry; the maximum over the events and the row start | **maximum over the events and the row start** | One check for each row; no dependence on the list order. |
| Home of the age helper | a function in the controller; an exported function of `memory`; a method on `Execution` | **method on `Execution`** | The autopilot and the executor import `memory` already; one rule for the age of a row. |
| Rule of the reconcile | a young row rule for each row; an owner process id column; bootstrap rows under the time limit | **bootstrap rows under the time limit plus 2 minutes** | A dispatcher row of a dead daemon must be picked again at once (GH-4392); a column is a schema change; the bootstrap row is the only row that a different live process owns. |
| Protection of a bootstrap run from a restart (12-16, replaces the row above) | keep the reconcile exemption and add an owner process id, a liveness test and a workspace guard; remove it and accept `stalled`; remove it and make the self-upgrade wait | **remove it; the self-upgrade waits for a young running bootstrap row** (founder, 12-15) | The exemption cannot tell the owner of a row and does not save the session on a run_as_user host. The self-upgrade is the restart that occurs with no action of the operator; a wait of 12 minutes at most removes it with about 35 lines and no link between two processes. |
| End event of a bootstrap run | a new stage name; `completed` and `failed` | **`completed` and `failed`** | Both are terminal stages for the dashboard and for the heal code of today. |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/autopilot/ ./internal/memory/ ./internal/executor/ -run 'SweepOrphanedRunning|StartReference|Stale|NavigatorBootstrap|ReconcileOrphanedExecutions'
```

---

## Done

- [ ] LEG A1 is merged and released.
- [ ] LEG B1 is merged and released.
- [ ] Box proof: a bootstrap run on the founder box ends with the events `bootstrap_started` and `completed` (with the next measurement of TASK-581; no extra spend for this proof).

---

## Legs

### LEG A1 — repo: qf-studio/pilot — title: fix(autopilot): the orphan sweep reads the age of a row with old events too — one age helper for the sweep and the stale check, and a bootstrap run writes its end event

probe: present qf-studio/pilot func[[:space:]]orphanRowStart\(
probe: present qf-studio/pilot func[[:space:]]staleReference\(
probe: present qf-studio/pilot func[[:space:]]\(r[[:space:]]\*Runner\)[[:space:]]beginBootstrapExecution\(
probe: absent  qf-studio/pilot func[[:space:]]\(e[[:space:]]\*Execution\)[[:space:]]StartReferenc[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-687. PR 7101 (GH-7097) made the orphan sweep of the autopilot leave a young running row with no event alone, and made the bootstrap command write a start event. A review found four leftovers in the same files.

The sweep is `sweepOrphanedRunningExecutions` in `internal/autopilot/controller.go`. For each candidate row it reads the events of the row. With one event or more it compares the time of the last event with `heartbeatWindow` (the result of `effectiveOrphanRunningWindow`, 120 minutes by default). Only with no event it compares the start of the row (`orphanRowStart`: started_at, else created_at) with the same window. So a row whose events are all old (for example one `queued` event of three hours ago) and whose started_at is a few seconds old is still resolved as failed.

`orphanRowStart` has the same body as `staleReference` in `internal/memory/store.go`.

The bootstrap command (`executeNavigatorBootstrap` in `internal/executor/navigator_bootstrap.go`) makes its row in `beginBootstrapExecution` and writes the event `memory.StageBootstrapStarted` there. At its end it calls `lifecycle.Finish`, which writes no event. So the events of a finished bootstrap row are `[bootstrap_started]` only.

## Scope

1. `internal/memory/store.go`: add one exported method on `Execution`, `StartReference() time.Time`: started_at when the row has one, else created_at. Replace each call of `staleReference` with it and delete `staleReference`. Keep the behaviour of each caller.
2. `internal/autopilot/controller.go`: delete `orphanRowStart`. In `sweepOrphanedRunningExecutions` use one reference time for each candidate: the later of `exec.StartReference()` and the newest event time. Take the newest event time as the maximum over all events of the row; do not rely on the order of the list. One check: when the reference time is younger than `heartbeatWindow`, leave the row alone (`continue`) with one Debug line that has the execution id, the task id and the reference time. Keep the live set check, the merged pull request match and the resolve call as they are.
3. The same file: the doc comment of `sweepOrphanedRunningExecutions` and the comment of `FindOrphanedRunningExecutions` in the store interface of the controller say the rule of point 2, and say that the sweep needs `StartedAt` and `CreatedAt` of each row.
4. `internal/executor/navigator_bootstrap.go`: after the call of `lifecycle.Finish` in `executeNavigatorBootstrap`, write one end event on the row with `r.recordExecutionEvent`: `memory.StageCompleted` when the run has no error, else `memory.StageFailed`. The message is one short sentence with the project path. Write the event only when the execution id is not empty. Write no event when `Finish` returns an error. First read `Finish` in `internal/executor/lifecycle.go` and confirm in the pull request that it writes no event, so a row gets exactly one end event.
5. Tests, table-driven:
   - `internal/autopilot/orphan_sweep_test.go`, the table of `TestSweepOrphanedRunning_LeavesAYoungRowWithNoEvent`: add "one old event and a young started_at" (left alone), "one old event and an old started_at" (resolved), and "two events in reverse order, the newer one young" (left alone).
   - `internal/memory/store_test.go`: `TestExecutionStartReference` with started_at set and with started_at nil.
   - `internal/executor/navigator_bootstrap_test.go`: beside `TestNavigatorBootstrap_RecordsExecutionRow`, a test named `TestNavigatorBootstrap_WritesEndEvent` with two cases: a run with no error has the events `bootstrap_started` then `completed`; a run with an error has `bootstrap_started` then `failed`. Each case asserts exactly two events.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ ./internal/memory/ ./internal/executor/ -run 'SweepOrphanedRunning|StartReference|Stale|NavigatorBootstrap'` passes; paste the output into the PR body.
- [ ] Read the row start only for a row with no event -> the case "one old event and a young started_at" fails
- [ ] Take the last list entry as the newest event -> the case "two events in reverse order" fails
- [ ] Remove the end event -> `TestNavigatorBootstrap_WritesEndEvent` fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The reconcile of a daemon start in `internal/executor/dispatcher.go` (a later issue of TASK-687). The value of the heartbeat window. The dashboard ladder code and `HealFrozenHistoryLadders`. A new column of the executions table. The cost report of the bootstrap.

## Refs

- Navigator TASK-687 in this repo
- #7097 and PR 7101 (the change that this issue completes)

### LEG B1 — repo: qf-studio/pilot — title: fix(executor): the reconcile of a daemon start leaves a bootstrap run in progress alone — a young row of the bootstrap command stays running, so a restart or an upgrade does not stall a live session

probe: present qf-studio/pilot func[[:space:]]\(d[[:space:]]\*Dispatcher\)[[:space:]]reconcileOrphanedExecutions\(
probe: present qf-studio/pilot func[[:space:]]\(exec[[:space:]]\*Execution\)[[:space:]]StartReference\(
probe: absent  qf-studio/pilot func[[:space:]]isLiveBootstrapRo[w]\(

Depends on: #{{A1}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{A1}} merged first: that issue adds the method `StartReference` of `memory.Execution`.

Navigator TASK-687. `reconcileOrphanedExecutions` in `internal/executor/dispatcher.go` runs in `Dispatcher.Start`, before a worker exists. It reads each claimed row that is not terminal (`GetClaimedNonTerminalExecutions`). After the guards and the heal steps for a merged or an open pull request, it sets each running row that is left to `stalled`, writes a `StageStalled` event and clears the repick backoff. The comment above it says why this is safe: one daemon owns each claimed row, so a claimed running row at a start belongs to a dead daemon.

That is false for one kind of row. The command `pilot navigator bootstrap` is a separate process. It claims its row through `lifecycle.Begin`; the task id of the row starts with `bootstrap-` (`internal/executor/navigator_bootstrap.go`). The session has a time limit of `navigatorBootstrapTimeout` (10 minutes). When the daemon restarts in that time (a hand restart, or the self-upgrade, which runs the start code again), the reconcile sets the row to `stalled`. The session then ends with a true result, and `Finish` is refused because the row is terminal.

## Scope

1. `internal/executor/dispatcher.go`: one helper `isLiveBootstrapRow(exec *memory.Execution, now time.Time) bool`. It is true only when the status is running, the task id starts with `bootstrap-`, and `now` minus `exec.StartReference()` is less than `navigatorBootstrapTimeout` plus 2 minutes. Give the margin a named constant.
2. In `reconcileOrphanedExecutions`, before the step that sets a running row to `stalled`: for a row where the helper is true, write one Info line (the execution id, the task id, the age) and go to the next row. Write no event, do not change the status, and do not clear the repick backoff for such a row. Do not count it in the return value.
3. Each other row keeps the behaviour of today: the decomposed parent guard, the completed guard, the heal steps for a merged and an open pull request, the rule of a queued row (GH-6177), and `stalled` for a running row. The order of these steps does not change. A bootstrap row older than the limit is `stalled` as today.
4. Change the comment above the function: it names the one exception and its time limit.
5. Tests in `internal/executor/dispatcher_test.go`, in the table of `TestDispatcher_ReconcileOrphanedExecutions` or beside it with the same set-up:
   - a running row with the task id `bootstrap-2026-12-15` and a start of one minute ago stays running, has no `stalled` event, and the return value does not count it;
   - the same row with a start of 13 minutes ago is `stalled`;
   - a running row with a task id that does not start with `bootstrap-` and a start of one minute ago is `stalled`;
   - `TestReconcileOrphanedExecutions_RunningRowStillStalled` stays and passes with no change.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'ReconcileOrphanedExecutions|NavigatorBootstrap'` passes; paste the output into the PR body.
- [ ] Remove the time limit from the helper -> the case of the 13 minute row fails
- [ ] Remove the prefix check from the helper -> the case of the young row with a normal task id fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

An owner process id column in the executions table. A young row rule for a dispatcher row. The orphan sweep of the autopilot. The heal steps for a pull request. The stale sweep of the dispatcher.

## Refs

- Navigator TASK-687 in this repo
- #7097 and PR 7101

### LEG A2 — repo: qf-studio/pilot — title: fix(executor): the end event of a bootstrap run follows the real state of its row — no completed event on a row that a different writer ended, no missed event after a metrics error, and a cut session says so

probe: present qf-studio/pilot func[[:space:]]TestNavigatorBootstrap_WritesEndEvent\(
probe: present qf-studio/pilot func[[:space:]]\(exec[[:space:]]\*Execution\)[[:space:]]StartReference\(
probe: absent  qf-studio/pilot func[[:space:]]bootstrapEndEven[t]\(

Depends on: #{{A1}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{A1}} merged first: that issue adds the end event that this issue corrects.

Navigator TASK-687. #{{A1}} made `executeNavigatorBootstrap` in `internal/executor/navigator_bootstrap.go` write an end event after `lifecycle.Finish`: `memory.StageCompleted` when the run has no error, else `memory.StageFailed`, and only when `Finish` returns no error. A review found four faults in that code:

- `Finish` returns no error when its status write is refused because a different writer already ended the row (for example the reconcile of a daemon start set it to stalled). The store method returns a bool for "applied", and `Persist` in `internal/executor/lifecycle.go` drops it. So the code adds a completed event to a stalled row.
- `Persist` returns the error of the metrics write also when the status write landed. The code then writes no end event, and the row is completed with only its start event.
- The doc comment of `Persist` has a rule: a caller that records a terminal event calls `recordExecutionEvent` before `Persist`, not after, so a reader that sees the terminal status finds the event. The dispatcher follows it: `Classify`, the event, then `Persist`. The bootstrap code records after.
- A session that the time limit or the turn limit cut has the field Partial set and no error. Its end event says "navigator bootstrap completed".

Two comments are wrong after #{{A1}}: the doc comment of `TestGetStaleRunningExecutions_UsesStartedAtNotCreatedAt` in `internal/memory/store_test.go` now sits above `TestExecutionStartReference`, and a comment in `internal/alerts/engine.go` names the deleted helper staleReference.

## Scope

1. `internal/executor/navigator_bootstrap.go`: one helper `bootstrapEndEvent(runErr error, partial bool, projectPath string)` that returns the stage and the detail text: failed with "navigator bootstrap failed: PATH" for an error; completed with "navigator bootstrap partial (time limit or turn limit): PATH" for a partial session; completed with "navigator bootstrap completed: PATH" for each other case.
2. In `executeNavigatorBootstrap`, replace the call of `lifecycle.Finish` and the event code after it with the order of the dispatcher: `lifecycle.Classify`; then read the row of the execution id from the store; when the read has no error and the status of the row is not terminal, record the end event with `r.recordExecutionEvent`; then `lifecycle.Persist`. Use `IsTerminalStatus` of the executor package; do not write a new list of statuses. A row that is already terminal gets no end event from the bootstrap. A `Persist` error is logged as today and does not remove the event.
3. Keep the rule of #{{A1}}: no event when the execution id is empty.
4. `internal/memory/store_test.go`: move `TestExecutionStartReference` with its own comment so the GH-4033 comment is again directly above `TestGetStaleRunningExecutions_UsesStartedAtNotCreatedAt`. `internal/alerts/engine.go`: the comment names the method StartReference of the Execution type.
5. Tests in `internal/executor/navigator_bootstrap_test.go`:
   - `TestBootstrapEndEvent`: one row for each of the three cases of the helper.
   - In `TestNavigatorBootstrap_WritesEndEvent`, a case "a different writer ends the row during the session": the script hook of the fake backend of that file sets the row to stalled with the guarded status method of the store; after the run the events of the row have no completed event and the status is stalled.
   - A case "the metrics write fails after the status write": make the metrics write fail from the script hook (for example drop its table through the test store); after the run the status is completed and the events are the start event and one completed event.
   - The two cases of #{{A1}} stay and pass.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ ./internal/memory/ ./internal/alerts/ -run 'NavigatorBootstrap|BootstrapEndEvent|StartReference|Stale'` passes; paste the output into the PR body.
- [ ] Record the end event with no look at the row -> the case "a different writer ends the row" fails
- [ ] Record the end event after Persist and only with no error -> the case "the metrics write fails" fails
- [ ] Return "completed" text for a partial session -> its row of TestBootstrapEndEvent fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A new field of the outcome of `Finish` that says whether the write landed (a change for each caller). The reconcile of a daemon start. The orphan sweep. The heal code of the history ladder. The dashboard.

## Refs

- Navigator TASK-687 in this repo
- #{{A1}} and its pull request 7106

### LEG B2 — repo: qf-studio/pilot — title: fix(upgrade): the self-upgrade waits for a bootstrap run in progress, and the daemon start reconcile has no bootstrap exemption — a release does not restart the daemon under a live bootstrap session

probe: present qf-studio/pilot func[[:space:]]isLiveBootstrapRow\(
probe: present qf-studio/pilot type[[:space:]]liveWorkerTaskChecker[[:space:]]struct
probe: present qf-studio/pilot func[[:space:]]runUpgradeRequest\(
probe: absent  qf-studio/pilot type[[:space:]]bootstrapAwareTaskChecke[r][[:space:]]struct

Depends on: #7120

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #7120 merged first: that issue edits the same file of the upgrade code.

Navigator TASK-687. #7107 made the reconcile of a daemon start (`reconcileOrphanedExecutions` in `internal/executor/dispatcher.go`) leave a running row alone when its task id starts with "bootstrap-" and it is younger than the bootstrap time limit plus a margin (`isLiveBootstrapRow`). A review showed that this rule is wrong, and the founder decided to remove it (12-15):

- Two code paths make a row with this task id: the command `pilot navigator bootstrap` (a separate process) and the daemon itself for a project with the config value navigator.bootstrap set to auto (`maybeBootstrapNavigator` in `internal/executor/navigator_bootstrap.go`). Nothing on the row tells them apart. After a restart a row of the dead daemon stays running.
- On a host with run_as_user, the clean-up of agent workspaces at a daemon start removes the workspace of a live bootstrap session. The row stays running and the session loses its work.
- A row that the rule left alone is not checked again by that daemon.

The real cause on a host that upgrades itself is the self-upgrade: it waits only for runs that the daemon knows in memory. The task checker of the upgrade (`runningOnlyTaskChecker` and `liveWorkerTaskChecker` in `cmd/pilot/upgrade.go`, chosen in `cmd/pilot/main.go`) does not see the row of a bootstrap command, because that row belongs to a different process. So a release restarts the daemon in the middle of a bootstrap session.

## Scope

1. `internal/executor/dispatcher.go`: remove `isLiveBootstrapRow`, the constant `bootstrapReconcileMargin`, the call in `reconcileOrphanedExecutions` and the sentences about it in the comment above that function. The function is again as before #7107. `internal/executor/dispatcher_test.go`: remove `TestReconcileOrphanedExecutions_LiveBootstrapRow`; add one row to the table of `TestDispatcher_ReconcileOrphanedExecutions`: a running row with the task id "bootstrap-2026-12-15" and a start of one minute ago is stalled.
2. `internal/executor/navigator_bootstrap.go`: one exported helper `IsBootstrapTaskID(id string) bool` beside the code that builds the task id, and one exported function `NavigatorBootstrapTimeLimit() time.Duration` that returns `navigatorBootstrapTimeout`. The code that builds the id and the helper use one constant for the prefix.
3. `cmd/pilot/upgrade.go`: a new type `bootstrapAwareTaskChecker` that wraps a task checker of the upgrade (the interface TaskChecker of the package upgrade). It has: the inner checker; a function that returns the running rows (the store method `GetActiveExecutions`); a clock function; a poll interval (5 seconds, a field so a test can set it).
   - A row counts as a live bootstrap when its status is running, `executor.IsBootstrapTaskID` is true for its task id, and its age is 0 or more and less than `executor.NavigatorBootstrapTimeLimit()` plus 2 minutes. The age counts from the method StartReference of the row; `GetActiveExecutions` does not read started_at, so the value is created_at, which is correct for a bootstrap row. Give the margin a named constant.
   - `GetRunningTaskIDs` returns the ids of the inner checker plus the task id of each live bootstrap row, with no id two times.
   - `WaitForTasks` first calls the inner checker with the same context and time limit. When that returns no error, it polls until no live bootstrap row is left, or the context ends, or the time limit ends; when the context ends it returns the error of the context; when the time limit ends it returns an error that wraps `executor.ErrDrainTimeout` (as the inner checkers do), so errors.Is with that value stays true and the alert gate of the upgrade keeps its behaviour.
   - An error of the rows function counts as "no live bootstrap row" and writes one Warn line; the upgrade must not hang on a store error.
4. `cmd/pilot/main.go`, the place that chooses `upgradeTaskChecker`: wrap the chosen checker with the new type when the store is not nil. All three choices are wrapped.
5. Because a row older than the limit does not count, a row of a dead bootstrap process holds the upgrade for 12 minutes at most.
6. `.agent/system/FEATURE-MATRIX.md`: in the row that describes the wait of the self-upgrade for active runs, one sentence: the upgrade also waits for a bootstrap run in progress, 12 minutes at most; a hand restart does not wait.
7. Tests in `cmd/pilot/`, table-driven, named `TestBootstrapAwareTaskChecker`:
   - ids: inner ids only; one live bootstrap row is added; a bootstrap row of 13 minutes is not added; a running row with a different task id is not added; a row with a start in the future is not added; the same id from both sources appears one time.
   - wait: returns at once with no live row; returns when the row leaves the running status during the poll; returns the time limit error when the row stays; an error of the inner checker comes back with no poll; an error of the rows function ends the wait with no error.
   - one test that builds the checker the way the start code does (a small function that the start code calls) and asserts that the result is the wrapper for each of the three choices.
   `internal/executor/`: `TestIsBootstrapTaskID` (a real id, a different id, an empty text).

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ ./internal/executor/ -run 'BootstrapAwareTaskChecker|IsBootstrapTaskID|ReconcileOrphanedExecutions|RunUpgradeRequest|UpgradeRequester'` passes; paste the output into the PR body.
- [ ] Keep the bootstrap exemption in the reconcile -> the new row of TestDispatcher_ReconcileOrphanedExecutions fails
- [ ] Return only the inner ids from GetRunningTaskIDs -> the row "one live bootstrap row is added" fails
- [ ] Remove the age limit from the live test -> the row "a bootstrap row of 13 minutes" fails
- [ ] Do not wrap the checker in the start code -> the test of the three choices fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A hand restart of the daemon during a bootstrap session: the operator chooses that moment. The clean-up of agent workspaces at a daemon start. An owner process id on a row. The orphan sweep of the autopilot. The end event of a bootstrap run. The hold of the upgrade for an operator pause and the function `runUpgradeRequest` (no change there).

## Refs

- Navigator TASK-687 in this repo
- #7107 and its pull request 7115 (the change that this issue removes); #7120

---

## Refs

- Session review of PR 7101 (12-15, level high) and the research pass on `origin/main` (12-15)
- [TASK-549](../TASK-549-legacy-repo-navigator-bootstrap.md), [TASK-581](../TASK-581-bootstrap-unit-economics.md)
- #7097, PR 7101

---

**Last Updated**: 2026-12-15

## Refs

- A1 → https://github.com/qf-studio/pilot/issues/7103
- B1 → https://github.com/qf-studio/pilot/issues/7107
- A2 → https://github.com/qf-studio/pilot/issues/7108
- B2 → https://github.com/qf-studio/pilot/issues/7121
