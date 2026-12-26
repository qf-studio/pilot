# TASK-701: A fetch that hangs does not block the repository — a limit for the fetch before a run, and an end that does not wait for its children

**Status**: ✅ **COMPLETE, archived 12-26 15:12Z: released in v2.348.1 (12-26 15:05Z); the founder box runs it since 15:09Z.** Before: ✅ **12-25 21:04Z: #7267 is merged ([PR 7270](https://github.com/qf-studio/pilot/pull/7270), 20:59Z) and reviewed; its mutation makes a test fail. All code is on main; open: the release of 12-26 (15:00Z).** KNOWN LIMIT (as before #7263): a run that a restart of the daemon cancels during the fetch counts toward the repick cap of 5. Before: 🚀 **12-25 20:11Z: #7263 is merged ([PR 7265](https://github.com/qf-studio/pilot/pull/7265), 19:52Z) and reviewed; each mutation makes a test fail. One small repair is dispatched: [pilot#7267](https://github.com/qf-studio/pilot/issues/7267) (the error names a cancel by the caller again).** KNOWN LIMIT (the choice of the ticket): the 10 minutes are the whole time of one try, so a fetch that is slow but alive is cut too, and there is no config key. Before: 🚀 **12-25: dispatched with the founder's word as [pilot#7263](https://github.com/qf-studio/pilot/issues/7263) (`pilot` + `no-decompose`).** Before: 📝 12-25: planned, each fact checked in the code and with a small test program.
**Created**: 2026-12-25
**Assignee**: Pilot

---

## Context

**Problem**:
Before a run, Pilot fetches the base branch and builds the worktree or the agent workspace. This work holds one lock for each repository, so runs of one repository wait for each other. The fetch has no limit of its own. When the connection to GitHub hangs, the lock stays, and no other run of this repository starts (up to three can run at the same time).

The end of the task does not help. The fetch runs with CombinedOutput and no wait delay, so the kill of the context ends only git and not its child (ssh or git-remote-https), and the call waits for the child. A test program of 12-25 with a limit of 2 seconds and an ssh child that sleeps 25 seconds came back after 25 seconds; with a wait delay of one second it came back after 3.

**Goal**:
A connection that hangs costs one run at most some minutes, and the other runs of the repository then start.

---

## Known Pitfalls & Patterns

- The two points come from the experiment of TASK-698 (rows 6804 and 6810 of `.agent/system/bench/ticket_question_experiment_2026-12.md`).
- Two equal errors stop a task (stalled). So the limit must be long enough that a slow fetch that works is not cut.

---

## Acceptance Criteria

- [ ] A fetch that hangs ends at its limit, also when a child of git still runs, and the lock is free.
- [ ] A second run of the repository that waits then starts.
- [ ] A normal fetch and its one retry work as today.

---

## Route

### Phase 1: The repair
- [x] 1. The fetch before a run has a limit, and at the limit Pilot goes on, also when a child of git still hangs. (#7263)

- [x] 2. The error names a cancel by the caller again. (#7267, needs 1)

### Waits for you
- [x] The dispatch.

---

## Out of Scope

- A smaller section under the lock. The other steps are local git commands; the fetch is the only one that waits for a network.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| How the block ends | the fetch outside the lock; a limit for the fetch | a limit | Two fetches at the same time race on the ref lock and read each other's FETCH_HEAD (GH-6810), so the lock around the fetch is right |
| The length of the limit | 2, 5 or 10 minutes for one try | 10 minutes | The clone exists and gets only new commits; 10 minutes leaves room for a slow line, and a wrong cut costs a failed run |

---

## Verify

The commands are in the Acceptance section of the leg.

---

## Done

- [x] The ticket is merged and reviewed, and a release holds it.

---

## Legs

### LEG L1 — repo: qf-studio/pilot — title: fix(executor): the fetch before a run has a limit of 10 minutes and does not wait for a child that hangs — a connection that hangs no longer blocks each run of the repository

probe: present qf-studio/pilot func[[:space:]]fetchOriginBranchForWorktree\(
probe: present qf-studio/pilot func[[:space:]]terminateGit\(
probe: absent  qf-studio/pilot worktreeFetchTimeout[[:space:]]+=

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. Navigator TASK-701.

fetchOriginBranchForWorktree in `internal/executor/worktree.go` runs git fetch origin BRANCH, one time and after a failure with no FETCH_HEAD a second time. CreateWorktreeWithBranch and createAgentWorkspace (`internal/executor/agent_workspace.go`) call it under the creation lock of the repository (repoCreationLock), so each other run of the repository waits. The fetch has only the context of the task as its limit.

That limit does not work either: the command runs with CombinedOutput and no wait delay. At the end of the context os/exec kills git, but its child (ssh, git-remote-https) holds the output pipe, and the call waits for the child with no end. A test program with a limit of 2 seconds and a child that sleeps 25 seconds came back after 25 seconds.

fastForwardClone in `internal/executor/runner_git.go` shows the pattern to follow: cmd.Cancel with terminateGit (SIGTERM, also for a command of the agent user), cmd.WaitDelay, no change for a command with gitRouteFailed, and exec.ErrWaitDelay after a good end of git is a success.

## Scope

1. Each try of the fetch in fetchOriginBranchForWorktree gets a context of its own from the context of the caller, with the limit worktreeFetchTimeout, a constant of 10 minutes, with cmd.Cancel = terminateGit and a wait delay of 5 seconds, as in fastForwardClone. git stays in the process group of Pilot: a run that a person starts in a terminal can ask for the passphrase of an ssh key, and a new group could not read the terminal. An exec.ErrWaitDelay after exit code 0 is a success. A shorter limit of the caller stays in force. A test can set a shorter value through a package variable or a field of originFetchOptions.
2. When a try ended because of a context, there is no second try. The error is "worktree base fetch failed", as today, and names the limit ("the limit of 10m0s was reached") when it was the new one. When the output shows that FETCH_HEAD was written, the result stays FETCH_HEAD, as today.
3. The pause between the two tries ends when the context of the caller ends.
4. The callers, the lock and the steps after the fetch do not change. Say in the comment of repoCreationLock what bounds the time that the lock is held for the network: two tries of the fetch at most.

### What ends it
- One try of the fetch: git, the context of the caller, or 10 minutes. At the end git gets SIGTERM, on which it removes its lock files, and SIGKILL 5 seconds later (the wait delay); the call then returns, also when a child still holds the output. A child that hangs (ssh, git-remote-https) can live on until its connection ends; it holds no lock of the repository. The runs of the same repository that wait for the lock wait for this.
- The lock: it is free after the fetch and the local git steps, also after an error, as today. A run that waits for the lock does not look at its own context while it waits; with this ticket that wait has an end.
- A fetch that is cut: the task fails in the same way as after a remote that cannot be reached today (status failed, a new try by the dispatcher, a stop after two equal errors). This ticket does not change it.

## Tests

In `internal/executor/worktree_test.go`, with a real repository whose origin is an ssh address and a small shell script as the ssh program (GIT_SSH_COMMAND, or core.sshCommand in the repository):

- The script starts a child that sleeps and waits for it; the limit is 1 second: fetchOriginBranchForWorktree gives the error with the limit within a few seconds, the script ran one time, and the repository has no lock file. The test ends the script and its child itself.
- A script that ends well and leaves a child that holds the output: the fetch is a success after the wait delay.
- Two managers of one repository: the first hangs in the fetch, the second gives an explicit base ref and waits: after the limit of the first, the second gets its worktree.
- A caller whose context ends before the limit: the error comes soon after that, with no second try, and does not name the limit of the fetch.
- The present cases (success, the ref lock with FETCH_HEAD, a remote that cannot be reached with its second try) still pass.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'Fetch|CreateWorktree|AgentWorkspace|ChatClone|CreationLock'` passes; paste the output into the PR body.
- [ ] Remove the limit -> the test with the child that sleeps fails
- [ ] Remove the wait delay -> the test with the child that sleeps fails
- [ ] Try again after the limit -> the test that counts the runs of the script fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A smaller section under the lock, and a wait for the lock that ends with its context. The fetches of other places in Pilot. A config key for the limit. The status of a task whose fetch failed: two equal errors stop the task also when only the network was away; this is so today for each failed fetch. A child of git that lives on after the cut.

### LEG L2 — repo: qf-studio/pilot — title: fix(executor): the error of a fetch that the caller ended says so — "context canceled" is in the text again, so a canceled run is not stored as a failure of git

probe: present qf-studio/pilot errWorktreeFetchLimit[[:space:]]+=
probe: absent  qf-studio/pilot func[[:space:]]TestFetchOriginBranch_CallerEndIsNamed\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It follows #7263 (PR 7265), which is in no release yet.

fetchOriginBranchForWorktree in `internal/executor/worktree.go` makes no second try after the context of the caller ended. Before #7263 the second try failed at its start with the error of the context, so the error of the function held "context canceled" or "context deadline exceeded", and errors.Is found it. Now the error holds only the end of git, for example "signal: terminated". The text "context canceled" is one of the skippedSignatures in `internal/executor/runner.go`, and reclassifyLegacyOutcomes in `internal/memory/store.go` reads it too. So a run that is canceled during the fetch gets the wrong status.

## Scope

When the context of the caller has ended (ctx.Err() is not nil) and the function returns an error, that error wraps the error of the context too, first in the text: "worktree base fetch failed: context canceled: ...". errors.Is finds both the error of the context and the error of git. This is so after the first try, in the pause and after the second try. An error at the limit of the fetch, with a live context of the caller, stays as it is and holds no error of the context.

## Tests

In `internal/executor/worktree_test.go`, TestFetchOriginBranch_CallerEndIsNamed, with the helpers of TestFetchOriginBranch_CallerContextEnds:

- A cancel during the first try, a cancel in the pause and a deadline of the caller during the first try: errors.Is finds the right error of the context, and the text holds it after "worktree base fetch failed: ".
- The limit of the fetch: errors.Is finds neither context.Canceled nor context.DeadlineExceeded, and the text names the limit.
- TerminalStatus of a result whose Error is "failed to create worktree: " and the text of the cancel gives "skipped".

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'FetchOriginBranch|TerminalStatus'` passes; paste the output into the PR body.
- [ ] Leave out the error of the context -> the three cases with an end by the caller fail
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The length of the limit. The status of a run whose fetch reached the limit.

## Refs

- TASK-698 (the experiment that found it), #6804 and #6810 (the lock).

---

**Last Updated**: 2026-12-25

## Refs

- L1 → https://github.com/qf-studio/pilot/issues/7263
- L2 → https://github.com/qf-studio/pilot/issues/7267
