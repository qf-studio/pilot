# TASK-697: A chat turn answers from the newest main — the engine fetches and fast-forwards the project clone before the turn

**Status**: ✅ **COMPLETE, archived 12-25 09:00Z. #7222 is merged ([PR 7225](https://github.com/qf-studio/pilot/pull/7225), 12-25 08:55Z) and waits for the next release; the rest is in v2.347.1 and proved on the canary. KNOWN LIMITS of PR 7225 (founder accepted them with the merge), each only with a merge that is very slow or hangs: an upgrade that starts then pauses new tickets for up to 30 minutes; a finished ticket or a daemon stop can wait 30 minutes for the sync; merges that hang again and again can delay an upgrade for hours; a merge that starts after the drain can still be cut.** Before: 🚧 **12-24 21:15Z: the proof on the canary passed (engine 2.347.1, 12-24): a function that was merged by hand at 21:12:55Z was named and quoted by a chat turn sent at 21:13:15Z, with no ticket run between. Open: #7222 (the slow merge and the upgrade).** Before: 🚧 **12-24 20:47Z: v2.347.1 is released (12-24 15:06Z) with PR 7212, PR 7215 and PR 7220 (small corrections of the review after the merge); the founder box and the canary run it. PR 7219 for #7216 is closed with no merge (founder decision, 12-24): the ticket text said that nothing ends a merge, so a merge that hangs held the self-upgrade with no end. One smaller ticket replaces it: [pilot#7222](https://github.com/qf-studio/pilot/issues/7222) (`pilot` + `no-decompose`, draft hold): the merge gets 30 minutes, the self-upgrade waits for it, no login prompt in the merge. Open: the proof on the canary (approved, the console session does it).** Before: 🚧 **12-24 10:07Z: #7213 is merged ([PR 7215](https://github.com/qf-studio/pilot/pull/7215), 10:06Z), before the scheduled release of 15:00Z. The session review confirmed the repair (seven mutations, each one fails a test) and found three rarer cases: a merge that is stopped at its 5 minutes leaves half-written files, a restart can cut a merge that outlives its turn, and git can ask for a login on the daemon terminal. Founder decision (12-24, option A): merge, and one more ticket, dispatched as [pilot#7216](https://github.com/qf-studio/pilot/issues/7216) (`pilot` + `no-decompose`, draft hold); the release does not wait for it. KNOWN LIMITS (no ticket): two projects that share one repository can get the wrong base branch; a git alias as the origin URL gets no token; a host with "github" in its name gets the token.** Before: 🚧 **12-24 09:06Z: #7210 is merged ([PR 7212](https://github.com/qf-studio/pilot/pull/7212)); the session review found seven faults of the update (the merge is killed at 15 seconds, hooks run, a shared FETCH_HEAD, the configured base branch is ignored, a held lock, a slow fetch never ends, the GitHub token goes to each host). Founder decision (12-24, option A): one repair ticket, dispatched as [pilot#7213](https://github.com/qf-studio/pilot/issues/7213) (`pilot` + `no-decompose`, draft hold). It must merge BEFORE the scheduled release of this repository (each day 16:00 Berlin = 15:00Z). KNOWN LIMITS (no ticket): the files can change while a second chat reads them; the update stops when a team commits its own `.agent` folder over the copies of Pilot.** Before: 🚀 **DISPATCHED 12-23 16:18Z → [pilot#7210](https://github.com/qf-studio/pilot/issues/7210) (`pilot` + `no-decompose`): the project clone is fetched and fast-forwarded before a chat turn. The pull request is held as a draft for a session review.** Before: 🚧 **12-23: planned with the founder's word of 12-23 ("yes"). One ticket is ready for dispatch.**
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
- [x] 1. The engine updates the project clone before a chat turn, and the present sync fetches with credentials. (#7210)

- [x] 3. The update is safe: no hooks, no wrong commit, no broken copy, the right branch, and no token for a different host. (#7213, needs 1)

- [x] 4. A slow merge has 30 minutes, the self-upgrade waits for it, and no login prompt opens in the merge. (#7222, replaces #7216, which is closed; needs 3)

### Phase 2: The proof
- [x] 2. After a release: the console session asks the canary chat about code that merged after the last ticket run of that box. (operator, needs 1, 3)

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

- [x] The ticket is merged and released.
- [x] A chat turn on the canary names code that merged after the last ticket run of that box.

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

### LEG C2 — repo: qf-studio/pilot — title: fix(chat): the clone update before a chat turn is safe — no hooks, no shared FETCH_HEAD, an own limit for the merge, the base branch of the config, and the GitHub token only for a GitHub host

probe: present qf-studio/pilot \)[[:space:]]refreshCloneForChat\(
probe: present qf-studio/pilot func[[:space:]]updateChatClone\(
probe: present qf-studio/pilot func[[:space:]]fastForwardClone\(
probe: present qf-studio/pilot func[[:space:]]HooksOffArgs\(
probe: present qf-studio/pilot func[[:space:]]isGitHubHost\(
probe: absent  qf-studio/pilot chatCloneMergeTimeou[t][[:space:]]*=

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-697. Since the pull request for issue 7210, `refreshCloneForChat` in `internal/executor/runner_git.go` updates the project clone before a chat turn: it fetches the default branch (`fetchOriginBranchForWorktree`) and runs `git merge --ff-only` (`fastForwardClone`). One time limit of 15 seconds holds for each step. The review found seven faults:

A. The merge has the limit of 15 seconds and is then killed with SIGKILL. On a large repository this leaves index.lock and a half-written tree, and each later update of the clone fails.
B. The merge runs the git hooks of the clone (post-merge, a core.hooksPath that the repository sets up, core.fsmonitor) as the daemon user with the environment of the daemon. The fetch already switches hooks off.
C. When the fetch loses a ref lock, `fetchOriginBranchForWorktree` returns the ref FETCH_HEAD. Each fetch in the clone writes that one file, so the merge can move the default branch to a commit of a different fetch, for example of an unmerged pull request.
D. `updateChatClone` compares the clone only with the branch of origin/HEAD. A project with default_branch or branch_from in its config never gets the update when that branch is a different one.
E. The merge command has no WaitDelay. A child process that holds the output pipe keeps the lock of the clone, and each later turn then waits 15 seconds.
F. The fetch is killed at 15 seconds and keeps no progress, so a slow first fetch starts from zero at each try.
G. `withGitCredentials` gives the GitHub token to each remote host. The chat update and the fetch of `syncMainBranch` call it for each project, also for one on a different host. And: the start time of the last update stays set when the update ended only because its turn was cancelled, so the next question within 60 seconds skips the update.

## Scope

1. (A, E) The merge gets its own limit of 5 minutes, a constant chatCloneMergeTimeout. At its end, git gets SIGTERM first (cmd.Cancel) and is killed only after a WaitDelay of 10 seconds. The turn does not wait for the merge longer than the 15 seconds of today; the lock of the clone is held until the merge process has ended. `syncMainBranch` uses the same merge function with the same rules.
2. (B) The merge of the chat update runs with `secretpatterns.HooksOffArgs()`. The merge of `syncMainBranch` does not change here: it runs hooks as today.
3. (C) The chat update merges only the ref origin/BRANCH. When `fetchOriginBranchForWorktree` returns FETCH_HEAD, wait one second and fetch one more time; when it returns FETCH_HEAD again, end the update with an error. No change of `fetchOriginBranchForWorktree` for its other callers.
4. (D) The branch of the update is the configured base branch of the project when it has one (`ResolveBaseBranch` of the project config), else the branch of origin/HEAD, else main or master as today. Find how the runner gets the project config or the base branch for a path today and use that way; when there is none, pass the base branch into the chat turn from the caller that knows the project. When the clone is on a different branch, nothing changes, as today.
5. (F) The fetch gets its own limit of 5 minutes and goes on after the 15 seconds in the background, with the lock held. The turn goes on after 15 seconds with the clone as it is. When the late fetch ends well, the update does NOT merge any more: a turn may read the files. The next turn merges, and it does so without a new fetch when the interval of 60 seconds has not passed.
6. (G) The chat update and the fetch of `syncMainBranch` add the GitHub token only when the host of origin is a GitHub host (`originURL`, `parseRemoteHost`, `isGitHubHost` in `internal/executor/base_presence.go`). For a different host the fetch runs with the ambient git login. Do not change `withGitCredentials` and its other callers. A local path as origin counts as no GitHub host.
7. (G) When an update ended because its turn was cancelled, the start time of the last update is set back to its value before that update.
8. A turn that waits for the lock and reaches its 15 seconds writes one Warn line that says that an update still runs, not that the clone is broken.
9. Update the comments that say one limit holds for all steps, and the sentence in `docs/content/getting-started/configuration.mdx` only when it names a limit.

## Tests

Use the fixtures of `internal/executor/chat_clone_test.go`, with no GIT_DIR, GIT_WORK_TREE and GIT_INDEX_FILE in the environment of each git command. Each limit is a value that a test can set.

- B: a clone with a post-merge hook that writes a file: after the update the new commit is there and the file is not.
- A and E: hold a merge with a smudge filter (hooks are off now) longer than the limit of the turn: the turn returns at its limit, the merge ends well, the clone is at the new commit, and there is no index.lock. A filter that starts a child which keeps the pipe open: after the merge limit and the WaitDelay the lock is free, and the next turn does not wait.
- C: a fake or a wrapper of the fetch that returns FETCH_HEAD two times: the head of the clone does not move, and one Warn line is written.
- D: origin/HEAD is main, the project config says develop, the clone is on develop: the update moves develop.
- F: a fetch slower than the limit of the turn: the turn returns, the head has not moved; the next turn inside the interval moves the head with no second fetch.
- G: an origin on a different host gets no token: the credential provider of `internal/executor/git_credentials_hooks_test.go` is not called. An origin on a GitHub host: it is called.
- G: a turn is cancelled during its fetch; the next turn inside the interval starts an update.
- The tests of issue 7210 pass; change one only where it used a hook to hold the merge or asserts the one shared limit.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'ChatTurn|ChatClone|SyncMain|GitCredentials'` passes; paste the output into the PR body.
- [ ] Remove HooksOffArgs from the merge of the chat update -> the test with the post-merge hook fails
- [ ] Accept the ref FETCH_HEAD in the chat update -> the test of C fails
- [ ] Use the limit of the turn for the merge -> the test with the slow merge fails
- [ ] Ignore the configured base branch -> the test of D fails
- [ ] Call withGitCredentials for each host -> the test with the different host fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The host rule of `withGitCredentials` for pushes and ticket fetches. The files of the Navigator copy-back that block a fast-forward after a team commits its own .agent folder. A second chat that reads the files while an update moves them. The Navigator bootstrap.

---

### LEG C3 — repo: qf-studio/pilot — title: fix(chat): a slow merge of the project clone is never stopped halfway — no kill at the limit, a restart waits for it, and no login prompt on the daemon terminal

probe: present qf-studio/pilot func[[:space:]]fastForwardClone\(
probe: present qf-studio/pilot chatCloneMergeTimeout[[:space:]]*=
probe: present qf-studio/pilot gitNoPromptEnv[[:space:]]*=
probe: present qf-studio/pilot func[[:space:]]beginRunInFlight\(
probe: absent  qf-studio/pilot chatCloneMergeWarnAfte[r][[:space:]]*=

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-697. Since the pull request for issue 7213, `fastForwardClone` in `internal/executor/runner_git.go` runs `git merge --ff-only` in the project clone with an own limit of 5 minutes, for a chat turn (`refreshCloneForChat`) and for `syncMainBranch`. The review found three faults:

A. At the limit git gets SIGTERM. It removes index.lock, but the files that it already wrote stay, and HEAD stays at the old commit. Reproduced with git: `git status` then shows changed, deleted and untracked files, and each later fast-forward fails with "Your local changes to the following files would be overwritten by merge". The clone stays broken until a person cleans it.
B. The merge can go on after its chat turn has ended, but only the turn is counted by `beginRunInFlight` (`internal/executor/runs_in_flight.go`). The self-upgrade waits for that counter, so it can restart the daemon during the merge, with the same result as A.
C. The fetch of the chat update and the fetch of `syncMainBranch` set GIT_TERMINAL_PROMPT=0 only for an origin that is no GitHub host. For a GitHub host `withGitCredentials` sets it only when it has a token. With no token provider, or when the token could not be made, git can ask for a login on the terminal of the daemon, for up to 5 minutes, with the lock of the clone held.

## Scope

1. (A) No code stops a merge that has started: no context, no limit and no signal ends the git process. Remove the SIGTERM and the time limit from `fastForwardClone`. Do not add a clean-up of the files: no reset, checkout, clean or restore in the clone, because it can hold the work of a person.
2. (A) Replace chatCloneMergeTimeout with a constant chatCloneMergeWarnAfter of 5 minutes, a value that a test can set. When a merge still runs after it, write one Warn line with the path of the clone that says that the merge still runs. The merge goes on.
3. (A) For the chat update: the lock of the clone is held until the git process has ended, as today. While a merge runs longer than chatCloneMergeWarnAfter, a new chat turn does not wait the 15 seconds for the lock: it writes the Warn line that an earlier update still runs and goes on at once with the clone as it is.
4. (A) For `syncMainBranch`: it waits for the merge at most chatCloneMergeWarnAfter and then returns nil after its Warn line, so that a ticket run never hangs on it. The merge goes on in the background. The cancelled context of the run ends the wait in the same way, and not the merge.
5. (A) Keep the WaitDelay of 10 seconds for a child that holds the output pipe after git itself has ended (exec.ErrWaitDelay counts as a good end, as today). WaitDelay also starts when the process has ended, so it needs no context. When git itself waits for a child, the merge runs on; items 2 to 4 cover it.
6. (B) `fastForwardClone` counts the merge: it calls `beginRunInFlight` before git starts, and ends it when the git process has ended, for both callers. The fetch is not counted: a stopped fetch leaves the files of the clone as they are. Update the comments of the counter in `internal/executor/runs_in_flight.go` and in `cmd/pilot/upgrade.go` that list what counts. The max wait time of the upgrade stays as it is.
7. (C) The chat fetch and the fetch of `syncMainBranch` always have GIT_TERMINAL_PROMPT=0 in their environment: for each host, with a token, without a provider, and after a failed token. Use `appendGitEnv` after `withGitCredentials`. Do not change `withGitCredentials`, and do not change the fetch for a ticket worktree.
8. Update the comments that describe the limit of the merge and the SIGTERM.

## Tests

Use the fixtures of `internal/executor/chat_clone_test.go`, with no GIT_DIR, GIT_WORK_TREE and GIT_INDEX_FILE in the environment of each git command. Each test waits for the end of its background merge before its folders are removed.

- A: a smudge filter holds the merge longer than chatCloneMergeWarnAfter (set short): one Warn line says that the merge still runs, the merge ends well, the clone is at the new commit, `git status` is empty, and there is no index.lock.
- A: during that merge a second chat turn returns at once, much earlier than the limit of its wait, with the Warn line that an earlier update still runs.
- A: `syncMainBranch` with the same filter returns after chatCloneMergeWarnAfter with nil, and the merge ends well later. The same test with a cancelled context: it returns at once, and the merge ends well later.
- B: `RunsInFlight` is one higher than before while the merge runs after its chat turn has returned, and it is back at the old value after the merge. The same for `syncMainBranch`.
- C: the environment of the two fetches holds GIT_TERMINAL_PROMPT=0 for a GitHub host with no provider, for a GitHub host with a provider that fails, and for a different host. A wrapper of the upload-pack program can write its environment to a file.
- The case "git waits for the child" of TestChatClone_ChildOfTheMergeKeepsNoLock asserts the old limit: change it to the new rule. The other tests of issue 7213 pass with no change of what they assert.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'ChatTurn|ChatClone|SyncMain|GitCredentials|RunsInFlight'` passes; paste the output into the PR body.
- [ ] Stop the merge with SIGTERM at chatCloneMergeWarnAfter -> the test with the slow merge fails
- [ ] Let a chat turn wait its full time during an overdue merge -> the test with the second chat turn fails
- [ ] Remove beginRunInFlight from fastForwardClone -> the test of the counter fails
- [ ] Remove GIT_TERMINAL_PROMPT=0 for a GitHub host with no provider -> the test of the environment fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

Two projects of the config that share one repository. A git alias (insteadOf) as the origin URL. The rule of `isGitHubHost`. A login prompt of ssh. A restart of the daemon by a person or by the operating system during a merge. The repair of a clone that is already broken.

---

### LEG C4 — repo: qf-studio/pilot — title: fix(chat): a slow merge of the project clone gets 30 minutes and the self-upgrade waits for it — a new limit, a count that the upgrade reads, and no login prompt in the merge

probe: present qf-studio/pilot func[[:space:]]fastForwardClone\(
probe: present qf-studio/pilot chatCloneMergeTimeout[[:space:]]*=[[:space:]]*5
probe: present qf-studio/pilot func[[:space:]]newUpgradeTaskChecker\(
probe: present qf-studio/pilot gitNoPromptEnv[[:space:]]*=
probe: absent  qf-studio/pilot func[[:space:]]CloneMergesInFlight\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-697. `fastForwardClone` in `internal/executor/runner_git.go` runs `git merge --ff-only` in the project clone, for a chat turn (`refreshCloneForChat`) and for `syncMainBranch`. Three rare faults are left after the pull requests 7215 and 7220:

A. The merge gets SIGTERM after 5 minutes. Git then removes index.lock, but the files that it already wrote stay and HEAD stays at the old commit, so each later fast-forward fails until a person cleans the clone. A large repository or a slow smudge filter (git-lfs) can need more than 5 minutes.
B. The merge can go on after its chat turn. Pull request 7220 counts such an update in `RunsInFlight`, but the self-upgrade does not read that count: it waits for the ids of the checker that `newUpgradeTaskChecker` in `cmd/pilot/main.go` builds. So an upgrade can restart the daemon during the merge, with the same result as A.
C. The checkout of a merge can contact the remote (git-lfs, a partial clone). The merge command has no GIT_TERMINAL_PROMPT=0, so git can ask for a login on the terminal of the daemon.

The closed pull request 7219 removed the limit of the merge. That was wrong: a merge that hangs then held the upgrade and the lock of the clone with no end. Keep a limit.

## Scope

1. (A) Change chatCloneMergeTimeout from 5 to 30 minutes. The stop at the limit stays as it is today: SIGTERM, then SIGKILL after the wait delay, also on the agent route. Do not remove the limit, and do not add a clean-up of the files in the clone.
2. (A) When the limit ends a merge, the error that the callers log at Warn says that the clone can hold half-written files and that a person must clean it. The Warn line of each caller already has the path of the clone.
3. (B) Add a count of the merges that run now: an exported function CloneMergesInFlight in `internal/executor/runs_in_flight.go`. `fastForwardClone` adds one before git starts and takes it off when the git command has returned, for both callers. `RunsInFlight` and its callers do not change.
4. (B) Add a wrapper of the upgrade checker in `cmd/pilot/upgrade.go`, in the shape of bootstrapAwareTaskChecker: the inner checker first, then the merges, one time limit for both waits, an error that wraps executor.ErrDrainTimeout at the end of the limit. While a merge runs, its list of ids holds one more id, clone-merge. `newUpgradeTaskChecker` puts it around each choice, also with no store. The limit of item 1 bounds this wait: a merge that hangs holds the upgrade for 30 minutes and the wait delay at most.
5. (C) The merge command gets GIT_TERMINAL_PROMPT=0 with `appendGitEnv`, for both callers.
6. No change of these rules: a cancelled run waits for the end of its merge; `syncMainBranch` returns only after the merge has ended; a chat turn waits 15 seconds at most.
7. Update the comments that name 5 minutes or list what the upgrade waits for.

## Tests

Use the fixtures of `internal/executor/chat_clone_test.go`, with no GIT_DIR, GIT_WORK_TREE and GIT_INDEX_FILE in the environment of each git command. No test waits longer than about 10 seconds.

- A: a merge that is ended by its limit (set short) gives an error with the text about the half-written files.
- A: a test pins the value of chatCloneMergeTimeout to 30 minutes.
- B: `CloneMergesInFlight` is 1 while a slow merge runs after its chat turn has returned, and 0 after the merge. The same for `syncMainBranch`, and for a merge that fails.
- B: in `cmd/pilot/upgrade_bootstrap_test.go`: the wrapper waits while a merge runs, returns when it ends, and returns ErrDrainTimeout at its time limit; its ids hold clone-merge only while a merge runs; `newUpgradeTaskChecker` returns the wrapper with and with no store.
- C: a smudge filter writes its environment to a file: GIT_TERMINAL_PROMPT is 0, for both callers.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'ChatClone|SyncMain|RunsInFlight|CloneMerge'` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ -run 'TaskChecker|Upgrade'` passes; paste the output into the PR body.
- [ ] Remove the count from fastForwardClone -> the test of CloneMergesInFlight fails
- [ ] Return the inner checker from newUpgradeTaskChecker with no wrapper -> the test of the upgrade checker fails
- [ ] Remove GIT_TERMINAL_PROMPT=0 from the merge -> the test of the environment fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The repair of a clone that already has half-written files. A restart of the daemon by a person or by the operating system during a merge. Two projects of the config that share one repository. The rule of `isGitHubHost`. The fetch before the merge.

---

## Refs

- The report of the console session of 12-23 (the canary chat turn).

---

**Last Updated**: 2026-12-24

## Refs

- C1 → https://github.com/qf-studio/pilot/issues/7210
- C2 → https://github.com/qf-studio/pilot/issues/7213
- C3 → https://github.com/qf-studio/pilot/issues/7216
- C4 → https://github.com/qf-studio/pilot/issues/7222
