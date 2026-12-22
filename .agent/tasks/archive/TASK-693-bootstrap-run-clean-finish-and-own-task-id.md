# TASK-693: A bootstrap run ends clean and has its own task id — no tripwire warning on each run, and two runs of one day are two entries

**Status**: ✅ **COMPLETE 12-22 16:14Z, archived: both tickets are released in v2.346.0 and the box proof passed on 12-22 (two hand runs, two task ids, no tripwire line).** Before: ✅ **12-22 13:52Z: THE BOX PROOF PASSES; the task is complete. Two hand runs of the bootstrap on the founder box (v2.346.0, `run_as_user`, two fresh clones of the small repository sqlx, 13:48Z to 13:51Z; the box, through SSM and MCP): each with exit code 0 and a completed row; the task ids are `bootstrap-2026-12-22-a94f670e` and `bootstrap-2026-12-22-cde6e5a9`; no line with "tripwire" in the output of the two commands; no bootstrap workspace left on the disk. Open: archive with nav-task. The known limit of 12-22 stays.** Before: ✅ **12-22 11:41Z: released in v2.346.0 (tag 11:30Z, published 11:33Z, with the founder's word); the founder box runs it (the box, through MCP). Open: the proof on the box (two hand runs of the bootstrap on one day: no tripwire warning, two task ids).** Before: ✅ **12-22 10:09Z: both tickets are merged: #7174 by PR 7175 (09:21Z) and #7176 by PR 7178 (12-22 09:58Z; the first run on Opus 5.6, reported cost 0.281 USD). In no release yet. Open: the proof on the box after a release (two hand runs of the bootstrap on one day).** Before: 🚀 **B2 DISPATCHED 12-22 09:19Z → [pilot#7176](https://github.com/qf-studio/pilot/issues/7176) (`pilot` + `no-decompose`): the self-upgrade waits 4 minutes past the time limit of a bootstrap session. Nothing is held; no draft hold (one constant, the review of Pilot is enough).** Before: 🚧 **12-22 09:19Z: PR 7175 for #7174 is reviewed (session review, level high) and set to merge on green checks, with the founder's word (12-22, option A). One side effect is new: the row of a bootstrap run with `run_as_user` stays `running` while the workspace is removed. A second ticket (the block `### LEG B2`) raises the upgrade wait margin from 2 to 4 minutes. KNOWN LIMIT (founder decision 12-22, no ticket): when an operator stops the hand command during the removal of the workspace, the row stays `running` until a daemon start marks it stalled; the work of the run is in the project.** Before: 🚀 **B1 DISPATCHED 12-22 08:41Z → [pilot#7174](https://github.com/qf-studio/pilot/issues/7174) (`pilot` + `no-decompose`): a bootstrap run removes its workspace before its terminal write and has its own task id; a bootstrap run does not count toward the daily ticket cap (founder decision 12-22, option A). Nothing is held. The pull request is held as a draft for a session review.** Before: 🚧 **12-22 08:28Z: planned with the founder's word of 12-22 ("go"). One ticket is ready for dispatch. Waits for the founder: the daily ticket cap rule (item 3 of the ticket) and the go for the dispatch.**
**Created**: 2026-12-22
**Assignee**: Pilot

---

## Context

**Problem**:
The Navigator bootstrap (`executeNavigatorBootstrap` in `internal/executor/navigator_bootstrap.go`) has two faults on a hosted box. Each one is read in the code of main on 12-22; no ticket of TASK-687 or TASK-690 repairs them.

1. With `run_as_user` set, each run of the hand command writes one Warn line "finish tripwire violation" with the reason that a worktree directory is still present (TASK-581, status of 12-16, v2.344.0). The run removes its agent workspace with a `defer`, and it writes its terminal status before the function returns. The check `checkWorktreePruned` (`internal/executor/finish_tripwires.go`) runs at that write and finds the workspace. The workspace is removed a moment later, so the warning is false, and it hides a real leak.
2. The task id of a run is `bootstrap-` and the date. Two runs of one day have one task id: two projects on 12-16, and a failed and a completed run of one project on 12-15. The claim key holds the project path and a generation, so the store accepts the rows. Each reader that uses the task id alone merges them: the history of the TUI and of the desktop app show one entry, the task routes return only the newest row, and the check of point 1 for one run can report the live workspace of a second run.

**Goal**:
A bootstrap run with `run_as_user` writes no tripwire warning when it leaves no workspace. Each bootstrap run has its own task id, so two runs of one day are two entries in each view.

---

## Known Pitfalls & Patterns

- **PITFALL** (`issue-body-backticked-paths-not-on-main-trip-base-presence-hold`): each backticked path in an issue body must exist on main. The ticket names only files that exist; a new name is plain text.
- **PITFALL** (`get-latest-execution-by-task-id-is-a-like-lookup-without-project-scope`): a lookup by task id has no project scope. The tests of the ticket read rows by their execution id.
- **PITFALL** (`process-guard-keyed-on-execution-path-is-per-task-under-worktree-isolation`): the path of a run is not a key. In the automatic mode the project path of a bootstrap is the workspace of the task, so the new id holds no project name.
- **DECISION** (mem-168): the finish tripwires run at the terminal write so that each end path is checked. The repair makes the bootstrap meet the rule; it adds no exemption.

---

## Acceptance Criteria

- [ ] A bootstrap run with `run_as_user` has no agent workspace on the disk at its terminal write, and the check `checkWorktreePruned` is clean at that moment.
- [ ] Two bootstrap runs of one day have two task ids, for one project and for two projects.
- [ ] Each id still begins with `bootstrap-` and holds the date, so `IsBootstrapTaskID` and the wait of the self-upgrade work as before.
- [ ] The daily ticket cap follows the founder's rule for bootstrap runs.

---

## Route

### Phase 1: The repair
- [x] 1. A bootstrap run removes its workspace before its terminal write, each run has its own task id, and the daily ticket cap follows the rule for bootstrap runs. (#7174)

- [x] 3. The self-upgrade waits 4 minutes past the time limit of a bootstrap session. (#7176)

### Phase 2: The proof
- [x] 2. Run the bootstrap by the hand command on the founder box two times on one day and read the log and the queue: no tripwire warning, two task ids. (operator, needs 1)

### Waits for you
- [x] The daily ticket cap rule: a bootstrap run does not count (founder, 12-22).
- [x] The go for the dispatch (founder, 12-22).

---

## Implementation

### Phase 1: LEG B1
**Files**:
- `internal/executor/navigator_bootstrap.go` - the order of the workspace removal and the terminal write; the task id
- `internal/executor/navigator_bootstrap_test.go`, `internal/executor/navigator_bootstrap_runas_test.go` - the tests
- `internal/memory/store.go` - `CountDistinctTasksInWindow`
- `cmd/pilot/navigator.go`, `docs/content/getting-started/configuration.mdx`, `.agent/system/FEATURE-MATRIX.md` - the texts that name the id

---

## Out of Scope

- A budget key (USD or turns) for the bootstrap session. The limits stay constants (60 turns, 10 minutes).
- The stages 1 and 2 of the cost model of TASK-581.
- The counters of issues and the weekly brief, which count each task id of a bootstrap as one ticket.
- The check `checkRootClean` for the automatic mode on a project that tracks its Navigator folder (not observed).
- The console: how it groups the usage rows of a bootstrap.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| The tripwire warning | Exempt bootstrap ids from the check; remove the workspace before the terminal write | Remove before the write | An exemption hides a real workspace leak of a bootstrap. A ticket run already cleans up before its terminal write. |
| The shape of the task id | The date and a project name; the date and a time; the date and 8 random hex characters | The date and 8 random hex characters | In the automatic mode the function gets the workspace path, so a project name is wrong there. The prefix and the date stay for each reader of the old shape. |
| One ticket or two | One for each fault; one for both | One | Both faults change one function. Two tickets conflict or wait on each other. |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/executor/ -run 'NavigatorBootstrap|IsBootstrapTaskID|CheckWorktreePruned'
go test -race -count=1 ./internal/memory/ -run 'CountDistinctTasksInWindow|Usage'
```

---

## Done

- [x] The ticket is merged and released.
- [x] Two hand runs of one day on the founder box: no line "finish tripwire violation" for them in the daemon log, and two task ids in the queue.

---

## Legs

### LEG B1 — repo: qf-studio/pilot — title: fix(executor): a bootstrap run ends clean and has its own task id — the workspace is removed before the terminal write, and two runs of one day are two entries

probe: present qf-studio/pilot \)[[:space:]]executeNavigatorBootstrap\(
probe: present qf-studio/pilot \)[[:space:]]beginBootstrapExecution\(
probe: present qf-studio/pilot func[[:space:]]checkWorktreePruned\(
probe: present qf-studio/pilot func[[:space:]]IsBootstrapTaskID\(
probe: present qf-studio/pilot \)[[:space:]]CountDistinctTasksInWindow\(
probe: present qf-studio/pilot func[[:space:]]TestNavigatorBootstrap_RecordsExecutionRow\(
probe: absent  qf-studio/pilot func[[:space:]]newNavigatorBootstrapTaskI[D]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-693. `executeNavigatorBootstrap` in `internal/executor/navigator_bootstrap.go` runs the Navigator bootstrap session. It has two faults.

Fault 1. When its argument `inWorkspace` is true (the hand command on a host with `run_as_user`), it makes an agent workspace with `prepareNavigatorBootstrapWorkspace` and removes it with `defer removeWS()`. At its end it calls `lifecycle.Persist`. `Persist` (`internal/executor/lifecycle.go`) runs the finish tripwires, and `checkWorktreePruned` (`internal/executor/finish_tripwires.go`) calls `findOrphanedWorktreeDirs`, which finds the workspace through `agentWorkspaceOrphans` (`internal/executor/agent_workspace.go`), because the `defer` did not run yet. Each such run writes this Warn line, and no workspace stays on the disk:

```
finish tripwire violation ... worktree directory still present after execution
```

Fault 2. The task id of a run is `navigatorBootstrapTaskIDPrefix` and the date (`TaskID: navigatorBootstrapTaskIDPrefix + date`). Two runs of one day have one task id. The claim key holds the project path and a generation (`beginBootstrapExecution` takes the next generation), so the store accepts the rows. The readers that use the task id alone merge the runs: `firstNDistinctByTask` in `internal/dashboard/tui.go`, the history of the desktop app, the task routes of the gateway, and `findOrphanedWorktreeDirs` for a second run of the same project.

## Scope

1. The workspace is gone before the terminal write. In `executeNavigatorBootstrap`, call the removal of the workspace after the copy of the files back into the project and after the report of the changed files, and before the block that calls `lifecycle.Classify`, writes the end event and calls `lifecycle.Persist`. Keep the `defer` for each early return; the removal must be safe to call two times. Do not change what the report or the copy-back reads. Do not add an exemption for bootstrap ids to `checkWorktreePruned` or to a different tripwire.
2. Each run has its own task id. Make the id in one new helper newNavigatorBootstrapTaskID: the prefix, the date in the form 2006-01-02, a hyphen, and 8 lower-case hex characters from a new random UUID (`github.com/google/uuid` is in the module). `IsBootstrapTaskID` stays as it is and must be true for the new and for the old shape. `beginBootstrapExecution` keeps its generation lookup. The name of the agent workspace uses the new id through `prepareNavigatorBootstrapWorkspace`, as today.
3. The daily ticket cap does not count a bootstrap run. `CountDistinctTasksInWindow` in `internal/memory/store.go` leaves out each row whose task id begins with the bootstrap prefix. The `memory` package must not import the `executor` package: put the prefix check into the query with a constant of the `memory` package, and add one test in the `executor` package that fails when that constant and `navigatorBootstrapTaskIDPrefix` differ. `TaskHasExecutionInWindow` stays as it is.
4. Update the texts that name the old id shape: the comments in `internal/executor/navigator_bootstrap.go`, the comment of the bootstrap stage constant in `internal/memory/store.go`, the help text in `cmd/pilot/navigator.go`, the row of `navigator.bootstrap` in `docs/content/getting-started/configuration.mdx`, and the row of the bootstrap session in `.agent/system/FEATURE-MATRIX.md`.
5. Do not change the limits of the session (60 turns, 10 minutes), the allowlist of its tools, the end event, or the usage feed.

## Tests

- `TestNavigatorBootstrap_RecordsExecutionRow` in `internal/executor/navigator_bootstrap_test.go` asserts the exact old id today. Change it: the id has the prefix, the date and 8 hex characters; two runs for one project give two ids and two rows; two projects give two ids. Read each row by its execution id.
- In `internal/executor/navigator_bootstrap_runas_test.go`, add a test with `newAgentWorkspaceEnv` AND a store from `setupTestStore` (the present run-as tests set no store, so `Persist` does not run in them). The test proves that at the terminal write no workspace of the run exists: capture the log and assert that no line "finish tripwire violation" is written, for a run that succeeds and for a run whose backend fails. A check after the function returns proves nothing, because the `defer` already ran.
- In `internal/memory/execution_usage_test.go`, beside the present test of `CountDistinctTasksInWindow`: two bootstrap rows and one ticket row in the window give the count 1.
- `TestIsBootstrapTaskID`, `TestCheckWorktreePruned` and `TestBootstrapAwareTaskChecker` (`cmd/pilot/upgrade_bootstrap_test.go`) pass with no change of their old-shape ids; add one new-shape id to `TestIsBootstrapTaskID`.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'NavigatorBootstrap|IsBootstrapTaskID|CheckWorktreePruned'` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/memory/ -run 'CountDistinctTasksInWindow'` passes; paste the output into the PR body.
- [ ] Move the removal of the workspace back behind the call of Persist -> the new run-as test fails with the line "finish tripwire violation"
- [ ] Make the id helper return the prefix and the date only -> the test of two runs fails
- [ ] Remove the bootstrap condition from the query of CountDistinctTasksInWindow -> the new count test fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A budget key for the bootstrap session. The issue counters and the weekly brief. The check of a clean root for the automatic mode. A kind field for bootstrap rows in the usage feed. A change of the tripwires themselves.

### LEG B2 — repo: qf-studio/pilot — title: fix(upgrade): the self-upgrade waits 4 minutes past the time limit of a bootstrap session — the removal of the workspace before the terminal write has room

probe: present qf-studio/pilot func[[:space:]]newBootstrapAwareTaskChecker\(
probe: present qf-studio/pilot func[[:space:]]TestBootstrapAwareTaskChecker\(
probe: present qf-studio/pilot func[[:space:]]NavigatorBootstrapTimeLimit\(
probe: absent  qf-studio/pilot bootstrapUpgradeMargin[[:space:]]=[[:space:]]4[[:space:]]\*

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-693. The self-upgrade waits for a Navigator bootstrap session in progress: `liveBootstrapIDs` in `cmd/pilot/upgrade.go` counts a running bootstrap row as live while it is younger than `executor.NavigatorBootstrapTimeLimit()` plus the constant `bootstrapUpgradeMargin` (2 minutes). The session time limit is 10 minutes, so the wait is 12 minutes at most.

Since the pull request for issue 7174, a bootstrap run with `run_as_user` removes its agent workspace BEFORE it writes its terminal status. The work after the session is then: the sweep of stray processes, the copy of the files back into the project, and the removal of the workspace (a process sweep and a remove command as the agent user, each with its own time limit). In the worst case this is more than 2 minutes. The row is then still `running` and older than the wait, the daemon restarts for the upgrade, and the late terminal write of the bootstrap is refused.

## Scope

1. In `cmd/pilot/upgrade.go`, set `bootstrapUpgradeMargin` to 4 minutes.
2. Update the comment above the constant: it names the work after the session (the end event, the copy-back, the removal of the workspace before the terminal write) and the new upper limit of 14 minutes for a row of a dead bootstrap process.
3. Update each test and each text that states the old margin or the old limit of 12 minutes (search `cmd/pilot/upgrade_bootstrap_test.go` and the docs). A test that computes its ages from the constant needs no change.
4. Do not change `NavigatorBootstrapTimeLimit`, the poll interval, or the order of the steps in the bootstrap run.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ -run 'BootstrapAwareTaskChecker'` passes; paste the output into the PR body.
- [ ] A test case proves the limit: a running bootstrap row with an age of 13 minutes counts as live, and a row with an age of 15 minutes does not.
- [ ] Set the constant back to 2 minutes -> that test case fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A change of the session time limit. A change of the removal time limits. The order of the removal and the terminal write.

---

## Refs

- TASK-549 and TASK-581 (the bootstrap and its unit economics); the observation of 12-16 is in the status line of TASK-581.
- Research pass of 12-22 (the read of main for both faults).

---

**Last Updated**: 2026-12-22

## Refs

- B1 → https://github.com/qf-studio/pilot/issues/7174
- B2 → https://github.com/qf-studio/pilot/issues/7176
