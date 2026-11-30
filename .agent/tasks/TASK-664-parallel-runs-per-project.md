# TASK-664: Parallel runs — two tickets of one project run at the same time, behind a config value that defaults to one

**Status**: 🚀 2026-11-30 15:37Z — the first ticket is dispatched ([#6804](https://github.com/qf-studio/pilot/issues/6804)): each WorktreeManager of one repository shares one creation lock. The second ticket (the agent workspace takes the same lock) is specified and waits for the first.
**Created**: 2026-11-30
**Assignee**: Pilot (the tickets), the session (the reads, the box window)

---

## Context

**Problem**:
Pilot runs one ticket at a time for each project. The baseline of 2026-11-30 (`.agent/system/throughput-roadmap.md`): a ticket waits under one minute at the median but 60 minutes at the 90th percentile, because it waits behind the running ticket of its project. A run takes 18 minutes at the median. 93 % of the runs are one complexity class, so a fast lane has almost no tickets to carry. The founder word of 2026-11-30 ("go next" on the list with the recommended order) starts the program with parallel runs.

The serial point is the project worker of the dispatcher (`internal/executor/dispatcher.go`: one worker for each project path; its queue function takes the oldest queued row and runs it to the end before the next). Projects already run beside each other. `orchestrator.max_concurrent` is not a run limit: it limits poller goroutines that wait for a run.

Nothing in the code is ready for two runs of one repository:
- Each run builds its own WorktreeManager (`internal/executor/runner.go`), so the creation lock of the manager (createMu, the guard of the git race of issue 1312) is never shared.
- With the agent user (run_as_user, on at the founder box) a run gets its own clone, but its creation still runs git commands in the daemon's repository (a fetch, a commit lookup, the transport of the base) with no lock.
- The cleanup of stale worktrees scans by a name match and uses the branch main.
- Several readers of the dispatcher assume one running row for each project.
- The scope-overlap hold of the SDK poller reads paths from the ticket text; a ticket with no path counts as disjoint from each other ticket.
- No check of free memory stands before a second run.

**Goal**:
One project can run two tickets at the same time when its config says so. The default stays one run, and each ticket before the last has no effect until that value is raised. The 90th percentile of the queue wait falls well below 60 minutes with no rise in conflicting pull requests, failed runs or memory pressure.

---

## Known Pitfalls & Patterns

- **PITFALL** (90%, mem-101): the project worker is the one serial point; `orchestrator.max_concurrent` only parks poller goroutines. Reflected: the worker pool ticket changes the worker, not that config value, and the value stays.
- **PITFALL** (85%, mem-102): a fresh WorktreeManager for each call has an unshared createMu, so two runs of one repository bring the git race of issue 1312 back. Reflected: step 1 comes before each other step.
- **PITFALL** (85%, held-task-at-queue-head-starves-serial-project-worker): a held ticket at the head of the queue takes the serial worker again and again. Reflected: the worker pool ticket must take the next runnable row for a free slot, and its tests hold the head.
- **PITFALL** (98%, mem-177): a test with git fixtures can write to the real repository when GIT_DIR is exported. Reflected: each ticket with git tests uses temporary repositories of the test only and no environment of the caller.

---

## Acceptance Criteria

- [ ] Two creations of a worktree or of an agent workspace for one repository never run their git commands on the daemon's repository at the same time.
- [ ] With the default config the behaviour is the behaviour of today: one run for each project.
- [ ] With the value at two for one project, two tickets with disjoint scope run at the same time, and no ticket runs two times.
- [ ] A ticket with no scope in its text runs alone.
- [ ] The box shows the number of runs in flight for each project.
- [ ] After a one-week window on one project: the 90th percentile of the queue wait is lower, and the conflicting pull requests, the failed and stalled runs and the memory stay at the baseline.

---

## Route

### Phase 1: Two creations for one repository are safe
- [ ] 1. Each WorktreeManager of one repository shares one creation lock (#6804)
- [ ] 2. The creation of an agent workspace takes the same lock around its git commands on the daemon's repository (ticket not filed, needs 1)
- [ ] 3. The cleanup of stale worktrees touches only the worktrees of its own ticket and uses the real base branch (ticket not written)

### Phase 2: The dispatcher can hold two runs
- [ ] 4. A config value for the number of runs of one project, default one, with no reader yet (ticket not written)
- [ ] 5. The readers of the dispatcher that assume one running ticket for each project work with a set of running tickets (ticket not written)
- [ ] 6. The project worker runs up to the configured number of tickets; a row is claimed before its run starts; stop and pause wait for each run (ticket not written, needs 4, 5)

### Phase 3: Guards before the first window
- [ ] 7. A ticket with no scope in its text runs alone; the scope guard also covers retries and fix tickets (ticket not written, needs 6)
- [ ] 8. A second run starts only when the free memory of the host is above a limit (ticket not written, needs 6)
- [ ] 9. A metric for the runs in flight of each project; a test that the daily ticket cap holds with two runs (ticket not written, needs 6)

### Phase 4: The window on the box
- [ ] 10. One project of the founder box runs with the value two for one week; the queue wait and the danger metrics are read each day (operator, needs 1 to 9)

### Side tracks
- [ ] The repo primer (a shorter run): its own task document after phase 1
- [ ] Read `executions.peak_rss_mb` on the box for the memory limit of step 8

### Waits for you
- [ ] The word for the window on the box (step 10): a new kind of box change

---

## Implementation

### LEG P1 — repo: qf-studio/pilot — title: fix(executor): each WorktreeManager of one repository shares one creation lock — two runs of one repository cannot race in git worktree add

probe: present qf-studio/pilot func[[:space:]]NewWorktreeManager\(repoPath
probe: present qf-studio/pilot func[[:space:]]NewWorktreeManagerWithPool\(repoPath
probe: present qf-studio/pilot func[[:space:]]TestConcurrentWorktrees\(
probe: absent  qf-studio/pilot func[[:space:]]repoCreationLoc[k]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (parallel runs, step 1). The type WorktreeManager in `internal/executor/worktree.go` has the field createMu: it serializes the creation of a worktree, because two `git worktree add` commands on one repository race on the files of the common git directory (issue 1312). The lock is a field of the manager. But each run builds its own manager: `internal/executor/runner.go` calls NewWorktreeManager(task.ProjectPath) for each task (two places), and the standalone helpers CreateWorktree and CreateWorktreeWithBranch in `internal/executor/worktree.go` do the same. So two managers of one repository never share the lock. Today that does no harm, because the dispatcher runs one ticket at a time for each project. The next tickets of TASK-664 let two tickets of one project run at the same time.

A shared manager is not the fix: a manager holds the base branch of its task (SetBaseBranch), and two tasks can have different base branches.

What must not happen: two managers of the same repository in the creation section at the same time; one lock for different repositories; a deadlock of a manager that takes the lock two times in one call path.

## Scope

1. `internal/executor/worktree.go`: a package function repoCreationLock(repoPath string) *sync.Mutex that returns the one lock of a repository from a package registry (a sync.Map). The key is the cleaned absolute path with symbolic links resolved (filepath.Abs, filepath.EvalSymlinks; when a step fails, the cleaned path); the same repository through a different spelling of the path gets the same lock.
2. The field createMu of WorktreeManager becomes a pointer to that lock, set in NewWorktreeManager and in NewWorktreeManagerWithPool. Each place that locks createMu keeps its place and its order. Read each call path of CreateWorktree, CreateWorktreeWithBranch, Acquire and the pool functions: where a function that holds the lock calls a function that takes it, keep the behaviour of today (the lock is not reentrant).
3. No change to `internal/executor/runner.go` and to the agent workspace code (the next ticket).
4. Tests in `internal/executor/worktree_test.go`, with temporary repositories of the test only (git init in t.TempDir; no environment of the caller: clear GIT_DIR and GIT_WORK_TREE for the git commands of the test):
   - TestRepoCreationLock_SameRepoSameLock (two managers of one path, and one path through a symbolic link: the same pointer).
   - TestRepoCreationLock_DifferentReposDifferentLocks.
   - TestWorktreeManagers_ShareCreationLock: eight goroutines, each with its OWN manager of one repository, call CreateWorktreeWithBranch with different task IDs and branches; each creation succeeds; each cleanup runs; run with the race detector.
   - TestWorktreeManagers_CreationIsSerial: a test seam (a package variable called inside the creation section, nil in production) counts the managers inside the section at the same time; with eight goroutines the maximum is one.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'TestRepoCreationLock|TestWorktreeManagers_|TestConcurrentWorktrees|TestCreateWorktree|TestWorktree'` passes; paste the output into the PR body.
- [ ] Give each manager its own new lock in NewWorktreeManager -> TestWorktreeManagers_CreationIsSerial fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The agent workspace path (createAgentWorkspace). The runner. The cleanup of stale worktrees. The dispatcher and each config value. A lock across processes.

---

### LEG P2 — repo: qf-studio/pilot — title: fix(executor): the creation of an agent workspace takes the creation lock of its repository around the git commands on the daemon's repository

probe: present qf-studio/pilot func[[:space:]]\(m[[:space:]]\*WorktreeManager\)[[:space:]]createAgentWorkspace\(ctx
probe: present qf-studio/pilot func[[:space:]]repoCreationLock\(repoPath
probe: present qf-studio/pilot func[[:space:]]transportWorkspaceBase\(ctx
probe: absent  qf-studio/pilot func[[:space:]]TestCreateAgentWorkspace_DaemonRepoStepsAreSeria[l]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (parallel runs, step 2). With the option run_as_user a run gets its own clone under the workspace root: createAgentWorkspace in `internal/executor/agent_workspace.go`, a method of WorktreeManager. The clone is isolated for each run. But before the clone exists, the function runs git commands in the daemon's repository (m.repoPath): rememberAgentGitIdentity, resolveBaseBranch, fetchOriginBranchForWorktree (a fetch of the base branch, with FETCH_HEAD as a fallback), resolveCommitSHA, and transportWorkspaceBase (it writes a ref of the workspace in the daemon's repository and carries the base to the clone). None of them is under a lock. Two creations for one repository at the same time can fail on a ref lock of the fetch, or read the FETCH_HEAD of the other.

The package function repoCreationLock(repoPath) gives the one creation lock of a repository; each WorktreeManager holds it in createMu.

What must not happen: the lock held while the agent user's commands run in the clone for a long time (the lock covers only the steps on the daemon's repository); a deadlock with a function that already takes createMu; a changed result of the function for one caller.

## Scope

1. `internal/executor/agent_workspace.go`, createAgentWorkspace: take m.createMu from before the first git command on m.repoPath to after the last step that reads or writes the daemon's repository (read transportWorkspaceBase and the steps after it; release the lock as early as the code allows, and before the steps that only work in the clone). Each error return inside the section releases the lock. Say in a comment which step is the last one on the daemon's repository.
2. Tests beside the tests of createAgentWorkspace in the directory of `internal/executor/agent_workspace.go`, in their form (the same fakes for the agent user and the workspace root):
   - TestCreateAgentWorkspace_DaemonRepoStepsAreSerial: a test seam (a package variable called inside the section, nil in production) counts the callers inside the section at the same time; four goroutines, each with its own manager of one repository; the maximum is one; each creation succeeds.
   - TestCreateAgentWorkspace_ErrorReleasesTheLock: a creation that fails inside the section; a second creation after it does not block (a time limit of the test of ten seconds is the proof).
   - TestCreateAgentWorkspace_LockIsNotHeldAfterReturn.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'TestCreateAgentWorkspace|TestAgentWorkspace|TestRepoCreationLock|TestWorktreeManagers_'` passes; paste the output into the PR body.
- [ ] Remove the lock from createAgentWorkspace -> TestCreateAgentWorkspace_DaemonRepoStepsAreSerial fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The worktree path with no agent user. The removal of a workspace. The fetch itself and its fallback. The dispatcher and each config value.

---

## Out of Scope

- Lanes by complexity class and trust-tier auto-merge (roadmap milestones after this one).
- More than two runs for one project.
- A change of `orchestrator.max_concurrent` (it limits poller goroutines, not runs).
- A merge queue for pull requests of one repository: the conflict steps of autopilot handle a conflict; the window measures whether that is enough.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| How two creations of one repository are serialized | One shared WorktreeManager for each repository; one lock for each repository in a package registry | The lock registry | A manager holds the base branch of its task; a shared manager would mix the base branches of two tasks |
| Order of the program | Lanes first; parallel runs first | Parallel runs first | Baseline 2026-11-30: 93 % of runs are one class; the queue tail is the largest wait |
| First value of the limit | Two; the poller value (five) | Two for one project | The memory of the host and the conflict rate are not measured for more |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/executor/ -run 'TestRepoCreationLock|TestWorktreeManagers_|TestCreateAgentWorkspace'
```

---

## Done

- [ ] Steps 1 to 9 are merged and released
- [ ] The window of step 10 ran one week, and its numbers are in `.agent/system/throughput-roadmap.md`
- [ ] The founder decision after the window is recorded (keep two, go back to one, or widen)

---

## Refs

- `.agent/system/throughput-roadmap.md` (baseline and execution rows of 2026-11-30)
- `.agent/tasks/archive/TASK-393-throughput-acceleration.md` (the plan of July; its line numbers and its statement on `max_concurrent` are out of date)
- Code research of 2026-11-30 15:35Z (session report): the project worker, the worktree manager, the agent workspace, the scope hold of the SDK poller

---

**Last Updated**: 2026-11-30

## Refs

- P1 → https://github.com/qf-studio/pilot/issues/6804
