# TASK-690: Hosted documents, engine gates — the Navigator files stay out of a customer pull request, the status answer counts the runs in progress, and the bootstrap works on a shallow clone

**Status**: ✅ **COMPLETE 12-22 08:20Z, archived: the goal is reached on 12-18: the clean proof passed on the canary, and Navigator documents are on for hosted boxes.** Before: ✅ **12-18 09:13Z: THE GOAL IS REACHED. The clean proof passed on the canary, and Navigator documents are on for hosted boxes.** Report of the console session (12-18), checked on GitHub by this session: the console change (pilot-console PR #641) merged 12-18 08:39Z; the founder removed the `.gitignore` of the canary repository first (pilot-ship-test-go PR #61), so that repository has NO ignore rule for the folder; the first ticket after the turn-on (pilot-ship-test-go#62) gave pull request #63, merged 09:09:44Z, with two files (`counter/counter.go`, `counter/counter_test.go`) and no Navigator file; the top level of the repository has no `.gitignore` and no Navigator folder. From the report only, not checked here: the founder read the Docs page of the canary ("Docs work, search on docs too"); the bootstrap execution id and its cost on the canary are not read. A second proof run on the founder box is not necessary. Open: archive this task with nav-task. Before: 🟡 **12-17 09:52Z: the proof run is complete: the BOOTSTRAP part passes, the EXCLUDE part is NOT proved on a real run. Waits for the founder: a second run on a repository with no ignore rule for the folder (recommendation: yes; one private scratch repository, one config change with a restart, about 0.30 USD).** The run (the box, through MCP and SSM): project `studio-sdk`, task GH-200 = execution `03d113c0-ae1e-49be-bce1-1c2be3c541a9`, completed, 09:48:47Z to 09:51:29Z; the bootstrap inside it = execution `9c0fe43d-5fc6-4a5b-ba9d-c4e5de3f60e8`, completed, log line "Navigator bootstrap finished ... files_written=11 no_effect_writes=0 partial=false cost_usd=0.1575407"; copy-back "files_merged=20 readme=.agent/DEVELOPMENT-README.md"; the project clone has the README (3317 bytes, 0 placeholder phrases); the pull request studio-sdk#201 changes only `README.md` (+2 -2), merged 09:54Z. LIMIT: `studio-sdk` has its own `.gitignore` line `.agent/`, so the ignore rule of the repository kept the folder out, not the engine exclude (#7135, #7156, #7163); the session chose the project by "the base branch does not track the folder" and did not check `.gitignore`. No other project of the box has an untracked folder. The console session has the result and the limit (12-17 09:52Z); pilot-console PR #641 stays a draft. The lint gate of `studio-sdk` (not required) failed in that run; the cause is older than the run. `navigator: true` stays set for `studio-sdk` in the box config. Before: 🚧 **12-17 09:48Z: the proof run of the automatic bootstrap is started: `navigator: true` for the project `studio-sdk` in the box config (09:44Z, founder's word of 12-17; backup `config.yaml.bak-20261217-before-studio-sdk-navigator`), active since the hot restart of 09:45:44Z; the proof ticket is [studio-sdk#200](https://github.com/qf-studio/studio-sdk/issues/200) (a one-line README change). `studio-sdk` is the only project of the box whose repository does not track the Navigator folder.** #7163 merged (PR 7165, 01:04Z) after a light session review, no blocking fault; mutation checks not run, the test changes not read. Known limits of PR 7165: a project in a subdirectory keeps the Navigator folder of the last task in a pooled worktree; a failed read of the base ref in `preparePooledWorktree` writes no log line; the Warn text says "not excluded" also when the removal failed. Release v2.345.1 (tag on `b0003f6d2`, published 09:14Z, founder's word of 12-17) holds #7157 and #7163; the box runs it since 09:45:44Z. Box proof of the operator pause (TASK-688): PASS: paused 08:46Z with an empty queue, at 09:41Z (26 minutes after the publish) the status had the owner `operator`, version 2.345.0, upgrade state `available`, and the log line "self-upgrade waits: an operator pause of admission is in force"; resumed 09:41Z, the upgrade started at the next version check (09:45:38Z). The random test failure of the gate is now TASK-692. Before: 🚀 **N4 DISPATCHED 12-17 00:20Z → [pilot#7163](https://github.com/qf-studio/pilot/issues/7163) (`pilot` + `no-decompose`): the exclude is safe with plain worktrees (approved by the founder on 12-16 for after #7156). Nothing is held.** Since the last line: #7155 merged (PR 7159, 12-16 21:56Z) and #7156 merged (PR 7160, 12-16 22:44Z), each after a light session review (the founder's word of 12-16: "go, light review"), no blocking fault; the mutation checks of both were not run. Known limits: the amend finds a move by content likeness, so a moved file that the task rewrites by more than half is a deletion plus a new path that is taken out; `navigatorTrackedOnBaseBranch` answers "not tracked" with no error when no ref resolves because of a git error; the automatic bootstrap of a task asks with the workspace path and no base branch. Release v2.345.0 (tag on `9a55df76f`, published 12-17 00:19Z, the founder's word of 12-16) is the first release with #7135, #7147, #7148, #7155 and #7156; the console session has its line. The first tag push failed in the pre-push gate of the laptop on `TestMemoryGraphBudgetCountsOnlyFailedReads/good_reads_cost_nothing` (1 of 1000 reads as the agent user gave "file does not exist"); the second push passed. Alone the test fails at random on the laptop (0 of 9 runs before #7141, 6 of 36 from #7141 to #7160, CI on Linux green); no cause found, no ticket (it waits for the founder's word). Before: 🚀 **L3 and N5 DISPATCHED 12-16 21:18Z (`pilot` + `no-decompose`), each with the founder's word of 12-16: the lint amend keeps both sides of a move → [pilot#7155](https://github.com/qf-studio/pilot/issues/7155); the exclude decides from the base branch of the task → [pilot#7156](https://github.com/qf-studio/pilot/issues/7156), which replaces #7143. Since the last line: #7138 merged (PR 7150, 17:38Z, reviewed before the merge, no blocking fault; known limits: a hand-made empty shallow file of a full clone stops the workspace, and a failed probe shows no git text). #7148 merged (PR 7154, 20:31Z) with NO session review before the merge: the draft watch of the session had ended; the review after the merge found no blocking fault (three small points: the number can be too low by one when a chat turn and a ticket before its Execute call run at the same moment, never 0; two weak tests). #7147 merged (PR 7153, 21:17Z, reviewed as a draft): it repairs the two regressions of PR 7146; verified points that are the behaviour of before 12-16 and stay as KNOWN LIMITS: the amend stages a change or a deletion of a tracked file of an excluded folder after the memory guards ran; an error between the stage and the amend leaves the index staged; `git add -A` reads each untracked file of the excluded folders; its one new fault (a move inside an excluded folder becomes a deletion) is #7155. #7143: the draft PR 7152 was CLOSED with no merge by the founder's decision; its check read the default branch of the remote, not the base branch of the task. Admission was paused by the operator 17:15Z to 18:43Z (founder word); no release was published in that time, so it is no proof of the hold of TASK-688. Review rule from now (founder 12-16): the session reads the review of Pilot first and does its own review only for product code that a console gate or a release depends on; such a pull request is held as a draft. Finding: the pre-PR review of Pilot has no repository on a host with run_as_user → [TASK-691](TASK-691-pre-pr-review-reads-the-repository-with-run-as-user.md). In the queue: #7155, #7156. Held: the block LEG N4 behind #7156.** Before: 🚀 **L2 and S3 DISPATCHED 12-16 17:02Z (`pilot` + `no-decompose`), each with the founder's word of 12-16: the lint amend stages each change and takes only the new files of the excluded folders out of the index → [pilot#7147](https://github.com/qf-studio/pilot/issues/7147); the count is the runs that the daemon process has in flight → [pilot#7148](https://github.com/qf-studio/pilot/issues/7148). Merged since the last line: #7142 (PR 7145, 17:00Z) and #7136 (PR 7146, 16:57Z). PR 7146 was merged by the AUTOPILOT while the verification pass of its review still ran; the founder had chosen to close it, and that was no longer possible, so #7147 is a repair on main. Verified regressions of PR 7146 on main until #7147 merges: a staged deletion (`git rm`) makes the lint amend fail; a lint fix in a tracked file under the build, dist or coverage folder is left out of the commit while the result says fixed; the origin path of a rename with a space as its third character is cut. Do NOT release before #7147 is merged. Verified faults of PR 7145 (the count from the store rows): a web chat turn, a chat question, research or plan run and a task of a canary project count as 0; a row of a dead process can hold the count until the next start; repair #7148. In the queue: #7143, #7138, #7147, #7148. Held: the block LEG N4 behind #7143.** Before: 🚀 **S2 and N3 DISPATCHED 12-16 16:20Z and 16:20Z (`pilot` + `no-decompose`), with the founder's word of 12-16 for three repair tickets: the count reads the running rows of the store → [pilot#7142](https://github.com/qf-studio/pilot/issues/7142); the exclude decides from the base branch of the project → [pilot#7143](https://github.com/qf-studio/pilot/issues/7143). HELD: the third repair (the exclude with plain worktrees, the block LEG N4): it changes the same file and needs the function of pilot#7143 on main. Merged: #7137 (PR 7140, 16:01Z) and #7135 (PR 7141). Each had a session review (level high) and one research pass. Verified faults of PR 7140: the count is 0 for a Telegram, Slack or chat task on a daemon with no dashboard; two runs with one task id count as one; a status read with the dashboard can set a monitor entry to failed; the fault came from the ticket text of this session. Verified faults of PR 7141: a second run on a branch that already has Navigator files gets no line; the bootstrap workspace has no call; no test of the whole path in an agent workspace; with plain worktrees the line is never removed and a pooled worktree keeps the folder of the last task. In the queue: #7136, #7138.** Before: 🚀 **N1, N2, S1, W1 DISPATCHED 12-16 15:19Z (`pilot` + `no-decompose`): the workspace ignores the Navigator folder → [pilot#7135](https://github.com/qf-studio/pilot/issues/7135); the lint amend stages the paths of the commit path → [pilot#7136](https://github.com/qf-studio/pilot/issues/7136); the status answer has the key `runs_in_progress` → [pilot#7137](https://github.com/qf-studio/pilot/issues/7137); the agent workspace works on a shallow clone → [pilot#7138](https://github.com/qf-studio/pilot/issues/7138). Founder word 12-16 for the three points and for the cost of the proof run of the automatic bootstrap. Nothing is held.** Before: 🚧 **12-16 15:05Z: planned with the founder's word for three points (the lint gap, the count in the status answer, the shallow clone). The research pass of 12-16 showed a second path for the first point (the agent's own commit), so it has two tickets. Four tickets are ready for dispatch.**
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
- [ ] 7. The count reads the running rows of the store, so a run outside a dispatcher worker counts and a status read changes no state. (#7142, needs 3)
- [ ] 11. The lint amend stages each change and takes only the new files of the excluded folders out of the index. (#7147, needs 2)
- [ ] 12. The lint amend keeps both sides of a move of a tracked file. (#7155, needs 11)
- [ ] 13. The exclude decides from the base branch of the task, also for a project with its own base branch. (#7156, needs 1)
- [ ] 10. The count is the runs that the daemon process has in flight, so a web chat turn and a chat question count. (#7148, needs 7)
- [ ] 8. The exclude decides from the base branch of the project, so a second run on a branch with Navigator files still gets the line. (#7143, needs 1)

### Phase 2: After the gates
- [ ] 4. The agent workspace works on a shallow project clone. (#7138)
- [ ] 9. The exclude is safe with plain worktrees: the line of Pilot is removed when the repository tracks the folder, and a pooled worktree starts clean. (needs 8)
- [ ] 5. Prove the automatic bootstrap on the founder box with one real ticket on a test project. (operator, needs 1, 2)
- [ ] 6. Tell the console session the first release of the steps 1, 2, 3, 7, 8, 10 and 11. (operator, needs 1, 2, 3, 7, 8, 10, 11)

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

### LEG L2 — repo: qf-studio/pilot — title: fix(executor): the lint amend stages each change and then takes the new files of the excluded folders out of the index — a staged deletion no longer fails the amend, and a lint fix in a tracked file of an excluded folder is in the commit

probe: present qf-studio/pilot func[[:space:]]\(g[[:space:]]\*GitOperations\)[[:space:]]stageAndAmendCommit\(
probe: present qf-studio/pilot func[[:space:]]\(g[[:space:]]\*GitOperations\)[[:space:]]stageablePaths\(
probe: present qf-studio/pilot func[[:space:]]\(g[[:space:]]\*GitOperations\)[[:space:]]unstageHookSettings\(
probe: absent  qf-studio/pilot func[[:space:]]\(g[[:space:]]\*GitOperations\)[[:space:]]unstageNewExcludedPath[s]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-690. Since GH-7136 `stageAndAmendCommit` in `internal/executor/lint.go` stages the path list of `stageablePaths` (`internal/executor/git.go`) with `git add --` and the list, and amends the last commit. It runs after a lint auto-fix that passed its check (`autoFixLint`). Before GH-7136 it ran `git add -A`.

The session review of the pull request of GH-7136, verified by one pass with git experiments (git 2.52) on 12-16, showed three regressions against `git add -A`. Two come from the text of GH-7136, not from its implementation:

1. A deletion that is only in the index (`git rm` of a tracked file, status "D" in the first column) is in the path list. `git add --` with that path exits 128: "pathspec did not match any files". The amend fails, and the lint fix stays uncommitted. A deletion in the working tree only is staged correctly; the tests of GH-7136 cover only that form.
2. `isExcluded` is true for a TRACKED file under an excluded folder too (the build, dist and coverage folders). A lint fix that the tool wrote into such a file is left out of the amend, the function returns nil, and `autoFixLint` reports that each issue is fixed. The push then carries the lint failure.
3. The origin entry of a rename is found by its third character. An origin path with a space there (a folder name of two letters and a space, for example) is read as a normal entry and cut; `git add --` then exits 128.

The purpose of GH-7136 stays: an UNTRACKED file of an excluded folder (above all the Navigator folder with the name .agent, and the Claude folder) must not enter the commit of a pull request through the lint amend. A scratch test of the same pass showed a form that keeps the purpose and has none of the three faults: `git add -A`, then a reset of the paths that are NEW in the index and excluded.

## Scope

1. `internal/executor/lint.go`, `stageAndAmendCommit`: stage with `git add -A` again (no path list, no call of `stageablePaths`). Then call a new method `(g *GitOperations) unstageNewExcludedPaths(ctx context.Context) error`, then `unstageHookSettings` as today, then the amend.
2. `unstageNewExcludedPaths`: read the paths that the index ADDS against `HEAD`: `git diff --cached --name-only --diff-filter=A --no-renames -z`. Split on the NUL character; the output has no status prefix, so no cut of characters is needed. For each path with `isExcluded` true, take it out of the index and keep the file on the disk (`git reset -q --` with the paths, or `git rm --cached -q --`; choose one and test it). A path that `HEAD` already tracks is never in this list, so a changed or deleted tracked file of an excluded folder stays staged.
3. After the two unstage steps: when the index is equal to `HEAD` (`git diff --cached --quiet` exits 0), do not amend and return nil.
4. The error of a failed amend carries the output of git, as the error of the stage step does.
5. `stageablePaths`, `statusPaths`, `Commit` and `dirtyProjectPaths` in `internal/executor/git.go` and `internal/executor/review_hygiene.go` do not change in this issue. When `stageablePaths` has no caller left, say so in the pull request body and leave it; a later issue decides.
6. Rewrite the comment of `stageAndAmendCommit`: it stages each change and removes only the new files of the excluded folders; name GH-7136 and this issue.
7. Tests in `internal/executor/lint_amend_test.go`, table-driven, on a temporary repository with `cmd.Dir` set; read the result with `git ls-tree -r --name-only HEAD` and `git status --porcelain`, never with an output that depends on the rename setting of the host:
   - A tracked file removed with `git rm` and one changed Go file: the amend passes; `HEAD` has the changed file and does not have the removed file.
   - A tracked Go file under the build folder with a change: the change is in `HEAD` after the amend.
   - An untracked file in the Navigator folder, one in the Claude folder, one lock file, and one changed Go file: `HEAD` has the Go file and none of the three; the three files are still on the disk.
   - A file of the Navigator folder that the test staged with `git add -f` before the amend: it is not in `HEAD` after the amend, and it is still on the disk.
   - A repository that TRACKS the Navigator folder: a changed tracked file of that folder is in `HEAD` after the amend.
   - A tracked file with a space as the third character of its path, renamed with `git mv`: the amend passes; `HEAD` has the new path and not the old one.
   - Only new excluded files changed: `HEAD` keeps its commit id.
   - A test that stages the hook settings file before the amend, so the call of `unstageHookSettings` is exercised: with the call removed, this test fails. Correct the note above `TestLintAmendNeverCommitsTheHookSettings` in `internal/executor/lint_hook_settings_test.go` so it names the test that fails.
8. Keep the tests of GH-7136 that still describe the behaviour; change or remove the ones that pin the path list, and list them in the pull request body.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'LintAmend|AutoFixLint|StageablePaths|CommitScopedStaging|HookSettings'` passes; paste the output into the PR body.
- [ ] Stage with the path list of stageablePaths again -> the case with git rm fails
- [ ] Reset each excluded path of the index, not only the new ones -> the case of the tracked file under the build folder fails
- [ ] Remove the call of unstageNewExcludedPaths -> the case of the untracked Navigator file fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

`Commit` and its rename parse (it has the fault of point 3 on main since before GH-7136). An excluded name inside a new folder at a deeper level (a node modules folder under a new folder): the exclude rule is a prefix at the root. The agent's own commits. The lists `defaultExcludeDirs` and `defaultExcludeGlobs`. The lint commands.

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

### LEG S2 — repo: qf-studio/pilot — title: fix(gateway): the count of runs in progress reads the running rows of the store — a run that is not in a dispatcher worker counts, two runs with one task id count as two, and a read of the status route changes no state

probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]SetRunsInProgressSource\(
probe: present qf-studio/pilot func[[:space:]]\(a[[:space:]]\*runsInProgressAdapter\)[[:space:]]RunsInProgress\(
probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]GetNonTerminalExecutions\(
probe: absent  qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]CountRunningExecution[s]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-690. The status route has the key `runs_in_progress` since GH-7137. A hosted console holds a config push (the push starts the daemon again) while the value is above 0. So a value that is too LOW stops a run; a value that is too HIGH only delays a push.

`runsInProgressAdapter` in `cmd/pilot/upgrade.go` counts the ids of the drain checker of the self-upgrade (`newUpgradeTaskChecker` in `cmd/pilot/main.go`). The session review of the pull request of GH-7137, verified by one research pass on 12-16, showed that this source is wrong for the purpose. The fault came from the text of GH-7137, not from its implementation:

1. On a daemon with no dashboard the checker reads only the worker sets of the dispatcher and the bootstrap rows. A task from Telegram, Slack or chat (`internal/comms/handler.go` calls the lifecycle `Begin` with the status running and then `Execute` of the runner) is in no worker set, and its running row is dropped because its id has no bootstrap prefix. The count is 0 while the task runs.
2. The ids are plain task ids. Two projects that each run a ticket with the same number, and two bootstrap rows of one day, count as one.
3. With the dashboard, the checker calls `ReconcileDeadOwners` of the monitor, which can set an entry of the monitor to failed. A GET of the status route now does that at each call.
4. A read error of the store writes the Warn line of the self-upgrade ("self-upgrade: cannot read running rows for a bootstrap session; not waiting for one") at each status call, though no upgrade runs.
5. The test of the description of the status tool in `internal/mcpserver/server_test.go` loops over the tool list and skips each tool with a different name; it passes when no tool has the name.

Each run that goes through the lifecycle `Begin` has a row with the status running in the store, for each mode and each project.

## Scope

1. `internal/memory/store.go`: a new method `(s *Store) CountRunningExecutions() (int, error)`: one `SELECT COUNT(*)` over the executions with the status running and no canary mark (the same canary rule as `GetNonTerminalExecutions`). No project filter. It reads no text column.
2. `cmd/pilot/upgrade.go`, `runsInProgressAdapter`: it no longer holds the drain checker. It holds the store and the dispatcher (each may be nil). `RunsInProgress` returns the larger of two numbers: the count of the store, and the number of ids from `GetRunningTaskIDs` of the dispatcher (no call into the monitor, no bootstrap checker). A nil store or a nil dispatcher gives 0 for its part. Remove the rule "each id counts one time" from the adapter.
3. A read error of the store: return the number of the dispatcher part, and write one Warn line with the text "status: cannot count the running rows" and the error. Do not write that line more than one time in each minute (a time stamp in the adapter, guarded for calls at the same moment).
4. `cmd/pilot/main.go`: at the two places that call `SetRunsInProgressSource`, build the adapter from the store and the dispatcher of that mode. The drain of the self-upgrade keeps its checker as before this issue's parent: the status source and the drain share no value. Say in the pull request body where the call of `newUpgradeTaskChecker` is after the change and that its arguments are the same as on main before GH-7137.
5. The texts: the description of `pilot_status` in `internal/mcpserver/tools.go`, the row of `pilot_status` in `docs/content/features/mcp-server.mdx` and the status row of `.agent/system/FEATURE-MATRIX.md` say what the number is: the rows with the status running of each project, so (a) the row of a process that died counts until the stale sweep ends it, (b) an automatic bootstrap counts as a run of its own beside its ticket, (c) a ticket of the gateway mode from a webhook and a direct run with no dispatcher write no row and do not count. The value is a lower limit after a read error of the store.
6. Tests, table-driven:
   - `internal/memory`: `TestCountRunningExecutions`: no row; two running rows of two projects with the same task id give 2; a queued row, a completed row and a canary row do not count.
   - `cmd/pilot/upgrade_status_test.go`: the adapter with a real store in a temporary directory and a fake of the dispatcher part: a running row with a task id that no worker has gives 1 (the chat case); two rows with one task id give 2; a store count of 1 with three worker ids gives 3; a closed store gives the worker number and one Warn line for two calls; nil parts give 0. Replace the case "one id two times".
   - A test that the adapter calls no method of the monitor: build it with no monitor value at all (the type must not need one).
   - `internal/mcpserver/server_test.go`: the loop over the tools sets a flag when it finds the status tool, and the test fails when the flag stays false.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/memory/ ./cmd/pilot/ ./internal/gateway/ ./internal/mcpserver/ -run 'CountRunningExecutions|RunsInProgress|Status|UpgradeTaskChecker'` passes; paste the output into the PR body.
- [ ] Count distinct task ids in CountRunningExecutions -> the case "two running rows of two projects with the same task id" fails
- [ ] Drop the canary rule from CountRunningExecutions -> the canary case fails
- [ ] Return only the dispatcher number from the adapter -> the chat case fails
- [ ] Remove the found flag from the description test -> say in the PR body that the test then passes with a renamed tool, and keep the flag
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The key name and its place in the status answer. The self-upgrade, its drain checker and its bootstrap rule. A row for a webhook ticket of the gateway mode or for a direct run. The stale sweep. The queue route and the dashboard scope. A cache of the count.

### LEG S3 — repo: qf-studio/pilot — title: fix(executor): the count of runs in progress is the runs that the daemon process has in flight — one counter at the entry of each run, so a web chat turn and a chat question count, and a row of a dead process does not

probe: present qf-studio/pilot func[[:space:]]newRunsInProgressAdapter\(
probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]CountRunningExecutions\(
probe: present qf-studio/pilot func[[:space:]]\(r[[:space:]]\*Runner\)[[:space:]]ExecuteChatTurn\(
probe: absent  qf-studio/pilot func[[:space:]]RunsInFligh[t]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-690. The key `runs_in_progress` of the status route tells a client whether a restart of the daemon cuts a run. A hosted console holds a config push while the value is above 0. A value that is too LOW stops a run; a value that is too HIGH only delays a push.

Since GH-7142 `runsInProgressAdapter` in `cmd/pilot/upgrade.go` returns the larger of two numbers: the rows with the status running in the store (`CountRunningExecutions` in `internal/memory/store.go`), and the task ids in the workers of the dispatcher. The session review of the pull request of GH-7142, verified by one research pass on 12-16, showed that rows are the wrong source. The fault came from the ticket text, not from its implementation:

1. A run with no row counts as 0: a web chat turn (`ExecuteChatTurn` in `internal/executor/chat_turn.go`, up to 5 minutes, "touches no lifecycle"), the create-tickets draft of the chat (`internal/comms/chat_turn_handler.go`), and the question, research, plan and chat runs of `internal/comms/handler.go`, which call `Execute` of the runner with no lifecycle `Begin`.
2. A row with the canary mark is left out, so a chat task of a canary project counts as 0.
3. A row of a process that died, and a row of a different process on the same store (a `pilot task` run of the command line), count though a restart of the daemon cuts nothing. The stale sweep skips a dead row whose project has a worker, so that row holds the count until the next start of the daemon.

A research pass of 12-16 listed each path that starts a model run in the daemon process. Each one enters through one of three functions:

- `Runner.Execute` in `internal/executor/runner.go`: a ticket from the dispatcher, the direct run with no dispatcher (`cmd/pilot/handler_common.go`), the five chat intents, and a webhook ticket of the gateway mode on the second runner (`internal/orchestrator/orchestrator.go`). The nested sessions of a run (the sub-issues of an epic and the parts of a split task through `executeWithOptions`, the automatic Navigator bootstrap, the epic plan, the research helpers, the fix session of the review) run inside this call.
- `Runner.ExecuteChatTurn`: a web chat turn and the create-tickets draft.
- `PostMergeReviewer.Review` in `internal/executor/post_merge_reviewer.go`: the review of a merged pull request by the autopilot; it starts a model process with no runner.

The polling mode has one runner; the gateway mode has two. The runner has no set of its runs that covers each of these (`execCancel` does not see a chat turn; the field `running` is never filled).

## Scope

1. `internal/executor`: a counter for the whole process (an atomic integer in a new file) with one exported reader `RunsInFlight() int` and one helper that adds one and returns the function that takes one off again. The reader never gives a number below 0.
2. Call the helper in the first lines of `Runner.Execute`, of `Runner.ExecuteChatTurn` and of `PostMergeReviewer.Review`, with a `defer` of the returned function, before each other statement that can return or panic. Do NOT call it in `executeWithOptions`, in the bootstrap, or at a backend call: a ticket with its nested sessions is ONE run.
3. Search the non-test code under `internal/` and `cmd/` for each other entry that starts a model run in the daemon process and is not inside one of the three functions (a direct call of `executeWithOptions` from outside `Execute`, a second public method of the runner that calls the backend, a caller of the backend from a type that is not the runner). List the search result in the pull request body. For each such entry: add the helper, or say why the run is short (a classifier or a judge call of some seconds) and stays out.
4. `cmd/pilot/upgrade.go`, `runsInProgressAdapter`: the value is the larger of `executor.RunsInFlight()` and the number of ids from `GetRunningTaskIDs` of the dispatcher (a ticket between its pick-up by a worker and the call of `Execute` is in the second number only). Remove the store part: the field, the read, the Warn line with its rate limit and its tests. `newRunsInProgressAdapter` keeps its two call places in `cmd/pilot/main.go`; change its arguments as needed, and take the counter through a function field so a test can set it.
5. `internal/memory/store.go`: remove `CountRunningExecutions` and its test when no other caller is left; say in the pull request body which one applies.
6. The texts say what the number is now: the runs that this daemon process has in flight: a ticket (one for a ticket with its nested sessions and its automatic bootstrap), a chat task, question, research or plan run, a web chat turn, and a review of a merged pull request. Not in the number: a run of a different process (a `pilot task` or bootstrap command of the command line) and the short classifier and judge calls. Places: the description of `pilot_status` in `internal/mcpserver/tools.go`, the row of `pilot_status` in `docs/content/features/mcp-server.mdx`, the status row of `.agent/system/FEATURE-MATRIX.md`, the comment of the adapter, and the comment of the interface `RunsInProgressSource` in `internal/gateway/server.go` (it still describes the source of GH-7137).
7. Tests, table-driven. The counter is for the whole process, so each test reads the number before its run and asserts the difference; no test may assume 0 at its start.
   - `Execute` with a backend that blocks (see `newGatedBackend` in `internal/executor/dispatcher_test.go` and `mockIntegrationBackend` in `internal/executor/runner_integration_test.go`): plus 1 while the backend call is open, the old number after the return.
   - `Execute` that returns an error before the backend call, and `Execute` with a backend that panics (recover in the test): the number is the old number after each.
   - An epic or a split task with one nested call of `executeWithOptions`: plus 1, not plus 2, while the nested call is open.
   - `ExecuteChatTurn` with the blocking backend of `internal/executor/chat_turn_test.go` (`chatWaitBackend`): plus 1 while open, the old number after.
   - `PostMergeReviewer.Review` with a fake of its model call: plus 1 while open, the old number after.
   - `cmd/pilot/upgrade_status_test.go`: the adapter with a fake counter and a fake dispatcher: counter 1 and no ids gives 1 (the chat turn case); counter 0 and two ids gives 2; counter 3 and one id gives 3; both 0 give 0. The type holds no store.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'RunsInFlight|ChatTurn|PostMergeReview'` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ ./internal/gateway/ ./internal/mcpserver/ ./internal/memory/ -run 'RunsInProgress|Status|CountRunningExecutions'` passes; paste the output into the PR body.
- [ ] Remove the helper call from ExecuteChatTurn -> the chat turn case fails
- [ ] Add the helper call to executeWithOptions too -> the nested case fails with plus 2
- [ ] Call the take-off function with no defer after the backend call -> the panic case fails
- [ ] The PR body lists the search result of point 3.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The key name and its place in the status answer. The self-upgrade and its drain checker. A lifecycle row for a chat turn or a chat question. The stale sweep and dead rows. The queue route and the dashboard scope. A count of queued tickets. A run of a different process.

### LEG N3 — repo: qf-studio/pilot — title: fix(executor): the Navigator exclude decides from the base branch of the project — a second run on a branch that already has Navigator files still gets the line, the bootstrap workspace gets it, and a test proves the path in an agent workspace

probe: present qf-studio/pilot func[[:space:]]ensureNavigatorGitExclude\(
probe: present qf-studio/pilot func[[:space:]]excludeNavigatorFromGit\(
probe: present qf-studio/pilot func[[:space:]]prepareNavigatorBootstrapWorkspace\(
probe: absent  qf-studio/pilot func[[:space:]]navigatorTrackedOnBas[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-690. Since GH-7135 the helper `ensureNavigatorGitExclude` in `internal/executor/navigator_git_exclude.go` adds one line for the Navigator folder (the folder with the name .agent at the root) to the info/exclude file of the git directory of a workspace, when the repository does not track the folder. Its callers go through `excludeNavigatorFromGit`: `EnsureNavigatorInWorktree` in `internal/executor/worktree.go`, `maybeInitNavigator` in `internal/executor/runner_git.go`, and the scaffold step of the bootstrap in `internal/executor/navigator_bootstrap.go`.

The session review of the pull request of GH-7135, verified by one research pass on 12-16, left three faults for a host with `claude_code.run_as_user` (each run gets a new agent workspace):

1. The helper asks whether the commit `HEAD` of the WORKSPACE has the folder. For a continuation or a fix run, that commit is the tip of the task branch. A task branch that already has Navigator files (from a `git add -A` of an older run) reads as "the repository tracks the folder", so no line is written and the next `git add -A` puts more Navigator files into the same pull request.
2. `prepareNavigatorBootstrapWorkspace` in `internal/executor/navigator_bootstrap.go` calls `copyNavigatorToAgentWorkspace` and does not call the helper.
3. No test proves the whole path in an agent workspace: the tests of GH-7135 with `git add -A` run with no agent user, and `TestEnsureNavigatorGitExclude_RunAsUser` covers the helper only. Its counter `writes` also matches the read call, so it does not prove that the write took the agent route.

## Scope

1. A new function `navigatorTrackedOnBase(ctx context.Context, projectPath string) (bool, error)` in `internal/executor/navigator_git_exclude.go`. It answers from the PROJECT CLONE (the repository of the daemon), not from the workspace: the base branch of the project is the one that `GetDefaultBranch` of the git operations gives for that clone; it reads `git ls-tree --name-only` for the Navigator folder on the remote-tracking ref of that branch, then on the local branch when the remote ref is absent, then on `HEAD` of the clone when no branch resolves. A repository with no commit gives false and no error.
2. `ensureNavigatorGitExclude` gets the answer as an argument (a bool, or the project path; choose the form that keeps each caller simple) and no longer reads `HEAD` of the workspace. `excludeNavigatorFromGit` passes it on. Each caller has the project path: `EnsureNavigatorInWorktree` has `sourceRepo`, `maybeInitNavigator` and the bootstrap scaffold have `projectPath`.
3. An error of `navigatorTrackedOnBase` is one Warn line with the project path, and the helper then writes NO line (a wrong line in a repository that tracks the folder hides new memory files; that is the worse fault).
4. `prepareNavigatorBootstrapWorkspace` calls `excludeNavigatorFromGit` for its workspace after the copy.
5. Tests, table-driven, temporary repositories only (`cmd.Dir` set):
   - `TestNavigatorTrackedOnBase`: the base branch has the folder; the base branch has no folder; the base branch has no folder and the checked-out branch of the clone has it (answer false); only a local base branch exists; a repository with no commit.
   - The continuation case: the base branch has no folder, a task branch has one committed Navigator file, the workspace is on that task branch; after the helper the exclude file has the line, and `git add -A` stages no NEW path of the folder.
   - `TestNavigatorExcludeInAgentWorkspace` with the fixture of the agent user that `internal/executor/navigator_agent_copy_test.go` and `TestEnsureNavigatorGitExclude_RunAsUser` use: a project clone with no tracked folder and a scaffold in it; `EnsureNavigatorInWorktree` on an agent workspace; then `git add -A` in the workspace stages no path of the folder, and a file outside the folder is staged.
   - `TestEnsureNavigatorGitExclude_RunAsUser`: count the write by its own script (the write script of the agent route), not by each call that names the path.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'NavigatorTrackedOnBase|NavigatorGitExclude|NavigatorExcludeInAgentWorkspace|EnsureNavigatorInWorktree|NavigatorBootstrap'` passes; paste the output into the PR body.
- [ ] Read HEAD of the workspace in the helper again -> the continuation case fails
- [ ] Remove the call from prepareNavigatorBootstrapWorkspace -> say in the PR body which test fails, or add one that does
- [ ] Match each call that names the path in the writes counter -> say in the PR body why the new counter cannot pass with a direct write
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The removal of a line that the helper wrote before. A pooled worktree. The order of the scaffold and the helper. A project in a subdirectory of its repository. The write of the exclude file (truncate and write). The error text of a failed git command. These are a later issue of TASK-690.

### LEG L3 — repo: qf-studio/pilot — title: fix(executor): the lint amend keeps both sides of a move — a tracked file that a task moves inside an excluded folder is not committed as a deletion

probe: present qf-studio/pilot func[[:space:]]\(g[[:space:]]\*GitOperations\)[[:space:]]unstageNewExcludedPaths\(
probe: present qf-studio/pilot func[[:space:]]\(g[[:space:]]\*GitOperations\)[[:space:]]stageablePaths\(
probe: absent  qf-studio/pilot func[[:space:]]TestLintAmendKeepsBothSidesOfAMov[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-690. Since GH-7147 `stageAndAmendCommit` in `internal/executor/lint.go` runs `git add -A` and then `unstageNewExcludedPaths`, which takes the paths that the index ADDS against `HEAD` and that `isExcluded` matches out of the index. It lists them with `git diff --cached --name-only --diff-filter=A --no-renames -z`.

The option `--no-renames` came from the text of GH-7147 and is wrong. With it a move of a tracked file shows as one deleted path and one added path. When a task moves a tracked file inside an excluded folder (a task document of the Navigator folder into its archive folder, for example), the new path is taken out of the index and the deletion of the old path stays. The amended commit then deletes the document and adds nothing. Proved by one verification pass with a git experiment on 12-16: after the amend, `git ls-tree` of `HEAD` has neither path. Before GH-7136 the amend committed both sides of the move.

## Scope

1. `unstageNewExcludedPaths`: list the added paths WITH rename detection: replace `--no-renames` by `-M` (pass it in the command, so the rename setting of the host does not matter). A path that git reports as the target of a rename is then not in the list of added paths, and both sides of the move stay staged.
2. A move of a tracked file from OUTSIDE an excluded folder into one stays staged on both sides too; say so in the comment of the method. Only a path that is new in the index and has no rename source is taken out.
3. Correct the comment of `stageablePaths` in `internal/executor/git.go`: it still says that the lint amend stages its list. The lint amend no longer calls it.
4. Tests in `internal/executor/lint_amend_test.go`, on a temporary repository with `cmd.Dir` set; read the result with `git ls-tree -r --name-only HEAD`:
   - `TestLintAmendKeepsBothSidesOfAMove`: a repository that tracks one file in the Navigator folder; the test moves it into a sub-folder of that folder with `git mv`, changes one Go file, and calls `stageAndAmendCommit`; `HEAD` has the new path and not the old one.
   - The same with a plain rename in the working tree (remove and create with the same content, no `git mv`).
   - The cases of GH-7147 still pass: an untracked file of the Navigator folder stays out of `HEAD` and on the disk; a file staged with `git add -f` stays out.
   - A repository with the git config value `diff.renames` set to false: the move case still passes.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'LintAmend|AutoFixLint|HookSettings'` passes; paste the output into the PR body.
- [ ] Put the option for no renames back -> TestLintAmendKeepsBothSidesOfAMove fails
- [ ] Remove the rename option and pass none -> the case with diff.renames false fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The order of the memory guards and the lint step in the runner. The stage of each change by the amend. An error between the stage and the amend. `Commit` and its rename parse. The exclude lists.

### LEG N5 — repo: qf-studio/pilot — title: fix(executor): the Navigator exclude decides from the base branch of the task — a second run on a branch that already has Navigator files still gets the line, with the base branch that the config names

probe: present qf-studio/pilot func[[:space:]]ensureNavigatorGitExclude\(
probe: present qf-studio/pilot func[[:space:]]detectOriginDefaultBranch\(
probe: present qf-studio/pilot func[[:space:]]fetchOriginBranchForWorktree\(
probe: absent  qf-studio/pilot func[[:space:]]navigatorTrackedOnBaseBranc[h]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-690. `ensureNavigatorGitExclude` in `internal/executor/navigator_git_exclude.go` adds one line for the Navigator folder (the folder with the name .agent at the root) to the info/exclude file of the git directory of a workspace, when the repository does not track the folder. It asks git whether the commit `HEAD` of the WORKSPACE has the folder.

Fault 1, verified in the review of the pull request of GH-7135: for a continuation or a fix run, `HEAD` of the workspace is the tip of the task branch. A task branch that already has Navigator files (from a `git add -A` of an older run) reads as "the repository tracks the folder", no line is written, and the next `git add -A` puts more Navigator files into the same pull request.

A first repair (GH-7143) was closed with no merge. Its ticket text named the wrong source: `GetDefaultBranch` of the project clone. The verification pass of 12-16 showed three faults of that form: (a) it reads the default branch of the remote and not the base branch of the task, which `default_branch` and `branch_from` of the project config set (`task.BaseBranch`; `resolveBaseBranch` in `internal/executor/worktree.go` prefers the configured branch); (b) `GetDefaultBranch` keeps only the last part of a branch name with a slash, where `detectOriginDefaultBranch` in `internal/executor/worktree.go` keeps the whole name; (c) a continuation or a fix run does not fetch the base branch, so the remote ref of the clone can be old.

The callers: `EnsureNavigatorInWorktree` in `internal/executor/worktree.go` (called from `internal/executor/runner.go` with `task.ProjectPath`; the task is in scope there), `maybeInitNavigator` in `internal/executor/runner_git.go` (called from the runner with the task in scope), and the scaffold step of the bootstrap, `ensureNavigatorScaffold` in `internal/executor/navigator_bootstrap.go` (no task for the bootstrap command of the command line). `prepareNavigatorBootstrapWorkspace` in the same file copies the folder into an agent workspace and calls no helper.

## Scope

1. A new function `navigatorTrackedOnBaseBranch(ctx context.Context, projectPath, baseBranch string) (bool, error)` in `internal/executor/navigator_git_exclude.go`. It answers from the PROJECT CLONE, never from the workspace. The branch is `baseBranch`; when that is empty, the result of `detectOriginDefaultBranch` for the clone. It reads `git ls-tree --name-only` for the Navigator folder on the remote-tracking ref of that branch; when that ref is absent, on the local branch; when no branch resolves, on `HEAD` of the clone. A repository with no commit gives false and no error.
2. Before the read, bring the remote ref up to date with `fetchOriginBranchForWorktree` for that branch in the project clone. An error of the fetch (no network, no remote) is not an error of the function: read the ref as it is.
3. `ensureNavigatorGitExclude` takes the answer as an argument and no longer reads `HEAD` of the workspace. `excludeNavigatorFromGit` gets the project path and the base branch and passes the answer on.
4. The callers pass the base branch of the task: `EnsureNavigatorInWorktree` and `maybeInitNavigator` get one more argument, and the runner passes `task.BaseBranch` (it is set before both calls; check that at the two call places and say so in the pull request body). The scaffold step of the bootstrap passes an empty branch name.
5. The automatic bootstrap of a task (`maybeBootstrapNavigator` calls `executeNavigatorBootstrap` with the path of the workspace) must ask with the real project path and the base branch of the task, not with the workspace path. When that needs more than one added argument in that call chain, leave the call as it is and say why in the pull request body.
6. `prepareNavigatorBootstrapWorkspace` calls `excludeNavigatorFromGit` for its workspace after the copy.
7. An error of `navigatorTrackedOnBaseBranch` is one Warn line with the project path, and the helper then writes NO line.
8. Tests, table-driven, temporary repositories only (`cmd.Dir` set), each with a local bare remote:
   - `TestNavigatorTrackedOnBaseBranch`: the base branch has the folder; it has no folder; a configured base branch with the name dev has the folder while the default branch of the remote has none (answer true), and the reverse (answer false); a base branch with a slash in its name; an empty branch name takes the default branch of the remote; only a local branch exists; a repository with no commit; the remote ref of the clone is old and the remote has a new commit that adds the folder (answer true after the fetch); a remote that cannot be reached (the answer comes from the ref as it is, no error).
   - The continuation case: the base branch has no folder, a task branch has one committed Navigator file, the workspace is on that task branch; after the helper the exclude file has the line, and `git add -A` stages no NEW path of the folder.
   - `TestNavigatorExcludeInAgentWorkspace` with the fixture of the agent user that `internal/executor/navigator_agent_copy_test.go` uses: a project clone with no tracked folder and a scaffold in it; `EnsureNavigatorInWorktree` on an agent workspace; `git add -A` in the workspace stages no path of the folder and stages a file outside it.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'NavigatorTrackedOnBaseBranch|NavigatorGitExclude|NavigatorExcludeInAgentWorkspace|EnsureNavigatorInWorktree|NavigatorBootstrap'` passes; paste the output into the PR body.
- [ ] Read HEAD of the workspace in the helper again -> the continuation case fails
- [ ] Take the branch from GetDefaultBranch and ignore the argument -> the case of the configured base branch dev fails
- [ ] Remove the fetch before the read -> the case of the old remote ref fails
- [ ] The PR body names the two call places of the runner and the value of the base branch at each.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The removal of a line that the helper wrote before. A pooled worktree. The order of the scaffold and the helper. A project in a subdirectory of its repository. The write of the exclude file. A change to a tracked Navigator file of a task branch (the exclude line has no effect on a tracked path). These are a later issue of TASK-690 or a known limit.

### LEG N4 — repo: qf-studio/pilot — title: fix(executor): the Navigator exclude is safe with plain worktrees — the line of Pilot is removed when the repository tracks the folder, a pooled worktree starts clean, and a failed scaffold or git command leaves no gap

probe: present qf-studio/pilot func[[:space:]]navigatorTrackedOnBaseBranch\(
probe: present qf-studio/pilot func[[:space:]]\(m[[:space:]]\*WorktreeManager\)[[:space:]]preparePooledWorktree\(
probe: present qf-studio/pilot func[[:space:]]agentReplaceFile\(
probe: absent  qf-studio/pilot func[[:space:]]removeNavigatorGitExclud[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-690. `ensureNavigatorGitExclude` in `internal/executor/navigator_git_exclude.go` adds one line for the Navigator folder (the folder with the name .agent at the root) to the info/exclude file of the git directory of a workspace, when the base branch of the project does not track the folder (`navigatorTrackedOnBaseBranch`).

With no agent user, a workspace is a git worktree of the project clone, and `git rev-parse --git-path info/exclude` names the file of the COMMON git directory: the clone and each worktree share it. The session review of the pull request of GH-7135, verified by one research pass with git experiments on 12-16, left these faults for that mode:

1. The line is never removed. When the repository starts to track the folder later, the line stays; git then ignores each NEW file of the folder, so `git add -A` no longer stages a new memory file. Tracked files stay tracked.
2. `preparePooledWorktree` in `internal/executor/worktree.go` cleans a pooled worktree with `git clean -fd`. That command keeps ignored paths, so with the line the Navigator folder of the last task stays, and the copy for the next task only replaces files with the same name. (The pool is off by default.)
3. `maybeInitNavigator` in `internal/executor/runner_git.go` and `ensureNavigatorScaffold` in `internal/executor/navigator_bootstrap.go` return on an error of the scaffold before the helper runs. A scaffold that fails in the middle leaves files with no exclude line; the task of `maybeInitNavigator` goes on.
4. The file is read and then written whole with a truncate. Two tasks that start at the same moment can read an empty file in that window.
5. A failed git command of the helper gives only "exit status 128" in the Warn line; the error text of git is lost.
6. For a project path that is a subdirectory of its repository, the helper checks and ignores the folder at the repository root, not the folder of the project.

## Scope

1. The line of Pilot gets a mark: the helper writes a comment line "# pilot: Navigator folder, not tracked on the base branch" directly before the folder line. A new function `removeNavigatorGitExclude(ctx context.Context, workspacePath string) error` removes that comment line and the folder line after it, and no other line. A folder line with no mark before it is the user's own line: leave it.
2. When `navigatorTrackedOnBaseBranch` is true, the helper calls the removal (it did nothing before). A file from GH-7135 that has the folder line with no mark keeps it; say so in the pull request body.
3. The write: replace the whole-file write by `agentReplaceFile` in `internal/executor/agent_files.go` (a new file and a rename), for the add and for the removal, and guard the read and the write of one exclude file with a mutex for each file path inside the process.
4. `preparePooledWorktree`: after `git clean -fd`, remove the Navigator folder of the pooled worktree when the base branch does not track it (when it is tracked, the reset of the function restores it). Use the file route of the worktree (`agentFileRoute`), as the other writes of this file do.
5. `maybeInitNavigator` and `ensureNavigatorScaffold`: call `excludeNavigatorFromGit` also when the scaffold returns an error (before the return).
6. An error of a git command in this file carries the error text of git: read stderr of the command (for example with a combined output for the message) and add its trimmed text to the wrapped error.
7. A project in a subdirectory: read `git rev-parse --show-prefix` in the workspace path. With a prefix that is not empty, the folder line is the prefix and the folder name with a slash before and after, and `navigatorTrackedOnBaseBranch` reads the folder under that prefix. With an empty prefix nothing changes.
8. Tests, table-driven, temporary repositories only:
   - The line with its mark is written one time; the removal takes both lines and keeps each other line; a folder line with no mark stays.
   - A repository with the marked line whose base branch now tracks the folder: after the helper, a new file of the folder IS staged by `git add -A`.
   - Two goroutines call the helper for two worktrees of one clone 50 times: the file keeps a user line that was there before, and has the folder line one time.
   - `preparePooledWorktree` on a worktree with the line and a left file of the last task in the folder: the file is gone after the call. With a tracked folder, the tracked files are there.
   - A scaffold that fails (a fake initializer or a path that cannot be written): the exclude line exists after `maybeInitNavigator` returns its error.
   - A git command that fails: the error text holds a part of the message of git.
   - A project in a subdirectory with its own folder: `git status --porcelain` lists no path of that folder, and a tracked folder at the repository root still takes a new file.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'NavigatorGitExclude|NavigatorTrackedOnBase|PooledWorktree|MaybeInitNavigator|EnsureNavigatorInWorktree'` passes; paste the output into the PR body.
- [ ] Remove a folder line with no mark in removeNavigatorGitExclude -> the case "a folder line with no mark stays" fails
- [ ] Skip the removal when the base branch tracks the folder -> the case of the new memory file fails
- [ ] Keep git clean as the only clean step of the pooled worktree -> the pooled worktree case fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The decision from the base branch and the agent workspace test (an earlier issue of TASK-690). The lint amend. A filter of the agent's commits. The worktree pool itself. A repository whose branches differ in whether they track the folder, beyond the base branch rule.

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
- S2 → https://github.com/qf-studio/pilot/issues/7142
- N3 → https://github.com/qf-studio/pilot/issues/7143
- L2 → https://github.com/qf-studio/pilot/issues/7147
- S3 → https://github.com/qf-studio/pilot/issues/7148
- L3 → https://github.com/qf-studio/pilot/issues/7155
- N5 → https://github.com/qf-studio/pilot/issues/7156
- N4 → https://github.com/qf-studio/pilot/issues/7163
