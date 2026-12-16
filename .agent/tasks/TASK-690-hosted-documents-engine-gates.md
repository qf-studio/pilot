# TASK-690: Hosted documents, engine gates — the Navigator files stay out of a customer pull request, the status answer counts the runs in progress, and the bootstrap works on a shallow clone

**Status**: 🚀 **N1, N2, S1, W1 DISPATCHED 12-16 15:19Z (`pilot` + `no-decompose`): the workspace ignores the Navigator folder → [pilot#7135](https://github.com/qf-studio/pilot/issues/7135); the lint amend stages the paths of the commit path → [pilot#7136](https://github.com/qf-studio/pilot/issues/7136); the status answer has the key `runs_in_progress` → [pilot#7137](https://github.com/qf-studio/pilot/issues/7137); the agent workspace works on a shallow clone → [pilot#7138](https://github.com/qf-studio/pilot/issues/7138). Founder word 12-16 for the three points and for the cost of the proof run of the automatic bootstrap. Nothing is held.** Before: 🚧 **12-16 15:05Z: planned with the founder's word for three points (the lint gap, the count in the status answer, the shallow clone). The research pass of 12-16 showed a second path for the first point (the agent's own commit), so it has two tickets. Four tickets are ready for dispatch.**
**Created**: 2026-12-16
**Assignee**: Pilot

---

## Context

**Problem**:
The console turns on Navigator documents for hosted projects: `navigator: true` in each project block and, with a second setting, `executor.navigator.bootstrap: auto` (console ticket for hosted documents, off by default). A bootstrap delivers on a host with `run_as_user` since v2.344.0 (TASK-549, TASK-581). Three engine faults stand between that proof and the turn-on. Each one is read in the code (research passes of 12-16); the third is reproduced on the founder box.

1. **Navigator files can enter a customer pull request.** In a task workspace the folder `.agent/` is present (copied from the clone or made by the scaffold) and is NOT tracked when the repository does not track it. Nothing tells git to ignore it. Two paths add it to a commit:
   - The main commit of a task is made by the agent session with its own git commands. No engine guard filters its paths; the hand-over packs the agent's commits as they are.
   - After a lint auto-fix that passes, `stageAndAmendCommit` (`internal/executor/lint.go`) runs `git add -A` and amends the commit. The selective add of `GitOperations.Commit` (the list `defaultExcludeDirs` in `internal/executor/git.go`) is not used there.
2. **A client with the read token cannot see each run in progress.** The queue route gives the store the project path of the daemon when the dashboard scope is `project` (the default), so the runs of other projects and the row of an automatic bootstrap (its project path is the workspace of the task) are hidden. The console must hold a config push (a push starts the daemon again) while a run is in progress.
3. **With `run_as_user`, a shallow project clone cannot get an agent workspace.** The bundle of a shallow repository does not carry the shallow boundary; the fetch in the new workspace walks to the absent parent and fails: `agent workspace: fetch from the bundle: ... did not send all necessary objects`. A ticket run fails the same way as the bootstrap command. The cost script `scripts/bench/bootstrap-cost.sh` clones with `--depth 1`.

**Goal**:
A customer repository that does not track `.agent/` gets no file of that folder in a pull request from Pilot. A client with the read token reads one number that says how many runs are in progress on the whole daemon. A project clone made with `git clone --depth 1` works with `run_as_user`.

---

## Known Pitfalls & Patterns

- **PITFALL** (ticket-rule-must-name-every-writer-and-every-entry-point): a rule for one writer leaves the others open. The first point has two writers (the agent, the lint amend), so the repair is at the git level of the workspace, where each writer passes.
- **PITFALL** (95%, process-guard-keyed-on-execution-path-is-per-task-under-worktree-isolation): the row of an automatic bootstrap has the workspace as its project path. The count of the status answer must not filter on a project path.
- **PITFALL** (98%, mem-177): a git fixture of a test must set `cmd.Dir` to a temporary directory; the pre-push hook exports `GIT_DIR`.
- **Research finding 12-16**: `GitOperations.Commit` reads `git status --porcelain -z` and cuts three characters from each entry. The second entry of a rename has no status prefix, so the cut gives a wrong path. `dirtyProjectPaths` in `internal/executor/review_hygiene.go` has the guard.

---

## Acceptance Criteria

- [ ] In a workspace of a repository that does not track `.agent/`, `git add -A` by any actor stages no path under `.agent/`.
- [ ] In a workspace of a repository that tracks `.agent/` (this repository), a new memory file is still staged and committed as before.
- [ ] The lint amend stages only the paths that the commit path stages.
- [ ] `GET /api/v1/status` has the key `runs_in_progress`, a whole number, with the read token, for each dashboard scope.
- [ ] `pilot navigator bootstrap` and a ticket run work on a clone made with `git clone --depth 1` on a host with `run_as_user`.

---

## Route

### Phase 1: The gates of the console turn-on
- [ ] 1. A workspace ignores the Navigator folder when the repository does not track it, so no `git add` of the agent or of the engine stages it. (#7135)
- [ ] 2. The lint amend stages the same paths as the commit path, and a rename entry gives no wrong path. (#7136)
- [ ] 3. The status answer has a count of the runs in progress of the whole daemon. (#7137)

### Phase 2: After the gates
- [ ] 4. The agent workspace works on a shallow project clone. (#7138)
- [ ] 5. Prove the automatic bootstrap on the founder box with one real ticket on a test project. (operator, needs 1, 2)
- [ ] 6. Tell the console session the first release of the steps 1, 2 and 3. (operator, needs 1, 2, 3)

### Waits for you
- [ ] The box proof of the pause (TASK-688) at the release of these tickets: your word.

---

## Implementation

### Phase 1: LEG N1, LEG N2, LEG S1
**Files**:
- `internal/executor/worktree.go`, `internal/executor/navigator_agent_copy.go`, `internal/executor/runner_git.go` - the places that put `.agent/` into a workspace (N1)
- `internal/executor/lint.go`, `internal/executor/git.go` - the amend and the commit path (N2)
- `internal/gateway/server.go`, `cmd/pilot/main.go`, `cmd/pilot/upgrade.go`, `cmd/pilot/commands.go`, `internal/mcpserver/tools.go` - the status answer and its mirrors (S1)

### Phase 2: LEG W1
**Files**:
- `internal/executor/agent_workspace.go` - the bundle and the fetch (W1)

---

## Out of Scope

- A filter of the agent's commits at the hand-over (a path filter on a pack). The git exclude of N1 covers `git add -A` and `git add .`; an agent that runs `git add -f .agent` is not covered.
- The other folders of `defaultExcludeDirs` in the agent's own commit (`.claude/`, `node_modules/`): N1 covers only `.agent/`.
- A budget key for the bootstrap session (TASK-581).
- The rule for `use_worktree: false` with a run limit above one: a known limit of TASK-689, no ticket by the founder's decision of 12-16.
- A field with task ids or project names in the status answer: a count gives nothing away that the scope rule protects.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Where to keep `.agent/` out | A prompt rule; a path filter at the hand-over; a line in `.git/info/exclude` of the workspace | `.git/info/exclude` | It is the one place that each writer passes (the agent, the lint amend, a later engine path). A prompt rule is not a guard. A filter of a pack rewrites commits. |
| When to write the exclude | Always; only when the base commit does not track `.agent/` | Only when not tracked | A repository that tracks `.agent/` (this one) commits new memory files; an exclude line would hide them. |
| Lint amend | Keep `git add -A` with N1 as the only guard; use the path list of `Commit` | The path list | One staging rule for the engine; it also covers `.claude/` and the other folders, which N1 does not. |
| Count source | The queue route with a scope switch; a count in the status answer | A count | The scope rule protects names and paths; a number needs no rule. The self-upgrade already has the right source (the running ids plus a live bootstrap row). |
| Shallow clone | Refuse with a clear text; write the shallow boundary into the workspace | Write the boundary | The founder chose "works". The research pass showed that the fetch passes with the base commit in the `shallow` file; `--update-shallow` and `--depth` from a bundle do not. The hand-over needs no history (it packs the commits after the base). |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/executor/ -run 'NavigatorGitExclude|EnsureNavigatorInWorktree|LintAmend|CommitScopedStaging|StageablePaths|CreateAgentWorkspace'
go test -race -count=1 ./internal/gateway/ ./cmd/pilot/ ./internal/mcpserver/ -run 'Status|RunsInProgress'
```

---

## Done

- [ ] Each ticket is merged after a session review.
- [ ] The release that holds the steps 1, 2 and 3 is named to the console session.
- [ ] Box proof: one real ticket on a test project with `navigator: true` and `bootstrap: auto`; its pull request has no path under `.agent/`, and the project clone has the filled README.
- [ ] Box proof: `curl` of the status route with the read token shows `runs_in_progress` above 0 while a ticket runs.

---

## Legs

### LEG N1 — repo: qf-studio/pilot — title: fix(executor): a workspace ignores the Navigator folder when the repository does not track it — no git add of the agent or of the engine stages .agent files into a pull request

probe: present qf-studio/pilot func[[:space:]]EnsureNavigatorInWorktree\(
probe: present qf-studio/pilot func[[:space:]]copyNavigatorToAgentWorkspace\(
probe: present qf-studio/pilot func[[:space:]]\(r[[:space:]]\*Runner\)[[:space:]]maybeInitNavigator\(
probe: absent  qf-studio/pilot func[[:space:]]ensureNavigatorGitExclud[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-690. A task runs in a workspace: a git worktree of the project clone, or with `claude_code.run_as_user` an agent workspace (its own repository, made from a bundle). Pilot puts the Navigator folder (the folder with the name .agent at the root of a repository) into that workspace: `EnsureNavigatorInWorktree` in `internal/executor/worktree.go` copies it from the clone (`CopyNavigatorToWorktree`, or `copyNavigatorToAgentWorkspace` in `internal/executor/navigator_agent_copy.go` for an agent workspace), and `maybeInitNavigator` in `internal/executor/runner_git.go` makes the scaffold when it is absent.

When the repository does not track that folder, each of its files is an untracked file in the workspace. The scaffold writes a `.gitignore` inside the folder that ignores only the context markers folder and `*.log`. No code writes the info/exclude file of the git directory. So `git add -A` or `git add .` stages the whole folder. The agent session makes the main commit of a task with its own git commands, and the hand-over (`internal/executor/handover.go`) packs its commits as they are. The pull request of a customer then holds Navigator files that the customer never asked for.

A repository that tracks the folder (this repository) is different: the agent commits new memory files on purpose, and that must go on.

## Scope

1. A new helper `ensureNavigatorGitExclude(ctx context.Context, workspacePath string) error` in `internal/executor`. It does nothing when the commit `HEAD` of the workspace has an entry for the Navigator folder (`git ls-tree --name-only HEAD` on that folder gives output). Else it makes sure that the file info/exclude of the git directory of the workspace has one line that ignores the folder at the root of the workspace (the folder name with a slash before it and a slash after it). It adds the line one time (no second line on a second call) and keeps each other line of the file.
2. Find the right info/exclude with git, not with a fixed path: `git rev-parse --git-path info/exclude` in the workspace. For a worktree this is the file of the common git directory, which the project clone shares; that is correct (the folder is untracked there too). Create the `info` directory when it is absent.
3. With `run_as_user` the files of an agent workspace belong to the agent user. Read how `internal/executor/navigator_agent_copy.go` and `internal/executor/agent_workspace.go` write there (`agentFileRoute`, the commands that run as the agent user) and write the exclude line by the same route. The daemon user must not write into the git directory of an agent workspace by a direct file call when the route says "agent".
4. Call the helper at each place that puts the folder into a workspace, after the copy or the scaffold: `EnsureNavigatorInWorktree` (both branches), and `maybeInitNavigator`. Search for each other caller of `CopyNavigatorToWorktree`, `copyNavigatorToAgentWorkspace` and the scaffold (`NavigatorInitializer`, `ensureNavigatorScaffold` in `internal/executor/navigator_bootstrap.go`) and name each one in the pull request body with "covered" or the reason why it needs no call. The bootstrap command on a project clone (not a workspace) needs the same line, so its scaffold step calls the helper too.
5. An error of the helper must not fail the task: write one Warn line with the workspace path and the error, and go on.
6. Tests, table-driven, each with a temporary repository (`cmd.Dir` set, no command in the real repository):
   - `TestEnsureNavigatorGitExclude`: a repository with no tracked Navigator folder gets the line; a second call adds no second line; a file with other lines keeps them; a repository that tracks the folder gets no line.
   - In a repository with no tracked folder, after the helper: make files under the folder and one file outside, run `git add -A`, and assert that the index has only the file outside.
   - In a repository that tracks the folder: a new file under knowledge, memories of the folder IS staged by `git add -A`.
   - A worktree case: the helper called with a worktree path writes the file that `git rev-parse --git-path info/exclude` names, and `git status --porcelain` in the worktree lists no path of the folder.
   - `EnsureNavigatorInWorktree` on a repository with no tracked folder leaves `git status --porcelain` of the worktree with no path of the folder.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'NavigatorGitExclude|EnsureNavigatorInWorktree|MaybeInitNavigator|CopyNavigator'` passes; paste the output into the PR body.
- [ ] Remove the call of the helper from EnsureNavigatorInWorktree -> its test of the worktree status fails
- [ ] Remove the tracked-folder check from the helper -> the case "a repository that tracks the folder" fails
- [ ] Write the line without the one-time check -> the case "a second call adds no second line" fails
- [ ] The PR body lists each caller that puts the folder into a workspace, with "covered" or a reason.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The lint amend and the commit path (a second issue of TASK-690). A filter of the agent's commits at the hand-over. The folders `.claude/`, the node modules folder and the others of the default exclude list. A change of the scaffold's own ignore file. The prompt of the agent.

### LEG N2 — repo: qf-studio/pilot — title: fix(executor): the lint amend stages the same paths as the commit path — no git add -A after a lint auto-fix, and a rename entry gives no wrong path

probe: present qf-studio/pilot func[[:space:]]\(g[[:space:]]\*GitOperations\)[[:space:]]stageAndAmendCommit\(
probe: present qf-studio/pilot func[[:space:]]isExcluded\(
probe: present qf-studio/pilot func[[:space:]]\(g[[:space:]]\*GitOperations\)[[:space:]]dirtyProjectPaths\(
probe: absent  qf-studio/pilot func[[:space:]]\(g[[:space:]]\*GitOperations\)[[:space:]]stageablePath[s]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-690. `GitOperations.Commit` in `internal/executor/git.go` stages with a rule: it reads `git status --porcelain -z`, drops each path for which `isExcluded` is true (the folders of `defaultExcludeDirs`, for example the Navigator folder with the name .agent, the Claude folder and the node modules folder, and the names of `defaultExcludeGlobs`), and runs `git add --` with the rest.

`stageAndAmendCommit` in `internal/executor/lint.go` does not use that rule. After a lint auto-fix that passes its check (`autoFixLint`, called from the lint step before the push), it runs `git add -A`, takes the hook settings file out of the index (`unstageHookSettings`) and amends the last commit. Each untracked file of the workspace enters the commit of the pull request, also the files of the excluded folders.

A second fault is in the loop of `Commit`: in `-z` output a rename is two entries, and the second one (the old path) has no status prefix. The loop cuts three characters from each entry, so the old path loses its first three characters and the wrong text goes to `git add`. `dirtyProjectPaths` in `internal/executor/review_hygiene.go` has the guard for this (`len(entry) < 4 || entry[2] != ' '`).

## Scope

1. `internal/executor/git.go`: a new method `(g *GitOperations) stageablePaths(ctx context.Context) ([]string, error)`. It holds the loop of `Commit`: the status read, the cut of the prefix, the `isExcluded` filter. It skips an entry that has no status prefix (the guard of `dirtyProjectPaths`), so the old path of a rename is not in the list.
2. `Commit` uses the method. Its behaviour stays: `ErrNoStageableChanges` for an empty list, `git add --` with the list, `unstageHookSettings`, the commit.
3. `internal/executor/lint.go`, `stageAndAmendCommit`: use the method in place of `git add -A`. With an empty list, stage nothing and do not amend; return nil (the lint fix changed only excluded paths). Else run `git add --` with the list, keep `unstageHookSettings`, then amend as today.
4. A deleted tracked file that is not excluded must still be staged by `git add --` with its path; write a test for it.
5. Read `dirtyProjectPaths`: when it can use the new method with no change of its result, use it; when not, leave it and say why in the pull request body.
6. Search the non-test code under `internal/` and `cmd/` for each other stage of all files (`"add", "-A"`, `"add", "."`, `"add", "--all"`, `"commit", "-a"`, a stash with untracked files) and list the result in the pull request body. The research pass of 12-16 found only the one in `stageAndAmendCommit`; change no other place without a finding.
7. Tests, table-driven, on a temporary repository (`initTestRepo`, `lintWorkspace` in `internal/executor/lint_agent_test.go`):
   - `TestLintAmendStagesOnlyStageablePaths`: one commit; then an untracked file in the Navigator folder, one in the Claude folder, one untracked lock file (a name that ends with .lock), and one changed tracked Go file; `stageAndAmendCommit`; the files of `HEAD` (`git show --name-only`) hold the Go file and none of the three.
   - The same with only excluded changes: `HEAD` keeps its commit id.
   - `TestStageablePaths`: a rename of a tracked file gives the new path one time and no cut text; a deleted tracked file is in the list; an excluded path is not.
   - `TestCommitScopedStaging` in `internal/executor/git_test.go` gets a rename case.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'LintAmend|StageablePaths|CommitScopedStaging|IsExcluded|AutoFixLint'` passes; paste the output into the PR body.
- [ ] Put git add -A back into stageAndAmendCommit -> TestLintAmendStagesOnlyStageablePaths fails
- [ ] Remove the prefix guard from stageablePaths -> the rename case of TestStageablePaths fails
- [ ] The PR body lists the search result of point 6.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The git exclude of a workspace (a second issue of TASK-690). The agent's own commits. A change of the lists `defaultExcludeDirs` and `defaultExcludeGlobs`. A way to lift the exclude for one task. The lint commands.

### LEG S1 — repo: qf-studio/pilot — title: feat(gateway): the status answer counts the runs in progress of the whole daemon — the key runs_in_progress with the read token, with no scope rule, and a live bootstrap run counts

probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]SetUpgradeStatusSource\(
probe: present qf-studio/pilot func[[:space:]]newUpgradeTaskChecker\(
probe: present qf-studio/pilot func[[:space:]]printStatusDaemonLines\(
probe: absent  qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]SetRunsInProgressSourc[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-690. A hosted console pushes a config to a daemon, and the push starts the daemon again. It must not push while a run is in progress. It has only the read token. The queue route (`handleDashboardQueue` in `internal/gateway/dashboard.go`) filters on the project path of the daemon when the dashboard scope is `project` (the default), so it hides the runs of other projects, and the row of an automatic bootstrap (its project path is the workspace of the task).

The self-upgrade already has the right source. `newUpgradeTaskChecker` in `cmd/pilot/main.go` builds a checker whose `GetRunningTaskIDs` gives the ids of the runs in the workers of the dispatcher plus the ids of live bootstrap rows (`bootstrapAwareTaskChecker` in `cmd/pilot/upgrade.go`: a row with the status running, a bootstrap task id, younger than the session limit plus 2 minutes).

The status route (`handleStatus` in `internal/gateway/server.go`) takes its optional parts from sources that `cmd/pilot/main.go` sets: `SetAdmissionStatusSource`, `SetUpgradeStatusSource`.

## Scope

1. `internal/gateway/server.go`: a new interface `RunsInProgressSource` with one method `RunsInProgress() int`, a field on `Server`, and the setter `SetRunsInProgressSource`. Read it in `handleStatus` under the same read lock as the other sources.
2. The status body gets the top-level key `runs_in_progress`, a whole number, in each answer: the value of the source, or 0 when no source is set. No task id, no project path and no title is added. The key has no scope rule and needs only the read token, as the route does today.
3. `cmd/pilot`: an adapter that counts the ids of the same checker value that the self-upgrade uses (`newUpgradeTaskChecker`); count each id one time. Set the source at each place that sets the other status sources (the gateway mode and the polling mode of `cmd/pilot/main.go`), before `MarkReady`. When the checker is nil the adapter gives 0.
4. `cmd/pilot/commands.go`: the struct `admissionStatusBody` gets the field; `printStatusDaemonLines` prints one line "Runs in progress: N". An answer of an older daemon has no key: print no line then (use a pointer or a presence check, not the value 0).
5. Texts that mirror the body: the description of `pilot_status` in `internal/mcpserver/tools.go` names the count and says that it is a lower limit after a read error of the store and not final while `starting` is true; the row of `pilot_status` in `docs/content/features/mcp-server.mdx`; the status row in `.agent/system/FEATURE-MATRIX.md`.
6. Tests, table-driven:
   - `internal/gateway/server_test.go`: no source gives the key with 0; a source with 2 gives 2; the key is in the answer while `starting` is true; the answer with the dashboard scope `project` has the same value.
   - `cmd/pilot`: the adapter with a fake checker (no ids, two ids, one id two times, a nil checker).
   - `cmd/pilot/status_admission_test.go`: the line is printed for a body with the key and not for a body without it.
   - `internal/mcpserver`: the tool gives the key to the caller.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ ./cmd/pilot/ ./internal/mcpserver/ -run 'Status|RunsInProgress'` passes; paste the output into the PR body.
- [ ] Remove the key from the body when no source is set -> the case "no source gives the key with 0" fails
- [ ] Count the ids without the one-time rule -> the case "one id two times" fails
- [ ] Print the line for a body without the key -> the case of the status command test fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A change of the queue route or of the dashboard scope. A list of ids or projects in the status answer. A hold of a config push in the daemon. A change of the self-upgrade or of the checker. Queued rows: the count is the runs in progress, not the queue.

### LEG W1 — repo: qf-studio/pilot — title: fix(executor): the agent workspace works on a shallow project clone — the workspace gets the shallow boundary before the fetch from the bundle

probe: present qf-studio/pilot func[[:space:]]\(m[[:space:]]\*WorktreeManager\)[[:space:]]createAgentWorkspace\(
probe: present qf-studio/pilot func[[:space:]]TestCreateAgentWorkspaceBaseForms\(
probe: absent  qf-studio/pilot func[[:space:]]TestCreateAgentWorkspaceShallowSourc[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-690. With `claude_code.run_as_user` set, a run gets an agent workspace (`createAgentWorkspace` in `internal/executor/agent_workspace.go`). The daemon makes a bundle of the base commit (`git bundle create` on a temporary ref), stores it as the agent user, and the workspace is made by the steps `git init`, "fetch from the bundle" (`git fetch -q --no-tags` with the bundle path and the temporary ref), the checkout of the task branch and an `update-ref` for the base.

When the project clone is shallow (`git clone --depth 1`), the bundle holds the base commit, and that commit names a parent that the clone does not have. The new workspace is not shallow, so the fetch walks to the parent and fails. Reproduced on a host with `run_as_user` on v2.344.0:

```
agent workspace: fetch from the bundle: exit status 1: error: Could not read bc916999dc0011f5caf1f0d40e898ea9f839f4ea
fatal: Failed to traverse parents of commit 41dac167fdad5e3fd81d66cafba0951dc6823a30
error: <workspace>.bundle did not send all necessary objects
```

The same call serves a ticket run, the bootstrap command (`internal/executor/navigator_bootstrap.go`) and the agent probe. A research pass of 12-16 tried three forms in a scratch directory with git 2.52: `git fetch --update-shallow` and `git fetch --depth=1` from the bundle fail with the same text; with the base commit id written into the file `shallow` of the git directory of the workspace before the fetch, the fetch passes. That pass did not run a checkout or the later steps.

## Scope

1. `internal/executor/agent_workspace.go`: before the bundle step, read whether the repository of the daemon is shallow (`git rev-parse --is-shallow-repository`).
2. When it is shallow: read the shallow boundary of that repository (the commit ids of its `shallow` file; find the file with `git rev-parse --git-path shallow`) and write those ids, one for each line, into the `shallow` file of the git directory of the new workspace, after the step `git init` and before the step "fetch from the bundle". The file belongs to the agent user: write it by the same route as the other files of the workspace in this function (a command as the agent user), not by a direct file call of the daemon user.
3. When the repository is not shallow, the steps and their order are those of today, with no added command in the workspace.
4. After the fetch in the shallow case, the next steps must pass with no change: the checkout of the task branch, the `update-ref` of the base, the origin remote, and the checks of the workspace (`verifyAgentWorkspace`, `finishAgentWorkspace`, the hand-over in `internal/executor/handover.go`, which packs the commits after the base). Run them in the test of point 6. When one of them cannot work on a shallow workspace, stop: write the function, the line and the error in the pull request body, and make the function return an error with the text "the project clone is shallow: run git fetch --unshallow in the project clone" before the bundle step; then the test of point 6 asserts that text.
5. The error text of the fetch step stays for each other failure.
6. Tests in `internal/executor/agent_workspace_test.go`, with the set-up of `TestCreateAgentWorkspaceBaseForms` (`agentWorkspaceEnv`): `TestCreateAgentWorkspaceShallowSource` builds a remote with three commits, makes the repository of the daemon with `git clone --depth 1` and a file address, and asserts: the workspace is made; its `HEAD` is the base commit; `git status` in it is clean; one new commit in the workspace reaches the repository of the daemon through the hand-over that the other tests of this file use. A second case with a full clone asserts that the workspace has no `shallow` file.
7. `scripts/bench/bootstrap-cost.sh`: no change. Say in the pull request body that its `--depth 1` clone works after this change.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'CreateAgentWorkspace|AgentWorkspace|HandOver'` passes; paste the output into the PR body.
- [ ] Remove the write of the shallow file -> TestCreateAgentWorkspaceShallowSource fails with the fetch error
- [ ] Write the shallow file for a full clone too -> the case "a full clone has no shallow file" fails
- [ ] The PR body says which form of point 4 is in the change: the workspace works, or the clear error.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A change of the bundle transport. A deeper fetch from the remote of the project (`git fetch --unshallow` by the daemon). The worktree path with no `run_as_user`. The cost script. The Navigator copy into the workspace.

---

## Refs

- Research passes of 12-16 (three for the console questions and the tickets); the console ticket for hosted documents (off by default)
- TASK-549 (the bootstrap), TASK-581 (its cost: 0.14 and 0.17 USD for one session on v2.344.0), TASK-689 (the known limit of `use_worktree: false`)

---

**Last Updated**: 2026-12-16

## Refs

- N1 → https://github.com/qf-studio/pilot/issues/7135
- N2 → https://github.com/qf-studio/pilot/issues/7136
- S1 → https://github.com/qf-studio/pilot/issues/7137
- W1 → https://github.com/qf-studio/pilot/issues/7138
