# TASK-689: The tests of two runs at the same time use worktree isolation — no two runs create a branch in one clone, and the pre-push gate passes on macOS

**Status**: ✅ **COMPLETE 12-22 08:20Z, archived: the ticket is merged (#7131); the known limit stays by the founder's decision of 12-16.** Before: ✅ **12-16 15:19Z: founder decision: NO ticket for `use_worktree: false` with a run limit above one. KNOWN LIMIT: with that explicit value the runs of a project share one clone (no config check, no lock); the default is worktree isolation and no host of ours has the value.** Before: ✅ **12-16 14:38Z: the ticket is merged: #7131 (PR 7133, 14:22Z; one test file, no product change). Session review by hand on the pull request head `c6b98d1e6`, each claim proved by a run on the laptop (macOS): the two-run tests pass 20 of 20 times with the race detector; with worktree isolation off in `startTwoRunDispatcher` the test fails at `assertCloneOnMain` (the clone is on `pilot/GH-9802`); with it off in `parallelQueue` the test fails on macOS at the older check of the two first calls, on each run; no `pilot-worktree-*` directory stays in the temporary directory after the runs (the pull request body did not say which clean-up removes them). After the merge the short tests of the whole `executor` package pass on main `6a0ca4504` on the laptop (`ok ... 892.279s`), the gate step that failed for the tag v2.344.0. On main, in no release yet. Open: the first tag push from the laptop through the full gate; the founder decision on the product rule for `use_worktree: false` with a run limit above one (a known gap: two runs share one clone, no config check and no lock).** Before: 🚀 **T1 DISPATCHED 12-16 13:32Z → [pilot#7131](https://github.com/qf-studio/pilot/issues/7131) (`pilot` + `no-decompose`): the helpers of the two-run tests use worktree isolation, and one assertion proves that the clone stays on `main`. Held: the product rule for `use_worktree: false` with a run limit above one; it waits for the founder.** Before: 🚧 **12-16 13:05Z: planned from the failed pre-push gate of the v2.344.0 tag push. One ticket (the tests) is ready for dispatch. One product decision waits for the founder: the run limit of a project with `use_worktree: false`.**
**Created**: 2026-12-16
**Assignee**: Pilot

---

## Context

**Problem**:
The pre-push gate failed on the laptop (macOS, git 2.52.0) at the tag push of v2.344.0: `TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts` (`internal/executor/dispatcher_test.go`) fails 5 of 5 times alone and 4 of 4 times on the code of v2.343.1. CI on Linux passes. So the fault is older than the merges of 12-15 and 12-16.

The cause, proved in the test log: the helper `parallelQueue` builds the runner with `UseWorktree: boolPtr(false)` and a run limit of two. The rows GH-9770 and GH-9779 have a task branch (`branchedRunRow`), so each run creates its branch in the ONE clone (`runner.go`, the path `!useWorktree` that calls `EnsureBranchFromOrigin`). The two git commands run at the same moment and the second one fails:

```
branch creation failed, aborting execution: failed to create branch pilot/GH-9779 from main: exit status 128: fatal: Unable to create '<clone>/.git/index.lock': File exists.
```

GH-9779 then never calls the backend, and the test fails with `timed out waiting for a backend call to start` (line 8851) or `first two calls = [GH-9779 GH-9771], want GH-9770 and GH-9779` (line 8853).

The helper `startTwoRunDispatcher` has the same set-up (`UseWorktree: boolPtr(false)`, limit two, `initMainBranchRepo`, rows with a branch from `queueTwoRunTask`). Five tests use it: `TestDispatcher_TwoRuns_StopWaitsForBoth`, `..._GetRunningTaskIDsGivesBothThenOneThenNone`, `..._AdmissionPauseBlocksTheSecondStartAndKeepsTheFirst`, `..._QueuedOrRunningCountAndStatus`, `..._TwoRateLimitSignalsArmOnePause`. They did not fail in the gate run of 12-16; the research pass did not check whether each one starts both runs at the same moment.

Production: the default is `use_worktree: true` (`EffectiveUseWorktree`, GH-5908), each run then has its own worktree, and the creation lock of #6804 and #6810 covers the git commands. With the explicit value `use_worktree: false` and a run limit above one (the default limit is 3 since #6958), two runs of one project share one clone and one working tree. No config check and no lock stops this (research pass 12-16, `runner.go:5174-5206`, `config.go:604-618`). This is a product finding; it is NOT in the ticket of this task.

**Goal**:
The tests that start two runs of one project use the production default: each run has its own worktree. The pre-push gate then passes on macOS, and the release needs no bypass of the gate. The tests keep what they pin: a free row behind a conflicting row starts.

---

## Known Pitfalls & Patterns

- **PITFALL** (95%, process-guard-keyed-on-execution-path-is-per-task-under-worktree-isolation): a worktree path is unique for each task, so the tests must read the state of a run by its task ID or its project path, never by the execution path.
- **PITFALL** (98%, mem-177): the pre-push hook of a linked worktree exports an absolute `GIT_DIR`; a git fixture of a test must not reach the real repository. The new set-up keeps each git command in `t.TempDir()` with `cmd.Dir` set.
- **Prior repair** (#6854, TASK-664): the same test got a repair for the order of its two first starts. That repair stays.

---

## Acceptance Criteria

- [ ] `TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts` passes 20 of 20 times on the laptop (macOS), alone and in the package run.
- [ ] The five `TestDispatcher_TwoRuns_*` tests pass 20 of 20 times on the laptop.
- [ ] No product file changes: the diff holds only `_test.go` files of `internal/executor`.
- [ ] No retry on `index.lock` and no sleep hides the collision.
- [ ] The pre-push gate passes on the laptop for the next tag push.

---

## Route

### Phase 1: The tests use the production default
- [x] 1. The two helpers of the two-run tests build the runner with worktree isolation, and one assertion proves that the clone stays on `main`. (#7131)
- [x] 2. Run the two-run tests 20 times on the laptop at the review of the pull request. (operator, needs 1)

### Waits for you
- [x] Decided 12-16: a known limit, no ticket. The product rule for `use_worktree: false` with a run limit above one: clamp the limit to one with a Warn line at the start (recommended), a lock around the branch step, or leave it as a known limit.

---

## Implementation

### Phase 1: LEG T1
**Goal**: no two-run test creates a branch in a shared clone.

**Files**:
- `internal/executor/dispatcher_test.go` - the helpers `parallelQueue` and `startTwoRunDispatcher`, the failed test
- `internal/executor/epic_worktree_integration_test.go` - the model for a runner with worktrees on a temporary repository (read only)

---

## Out of Scope

- A change of `runner.go`, `git.go`, `worktree.go` or the config: the product rule for `use_worktree: false` waits for the founder.
- A test for the direct mode with two runs: that mode with two runs is the open product question.
- The time of the `executor` package in the gate (about 15 to 19 minutes).

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Repair of the tests | Worktrees on in the helpers; a lock around the branch step in the runner; a retry on `index.lock` | Worktrees on in the helpers | It is the production default, it changes no product code, and the collision function that GH-6843 pins does not depend on the workspace. A retry hides the fault. A lock is a product change and covers only the branch step, not the shared working tree. |
| Proof on Linux | A loop of 20 runs only; an assertion on the clone | Both | The executor runs on Linux, where the old set-up passes too. The assertion "the clone stays on main" fails with the old set-up on each host. |

---

## Verify

```bash
go build ./...
go test -race -count=20 -run 'TestProcessQueue_TwoSlots|TestDispatcher_TwoRuns' ./internal/executor/
```

---

## Done

- [x] The pull request of LEG T1 is merged after a session review.
- [x] The laptop run of the Verify command passes (20 of 20).
- [ ] The next tag push passes the pre-push gate with no `--no-verify`.

---

## Refs

- The gate run of 12-16 on commit `d507fb42f`; the bypass of the gate for the tag v2.344.0 with the founder's word (12-16)
- TASK-664 (parallel runs), #6843 (the test), #6854 (its first repair), #6804 and #6810 (the creation lock), #6958 (the default limit 3), GH-5908 (`use_worktree` default)

---

## Legs

### LEG T1 — repo: qf-studio/pilot — title: test(executor): the tests of two runs at the same time use worktree isolation — no two runs create a branch in one clone, and the clone stays on main

probe: present qf-studio/pilot func[[:space:]]parallelQueue\(
probe: present qf-studio/pilot func[[:space:]]startTwoRunDispatcher\(
probe: present qf-studio/pilot func[[:space:]]initMainBranchRepo\(
probe: present qf-studio/pilot func[[:space:]]TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts\(
probe: absent  qf-studio/pilot func[[:space:]]assertCloneOnMai[n]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-689. The test `TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts` in `internal/executor/dispatcher_test.go` fails on macOS (git 2.52.0) each time; it passes on Linux. The helper `parallelQueue` builds the runner with `runner.config = &BackendConfig{UseWorktree: boolPtr(false), SkipSelfReview: true}` and a run limit of two. The rows of that test have a task branch (`branchedRunRow` in `internal/executor/run_conflict_test.go`), so `Runner` takes the path `!useWorktree` in `internal/executor/runner.go` and calls `EnsureBranchFromOrigin` for each run in the SAME clone (`worker.projectPath`, made by `initMainBranchRepo`). Two git commands at the same moment collide:

```
branch creation failed, aborting execution: failed to create branch pilot/GH-9779 from main: exit status 128: fatal: Unable to create '<clone>/.git/index.lock': File exists.
```

The run of GH-9779 ends before its backend call, and the test fails at `backend.waitStart` ("timed out waiting for a backend call to start") or at the check of the two first calls.

The helper `startTwoRunDispatcher` in the same file has the same set-up (worktrees off, limit two, `initMainBranchRepo`, `queueTwoRunTask` gives each task the branch `pilot/<task ID>`). The five tests `TestDispatcher_TwoRuns_*` use it.

The production default is worktree isolation on (`EffectiveUseWorktree` in `internal/executor/backend.go`): each run gets its own worktree from `CreateWorktreeWithBranch`, and the lock `repoCreationLock` in `internal/executor/worktree.go` makes the git commands of two creations run one after the other. The tests must use this default.

## Scope

1. `internal/executor/dispatcher_test.go`, the helper `parallelQueue`: build the runner with worktree isolation on (`UseWorktree: boolPtr(true)`), keep `SkipSelfReview: true`. Rows with no task branch do not use a worktree (`useWorktree` in `internal/executor/runner.go` needs `task.Branch != ""`), so the tests with `safeRunRow` rows must behave as before.
2. The same file, the helper `startTwoRunDispatcher`: the same change.
3. Make the temporary repository fit for a worktree run. Read `internal/executor/epic_worktree_integration_test.go` first: it runs a runner with `UseWorktree: boolPtr(true)` on a temporary repository. Give `initMainBranchRepo` what that set-up needs (for example a local bare remote `origin` in a second `t.TempDir()` with `main` pushed), and nothing more. Each git command of the helper sets `cmd.Dir`; no command may run in the real repository.
4. Clean-up: the worktrees of a test must not stay behind. Use the clean-up of the runner or `t.Cleanup`; say in the pull request which one removes them.
5. A new test helper `assertCloneOnMain(t *testing.T, projectPath string)`: it reads `git rev-parse --abbrev-ref HEAD` in the clone and fails when the answer is not `main`. Call it at the end of `TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts` (each sub-test) and at the end of `TestDispatcher_TwoRuns_StopWaitsForBoth`. With worktree isolation no run moves the clone off `main`.
6. Change no assertion of the tests on the order of the starts, the row statuses or the running set. When an assertion reads a path of a run, read it by task ID or project path, not by the execution path (a worktree path is unique for each task).
7. Change no file that is not a `_test.go` file of `internal/executor`. No retry on `index.lock`, no sleep, no lock in product code.
8. When worktree isolation cannot work in these helpers for a concrete reason, stop: write the reason with the file and line in the pull request body and change nothing that hides the collision.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=20 -run 'TestProcessQueue_TwoSlots|TestDispatcher_TwoRuns' ./internal/executor/` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 -run 'TestProcessQueue|TestDispatcher' ./internal/executor/` passes; paste the output into the PR body.
- [ ] Set UseWorktree back to false in parallelQueue -> TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts fails at assertCloneOnMain
- [ ] Set UseWorktree back to false in startTwoRunDispatcher -> TestDispatcher_TwoRuns_StopWaitsForBoth fails at assertCloneOnMain
- [ ] `git diff --stat origin/main` lists only `_test.go` files under `internal/executor/`; paste the output into the PR body.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A change of the runner, the git helpers, the worktree manager or the config. The rule for a project with `use_worktree: false` and a run limit above one (a founder decision of TASK-689). A new test for the direct mode. The run time of the `executor` package.

## Refs

- Navigator TASK-689 in this repo
- #6843 (the test), #6854 (its first repair), #6804 and #6810 (the creation lock), TASK-664 (parallel runs)

---

**Last Updated**: 2026-12-16

## Refs

- T1 → https://github.com/qf-studio/pilot/issues/7131
