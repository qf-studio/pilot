# TASK-697: A chat turn answers from the newest main — the engine fetches and fast-forwards the project clone before the turn

**Status**: 🚀 **DISPATCHED 12-23 16:18Z → [pilot#7210](https://github.com/qf-studio/pilot/issues/7210) (`pilot` + `no-decompose`): the project clone is fetched and fast-forwarded before a chat turn. The pull request is held as a draft for a session review.** Before: 🚧 **12-23: planned with the founder's word of 12-23 ("yes"). One ticket is ready for dispatch.**
**Created**: 2026-12-23
**Assignee**: Pilot

---

## Context

**Problem**:
On the hosted canary a chat turn of 12-23 14:13Z named four functions of a package and missed the fifth, which merged to main on 12-22 19:43Z and was shipped by the same box (report of the console session). The cause, read in the code at v2.347.0:

1. `ExecuteChatTurn` (`internal/executor/chat_turn.go`) runs the agent in the project clone as it is. Nothing fetches before the turn.
2. The clone moves in two places only, both through `syncMainBranch` (`internal/executor/runner_git.go`): after a ticket run with `executor.sync_main_after_task` (default off), and between the parts of an epic. The first one runs before the pull request of that run merges, so the clone misses the last merged ticket.
3. `syncMainBranch` fetches with no GitHub credentials (`withGitCredentials` is not called), and it moves only a clone on main or master. On a private repository or with a different default branch the clone can stay old with the key on.

**Goal**:
A chat turn on a box with worktree isolation reads the newest state of the default branch. When the update is not possible in a short time, the turn runs with the old state, and one log line says why.

---

## Known Pitfalls & Patterns

- **PITFALL** (98%, mem-177): the pre-push hook exports the git variables of the real repository, and test fixtures then write into it. The tests of the ticket clear them for each git command.
- **PITFALL** (`pitfall_git_reset_hard_in_automated_sync`): an automatic sync never uses `reset --hard`; only `merge --ff-only`.
- **PITFALL** (`issue-body-backticked-paths-not-on-main-trip-base-presence-hold`): each backticked path in an issue body must exist on main.
- **Pattern**: `fetchOriginBranchForWorktree` (`internal/executor/worktree.go`) fetches with credentials and handles a lost ref lock; `detectOriginDefaultBranch` gives the default branch of a clone.

---

## Acceptance Criteria

- [ ] A chat turn after a merge on the remote reads the merged files, with no ticket run between.
- [ ] A chat turn never fails because of the update, and the update never takes longer than its time limit.
- [ ] A clone with local commits, with changed files or on a different branch is not changed.

---

## Route

### Phase 1: The repair
- [ ] 1. The engine updates the project clone before a chat turn, and the present sync fetches with credentials. (#7210)

### Phase 2: The proof
- [ ] 2. After a release: the console session asks the canary chat about code that merged after the last ticket run of that box. (operator, needs 1)

---

## Implementation

### Phase 1: LEG C1
**Files**:
- `internal/executor/runner_git.go` - the update of the clone, the credentials of the present sync
- `internal/executor/chat_turn.go` - the call before the session
- `docs/content/getting-started/configuration.mdx` - the text

---

## Out of Scope

- The default of `executor.sync_main_after_task` and the moment of that sync.
- A box with `use_worktree: false`: a ticket run works in the clone there, so a chat turn does not move it.
- A chat about a branch or a pull request that is not merged.
- The chat adapters that do not use `ExecuteChatTurn`.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Where the update runs | After each merge; on a timer; before a chat turn | Before a chat turn (founder, 12-23) | It is exact at the moment of the question and costs nothing with no chat. |
| A failed update | Fail the turn; answer from the old state | Answer from the old state, one Warn line | An answer from old code is better than no answer when GitHub is down. |
| How often | Each turn; at most one time a minute for each clone | At most one time a minute | A dialogue has many turns; a fetch for each one costs time and calls. |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/executor/ -run 'ChatTurn|ChatClone|SyncMain'
```

---

## Done

- [ ] The ticket is merged and released.
- [ ] A chat turn on the canary names code that merged after the last ticket run of that box.

---

## Legs

### LEG C1 — repo: qf-studio/pilot — title: fix(chat): a chat turn answers from the newest main — the project clone is fetched and fast-forwarded before the turn, with a short time limit

probe: present qf-studio/pilot \)[[:space:]]ExecuteChatTurn\(
probe: present qf-studio/pilot \)[[:space:]]syncMainBranch\(
probe: present qf-studio/pilot func[[:space:]]fetchOriginBranchForWorktree\(
probe: present qf-studio/pilot func[[:space:]]detectOriginDefaultBranch\(
probe: absent  qf-studio/pilot \)[[:space:]]refreshCloneForCha[t]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-697. `ExecuteChatTurn` in `internal/executor/chat_turn.go` runs a read-only session of the agent program in the project clone (`turn.ProjectPath`). It does not fetch first. The clone moves only through `syncMainBranch` in `internal/executor/runner_git.go`: after a ticket run when executor.sync_main_after_task is true (default false; it runs before the pull request of that run merges), and between the parts of an epic. Seen on a hosted box: a chat answer missed a function that the same box had merged 18 hours before.

`syncMainBranch` has two more gaps. Its fetch does not call `withGitCredentials`, which the fetch for a ticket worktree calls (`fetchOriginBranchForWorktree` in `internal/executor/worktree.go`), so it can fail on a private repository. It moves only a clone whose current branch is main or master.

## Scope

1. Add a method refreshCloneForChat on the runner, in `internal/executor/runner_git.go`. For a project path it does these steps:
   - Find the default branch with `detectOriginDefaultBranch`; when it gives an empty string, use the current branch only when that is main or master.
   - When the current branch of the clone is not that branch, change nothing.
   - Fetch that branch with credentials. Use `fetchOriginBranchForWorktree` and the ref that it returns.
   - `git merge --ff-only` with that ref. Never use reset, checkout or clean.
2. Limits. The whole method has a time limit of 15 seconds. It starts at most one update in 60 seconds for each clone, measured from the start of the last try, failed or not. The state is in memory, with a lock for each path: two turns at the same time start one update, and the second one waits for it, at most for the same time limit. Read the time through a function that a test can replace, and make both limits values that a test can set.
3. Call it in `ExecuteChatTurn` after the billing check and before the session starts. The time limit of the turn starts after the update. The update never makes the turn fail: each problem gives one Warn line with the project path and the reason, and the turn runs with the clone as it is. A cancelled context ends the turn as today. A clone that is already at the newest commit writes no line above Debug.
4. Skip the update with one Debug line when `EffectiveUseWorktree()` of the config is false, because a ticket run works in the clone itself there, and when the project path is empty or is not a git repository.
5. `syncMainBranch`: its fetch calls `withGitCredentials`. Its branch rule and its other behaviour do not change. Share the fast-forward step between the two functions when that is simple; do not change the callers of `syncMainBranch`.
6. Docs: in the executor table of `docs/content/getting-started/configuration.mdx` add a row for sync_main_after_task when it has none, and say in one sentence that a chat turn updates the clone by itself when worktree isolation is on.

## Tests

Use real git repositories in temporary folders: a bare remote, the project clone, and a second clone that pushes. Each git command of the tests runs with no GIT_DIR, GIT_WORK_TREE and GIT_INDEX_FILE in its environment: the pre-push hook exports them, and a fixture would then write into the real repository. The fake backend of `internal/executor/chat_turn_test.go` can read a file of the project path when it runs.

- After a push to the remote, a chat turn runs, and the backend sees the new file in the project path.
- The default branch of the remote is develop, and the clone is on it: the same result.
- The clone is on a different branch; the clone has a local commit that is not on the remote; the clone has a changed tracked file that the new commit also changes: in each case the head of the clone is the same after the turn, the local change is still there, and the turn succeeds.
- The remote is gone (its folder is removed): the turn succeeds with the old files, and one Warn line is written.
- Two turns within 60 seconds start one update; with the replaced clock after 60 seconds a second one starts.
- `use_worktree: false`: no update.
- An update that blocks ends at its time limit (set short by the test), and the turn succeeds.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'ChatTurn|ChatClone|SyncMain'` passes; paste the output into the PR body.
- [ ] Remove the call of refreshCloneForChat from ExecuteChatTurn -> the test with the new file fails
- [ ] Use reset with the option hard in place of the fast-forward merge -> the test with the local commit fails
- [ ] Remove the limit of one update in 60 seconds -> the test of two turns fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The default value of sync_main_after_task and the moment of that sync. The worktrees and workspaces of ticket runs. The Navigator bootstrap. A chat about a branch that is not merged.

---

## Refs

- The report of the console session of 12-23 (the canary chat turn).

---

**Last Updated**: 2026-12-23

## Refs

- C1 → https://github.com/qf-studio/pilot/issues/7210
