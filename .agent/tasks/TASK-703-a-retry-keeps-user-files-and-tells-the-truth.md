# TASK-703: A retry without a worktree — a local run keeps the files of the user, and the retry prompt tells what the reset removed

**Status**: ⏳ **12-28 22:30Z: one more follow-up is merged: #7319 ([PR 7322](https://github.com/qf-studio/pilot/pull/7322), 19:37Z), a note of the review after the merge of PR 7318: a large ignored folder is one name in the list of the untracked files, and that read gets at most half of the time. Read after the merge, no defect found. #7292, #7300 and #7319 wait for the next release; then close and archive.** Before: ⏳ **12-28 18:22Z: all tickets are on main. #7300 is merged ([PR 7318](https://github.com/qf-studio/pilot/pull/7318)), reviewed with no defect found. #7292 and #7300 wait for the next release; then close and archive.** Before: 🚧 **12-28 16:45Z: #7300 runs again since 16:30Z (founder's word): its third note uses `git diff --numstat` and no copy of the index; notes 1 and 2 stay as the branch has them.** Before: 🚧 **12-28 16:15Z: #7300 stopped at 15:22Z (`pilot-needs-human`), with no pull request. Its branch `pilot/GH-7300` (dbd79388c) holds two good notes (the ignored new files, the docs text). The third note (a path that the attempt put back) copies the git index, and git does not get the copy on the agent route, so the real index can change. Proposal: `git diff --numstat -z --no-renames --no-ext-diff <from> --` with diff.autoRefreshIndex=false in place of the copy; tried in a test repository: a restored file is left out, a changed mode stays, the index does not change, a restored binary file is still named. Waits for the founder: this way, or drop the note.** Before: 🚧 **12-28 15:13Z: #7298 is merged (PR 7308) and in v2.348.4. #7292 is merged (PR 7303, 14:34Z), after the release. #7300 is in work. The report #6902 is answered and closed.** Before: 🚧 **12-28 13:10Z: PR 7303 (#7292) was held for a merge conflict with PR 7301 in runner.go (two independent lines). The session reviewed the change with no defect found, merged main into the branch and pushes it; autopilot takes the pull request up again at the new head. #7298 is in work.** Before: 🚧 **12-28 11:59Z: B1 [pilot#7285](https://github.com/qf-studio/pilot/issues/7285) is released in v2.348.3 (10:06Z). A1 [pilot#7286](https://github.com/qf-studio/pilot/issues/7286) is merged ([PR 7297](https://github.com/qf-studio/pilot/pull/7297), 10:53Z), not released. A2 [pilot#7298](https://github.com/qf-studio/pilot/issues/7298) is dispatched. [pilot#7292](https://github.com/qf-studio/pilot/issues/7292) is queued again since 11:54Z: the review before the pull request stopped its first run, because a copy of keepWorkspace to an epic child left two more places with no protection; the new rule (founder's word) is that a LocalMode task never goes into the epic path, which creates sub-issues and pull requests on GitHub. [pilot#7300](https://github.com/qf-studio/pilot/issues/7300), three small notes of the review of PR 7297, waits for A2. Open: the release and the answer on #6902.**
**Created**: 2026-12-27
**Assignee**: Pilot

---

## Context

**Problem**:
1. `pilot task --local` works in the directory of the user and skips the check for a clean tree. When the run fails, and also before each gate retry, Pilot runs git reset --hard and git clean -fd there. The changes that the user had before the run are gone. Proved on 12-27 with a throwaway test on commit d930ccb17: a tracked edit and a new file are lost after a failed run (with `use_worktree` true and false) and also after a run that succeeds on its first gate retry. No user has reported it. The behaviour is on main since 2026-07-30 (a998fdea8).
2. PR 7080 (raahikodes, #6902) made the retry prompt of direct mode show the diff of the rejected attempt. The review of 12-27 found ten points in and around it; the research of 12-27 confirms all ten.

**Goal**:
A local run never removes a file or an edit of the user. In direct mode, a retry gets a true and complete text about its last attempt, and a small gate failure gets a small repair.

**The ten review points and their place**:

| Point | Answer |
|---|---|
| The second retry after adopted work is not told that the first retry was removed | leg A1 |
| A clean filter that hangs holds the run; a kill can leave index.lock | leg A1 |
| New files that are not staged are missing from the text | leg A1, as names |
| A NUL byte stops the start of the retry | leg A1 |
| A small failure still asks for a different solution (the open half of #6902) | leg A1 |
| After a refused commit the next retry does not get the gate feedback | leg A1, direct mode |
| The first line of the adopted prompt says to leave the strategy | leg A1 |
| Documents and lock files fill the 16 KiB | leg A1 |
| A Markdown diff closes the code block | leg A1 |
| The diff can start a textconv program from the git config | leg A1 |

---

## Known Pitfalls & Patterns

- **PITFALL** (95%, mem-373): a context alone does not end git when a child holds the output pipe. Leg A1 sends the diff through runGitInGroup.
- **LEARNING** (95%, mem-375): a ticket names each reader of the state that it changes, and what happens to the work when a step fails. Both legs do.
- **PITFALL** (95%, evidence-rerun-of-quality-gates-blows-task-budget-pr-create-on-dead-ctx): no gate is run again as evidence.

---

## Acceptance Criteria

- [ ] After a local run, failed or successful, each file and edit that the user had before the run is still there, unless the agent itself changed it.
- [ ] The retry prompt of direct mode names each file that the reset removed.
- [ ] A retry starts also when the diff or the gate output holds a NUL byte.
- [ ] A small gate failure in direct mode does not ask for a different solution.

---

## Route

### Phase 1: The repairs
- [x] 1. A local run does not remove files or edits of the user. (#7285)
- [x] 2. In direct mode, the retry gets a true text about its last try, and a small failure gets a small repair. (#7286, needs 1)
- [ ] 4. The retry also learns the new files when the diff hangs, and each changed file in a project folder below the top. (#7298, needs 2)
- [ ] 5. A very large local run stays one task in the directory and creates nothing on GitHub, and the lint before a push does not change the last commit of the user. (#7292, needs 1)
- [ ] 6. Three small notes of the review of the retry prompt. (#7300, needs 4)

### Phase 2: After the release
- [ ] 3. The reporter of #6902 gets the version, and the issue is closed. (operator, needs 2, 4, 5)

### Waits for you
- [x] The dispatch of the two tickets.

---

## Out of Scope

- The retry prompt of worktree mode. It still asks for a completely different solution (GH-bench: ALGORITHM_VARIANCE). A change there needs its own measurement.
- A task with direct commit, or with no branch, while `use_worktree` is true: it skips the check for a clean tree too and then resets the clone. That clone belongs to Pilot by contract, not to a user at work. Known limit, no ticket.
- The length limit of one argument on Linux (128 KiB): the parts that this task adds stay below 40 KiB; a very long issue text is a separate matter.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| How a local run protects the files | refuse a dirty tree; save the changes with git stash and put them back; never reset in local mode; no reset when the directory had changes before the run | no reset when it had changes | A refusal breaks the benchmark containers, which start dirty. A stash can fail when it is put back and then hides the work. With no reset at all, a failed chat question leaves edits in a shared clone and blocks its next task |
| New files in the retry prompt | their content through a temporary index; their names only | names | A temporary index runs clean filters and writes objects, and the content of an unknown file can be a secret |
| Excluded paths (documents, lock files) | show in path order; leave out completely; leave out of the diff and name them | name them | The reset removes them too, so a silent omission is not true |
| How a very large local run is protected (12-28) | copy keepWorkspace to each epic child; a local run never goes into the epic path | never into the epic path | The copy needs a check at each reset and each amend, and the review found two that were missing. The command says "local (no git workflow)", so a run that creates tickets is wrong in itself. The cost: no split, so such a run can reach its time limit |
| The wording for a failed gate in direct mode | always a different solution; decide by the type of the gate; reuse what is sound | reuse what is sound | Pilot cannot tell a small failure from a wrong design; the agent reads the feedback and can |

---

## Verify

The commands are in the Acceptance section of each leg.

---

## Done

- [ ] Both tickets are merged and reviewed after the merge.
- [ ] A release holds them, and #6902 has an answer and is closed.

---

## Legs

### LEG B1 — repo: qf-studio/pilot — title: fix(executor): a local run keeps the files of the user — no git reset and no git clean in a directory that had changes before the run

probe: present qf-studio/pilot var[[:space:]]preAttemptSHA[[:space:]]string
probe: present qf-studio/pilot func[[:space:]]\(r[[:space:]]\*Runner\)[[:space:]]buildRetryPrompt\(
probe: absent  qf-studio/pilot func[[:space:]]TestRunner_LocalModeRetry_KeepsUserFiles\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

The command pilot task with the flag --local runs in the directory of the user. The runner skips the pre-flight check for a clean tree for a LocalMode task (SkipGitClean in `internal/executor/runner.go`), so the user can have changes there that are not in a commit. Later, executeWithOptions reads preAttemptSHA for each run without a worktree. With that value set:

- a deferred function runs ResetHardToCommit with HEAD when the run fails;
- the quality-gate loop runs ResetHardToCommit before each retry.

ResetHardToCommit is git reset --hard and then git clean -fd. Both remove the edits and the new files that the user had before the run. A run that passes on its first gate retry removes them too. The value of `use_worktree` does not matter, because a LocalMode task has no branch and thus never gets a worktree.

## Scope

1. A new unexported field keepWorkspace on Task. In `internal/executor/runner.go`, beside the pre-flight checks and before the decomposition, the runner sets it to true for a LocalMode task whose directory has changes before the run. It reads them once with git status (--porcelain, -z and --untracked-files=all, so that the config of the user cannot hide a new file), with gitHardened and runGitInGroup and a context of 30 seconds of its own. Each entry counts, except an untracked path for which isExcluded is true, because git clean keeps that one. When git status fails in a git repository, the field is true too. A field that is already true stays true. In a directory that is no git repository nothing changes.
2. createSubtasks in `internal/executor/decompose.go` copies the field, because a subtask has no LocalMode and works in the same directory. Do not copy LocalMode.
3. preAttemptSHA stays empty when keepWorkspace is true. Then neither the deferred function nor the quality-gate loop resets the directory. Say the reason in the comment beside it. Each other run keeps both resets, also a LocalMode task in a directory with no changes: there the reset removes only what the run made.
4. In buildRetryPrompt (`internal/executor/prompt_builder.go`), a task with keepWorkspace gets its own text, because its work is still in the directory and mixed with the changes of the user:
   - the first line says that the quality gates failed after the previous attempt. It does not say that the approach failed and does not forbid the same strategy;
   - the changes of the previous attempt are still in the working tree. The tree also holds changes that were there before this task; keep them;
   - for a task that is not LocalMode, one more sentence says that the previous attempt can already be in the history, and that git log shows it. This is the one sentence of the new text that does not go to a LocalMode task;
   - the instructions are: read git status and git diff; correct what the gate feedback names; change the own approach only when the feedback shows that it is wrong, and do that with edits; do not run git reset, git checkout, git restore, git clean or git stash; verify with the check of the workspace; stop when the tests pass;
   - this new text does not hold the word commit in any form. The last lines of the prompt stay as they are: the sentence "Commit the fix before you end." only for a task that is not LocalMode, and "Work autonomously".
   The gate feedback and the section "Original Task" stay. The text for each other task does not change.
5. In `docs/content/concepts/execution-pipeline.mdx`, add to the paragraph on LocalMode: when the directory has changes before the run, a local run does not undo anything there, and the changes of the agent stay beside those of the user also after a failure. In a directory with no changes, a failed run removes its own uncommitted changes.

### Who reads this state
- preAttemptSHA has three readers: the deferred function, the reset in the quality-gate loop, and the choice of the prompt after a refused commit. A task with keepWorkspace never has a refused commit, because commitsRetryEdits is false without a branch.
- The questions of a chat (`internal/comms/handler.go`) are LocalMode tasks too. In a clone with no changes the deferred reset still removes what a failed question left, so the next task of that clone passes its pre-flight check.

### What ends it
- git status at the start: git ends it, or the context of 30 seconds. The run waits for it. At the limit the process group ends, keepWorkspace is true, and the run goes on.
- The quality-gate loop: no change; two retries at most.

## Tests

In a new test file of the executor package, a table test TestRunner_LocalModeRetry_KeepsUserFiles with a real git repository, a tracked file that the user edited and a new file of the user, both before the run. The fake backend writes one more file. Run each case with `use_worktree` true and false.

- The backend fails: the edit, the new file of the user and the file of the agent are there.
- The gates fail once and then pass: the same three are there, and the run succeeds.
- The gates always fail: the same three are there, and the run fails.
- The only change of the user is an edit of a tracked package-lock.json: it is there after a failed run.
- The only change of the user is a new file, and the git config has status.showUntrackedFiles=no: the file is there after a failed run.
- The retry prompt of the second case holds the gate feedback, forbids git clean, and holds neither "DELETE your previous approach" nor "HEAD~1".
- createSubtasks copies the field to each subtask.
- No change before the run, and the backend fails: the file of the agent is removed, as today.
- The only entry before the run is an untracked file below .agent: the file of the agent is removed, as today, and the one below .agent stays.
- A task that has a branch, no worktree and a failed backend: the file of the agent is removed, as today.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run Retry` passes; paste the output into the PR body.
- [ ] Set preAttemptSHA also when keepWorkspace is true -> TestRunner_LocalModeRetry_KeepsUserFiles fails
- [ ] Leave out the copy in createSubtasks -> the case on the subtasks fails
- [ ] Give the task the text of worktree mode -> the case on the retry prompt fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The pre-flight check, git stash, a task with a direct commit, and the prompts of worktree mode and direct mode. A change that the user makes during a run that started in a directory with no changes: the reset can still remove it. A shared clone whose only change is a tracked excluded file, for example package-lock.json: the pre-flight check does not see it, but keepWorkspace is true, so edits that a failed chat question leaves stay there. The files of a user come first.

## Refs

- #4622 (added both resets) · Navigator TASK-703 in this repo

### LEG A1 — repo: qf-studio/pilot — title: fix(executor): the direct-mode gate retry tells what the reset removed — new files, a dropped retry and the gate feedback are in the prompt, and a small failure gets a small repair

probe: present qf-studio/pilot func[[:space:]]\(g[[:space:]]\*GitOperations\)[[:space:]]boundedDiff\(
probe: present qf-studio/pilot func[[:space:]]runGitInGroup\(
probe: present qf-studio/pilot type[[:space:]]retryPromptContext[[:space:]]struct
probe: absent  qf-studio/pilot func[[:space:]]\(g[[:space:]]\*GitOperations\)[[:space:]]attemptPaths\(

Depends on: #{{B1}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It is the follow-up of PR 7080, which made the retry prompt of a run without a worktree show the diff of the rejected attempt (report #6902).

When a quality gate fails in a run without a worktree, the loop in `internal/executor/runner.go` reads a diff (DiffAgainstCommit or, for an adopted commit, DiffCommitAgainstParent), resets the clone with ResetHardToCommit and builds the prompt with buildRetryPrompt and a retryPromptContext (`internal/executor/prompt_builder.go`). These faults are left:

- With an adopted commit and a second retry, the reset removes the work of the first retry. The prompt does not say so and shows only the adopted commit.
- The diff has no new files that git does not track, and git clean removes them. Excluded documents and lock files can use the whole 16 KiB.
- boundedDiff in `internal/executor/git.go` runs git with a plain Run. At the end of its context only git is killed: a clean filter that holds the output keeps the run waiting, and index.lock can stay and break the reset. A textconv program of the git config runs too.
- A NUL byte in the prompt makes the start of Claude Code and Qwen fail, because both get the prompt as an argument. Git prints a NUL as text when it is after the first 8000 bytes of a file. The output of a gate can hold one too.
- After git refused the commit of a retry, the next retry gets the output of git in place of the gate feedback.
- The prompt asks for a different solution also when one small thing is wrong, and says "Do NOT retry the same strategy" also when the adopted commit must stay.

## Scope

All points are for a run without a worktree, where WorkspaceReset is true. The prompt of worktree mode, buildCommitRefusedPrompt and the text for a task with keepWorkspace do not change, except for point 5.

1. boundedDiff builds its command with gitHardened and runs it through runGitInGroup. DiffAgainstCommit and DiffCommitAgainstParent also pass --no-textconv. Both leave out the paths of defaultExcludeDirs (at the top of the repository only) and defaultExcludeGlobs (the base name at each depth), as isExcluded does, with exclude pathspecs of git. The limit of 16 KiB stays. boundedDiffWriter keeps its behaviour.
2. A new method attemptPaths on GitOperations takes a start commit and an optional end commit. Without the end commit it compares with the working tree. It returns two lists: the paths that changed, with their status letter (git diff --name-status with -z and --no-renames), and the paths that git does not track (git ls-files --others --exclude-standard with -z), the second one only for the working tree. The first list includes excluded paths such as a lock file, because the reset undoes them too. Both lists leave out the paths of isAgentStatePath (.agent and .claude), because Pilot itself writes there during a run. The commands use gitHardened and runGitInGroup. The method never writes the index and never reads the content of an untracked file.
3. In the quality-gate loop, before the reset:
   - without an adopted commit: the diff and the paths from the reset target to the working tree;
   - with an adopted commit: the diff and the paths of that commit against its parent, as today, and also the diff and the paths from that commit to the working tree. A path in one of the lists of this second part is a change on top of the adopted commit that the reset removes: the work of an earlier retry, or a file that the adoption left out.
   Each of these parts has its own context of 10 seconds for its commands. A failure is a warning in the log and never stops the retry. What was read before the failure is still used. After the reset, drop from the list of untracked files each path that still exists on the disk: git clean keeps the excluded paths, and its rule for a folder such as build matches at each depth, which isExcluded does not.
4. The loop keeps the feedback of the last gate run that failed in a variable outside the loop. When git refused the commit of the retry and the clone is reset, the section "What Failed" holds this gate feedback, and a section of its own holds the output of git. The prompt says that the gate feedback is from the attempt before, and that the gates did not test the changes that the reset removed. With an adopted commit it also says that the gates did test that commit. The alert, the drift record and result.Error stay as they are: they still get the output of git.
5. A small function replaces each NUL byte and each invalid UTF-8 sequence with one question mark, so that a text never gets longer. buildRetryPrompt uses it for the feedback, the diffs, the paths and the output of git, in each mode. buildCommitRefusedPrompt uses it for the output of git. Do not change `internal/text/sanitize.go`; other packages use it.
6. The text of buildRetryPrompt after a reset:
   - The first line says that the quality gates failed on the previous attempt. The sentence "Your PREVIOUS approach FAILED. Do NOT retry the same strategy." stays only in worktree mode.
   - Without an adopted commit, the instruction is: use the parts of the previous attempt that were sound again, and correct what the feedback names. Choose a different solution only when the feedback shows that the approach itself is wrong.
   - With an adopted commit, the text of today stays. When the second part of point 3 has a path, a section says that the reset removed changes on top of the adopted commit, and shows their diff and their paths. It does not say which attempt made them. Without such a path, there is no such section, and the word "discarded" is not in the text, as today.
   - Below each diff, a list names the changed paths, at most 50, and then how many more there are. A second list names the new files that git did not track and that the reset removed, with the same limit; the agent must write them again when it needs them. One sentence, always there after a reset, says that the reset also undid changes below .agent and .claude to files that git tracks, and that the lists and the diff do not show them. Print each path with strconv.Quote, so that a line break in a name cannot make a new line in the prompt.
   - When a diff or a list could not be read, the text says that for this part, also when the other results of the part are empty. The section on removed changes on top of the adopted commit is then there too, because the reset can have removed something. When all commands of a part succeeded and the diff and both lists are empty, it says that no change outside .agent and .claude was found. The two are different, and the instructions refer to a diff only when there is one.
   - The fence around a diff is one backtick longer than the longest run of backticks in it, and at least three.
7. In `docs/content/features/quality-gates.mdx`, at the paragraph on the pipeline-level retries, add two sentences: without a worktree the clone goes back to its state before the attempt, and the retry gets the diff and the file names of the attempt that was removed.

### What ends it
- Each diff and each path list: git ends it, or the context of 10 seconds of its part. The run waits for it, at most two parts for one retry. At the limit the process group gets SIGTERM, on which git removes index.lock, and after the wait delay of runGitInGroup it gets SIGKILL. The retry then goes on with the text "could not be read".
- The reset: no change; it has its own 30 seconds and still ends the task with "reset_failed" when it fails.
- The retry loop: no change; two retries at most.

## Tests

Each new test has Retry in its name.

- An adopted commit, then two failed gate runs: the prompt of the second retry shows the diff of the first retry and says that the reset removed it. The prompt of the first retry does not hold "discarded".
- The attempt leaves a new file that it did not stage, with a content that is easy to find: the prompt holds the name and not the content.
- The attempt changes a long file below .agent, a package-lock.json and one Go file: the diff holds the Go file and not the other two. The list of paths holds the Go file and package-lock.json.
- An adopted commit, and a tracked .claude/settings.json that differs from it: the prompt of the first retry has no section on removed changes.
- An attempt that commits only an edit of a tracked file below .agent: the prompt says that no change outside .agent and .claude was found, and that the reset undid changes there.
- The attempt leaves the untracked files internal/build/new.go and other.go: only other.go is named as removed.
- A clean filter that starts a child and hangs, with a short limit (make the limit a variable that the test can set): the retry starts soon after the limit, the child is gone, no index.lock is left, and the prompt says that the diff could not be read.
- git ls-files fails and the diff is empty: the prompt says that the list could not be read, and not that no change was found.
- A textconv program in the git config that writes a marker file: the marker does not exist after the capture.
- A file with a NUL byte after 9000 bytes of text, and a gate feedback with a NUL byte: the prompt has no NUL byte and is valid UTF-8.
- A pre-commit hook refuses the commit of the first retry in direct mode: the prompt of the second retry holds the gate feedback and the output of the hook.
- A diff with a fenced block of Markdown: the text after the diff is outside the fence.
- A file name with a line break: it is on one line in the prompt.
- The small-failure text: after a reset the prompt does not hold "DIFFERENT solution that" and "Do NOT retry the same strategy"; in worktree mode it still holds "Implement a COMPLETELY DIFFERENT solution".

Change the texts that the tests of PR 7080 pin only where point 6 changes them.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run Retry` passes; paste the output into the PR body.
- [ ] Leave out the second part of point 3 -> the test with two failed gate runs after an adopted commit fails
- [ ] Use a plain Run in boundedDiff -> the test with the clean filter that hangs fails
- [ ] Leave out --no-textconv -> the test with the textconv program fails
- [ ] Pass the output of git as the feedback again -> the test with the refused commit fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The prompt of worktree mode. The reset itself: the work of a rejected attempt is still removed, and only the prompt tells about it. The content of untracked files is not in the prompt, because it can be a secret. The length limit of an argument on Linux: the parts of this ticket stay below 40 KiB.

## Refs

- #6902 (report) · #7080 (first half) · Navigator TASK-703 in this repo

### LEG A2 — repo: qf-studio/pilot — title: fix(executor): the retry prompt keeps the names of the new files when the diff hangs, and names each changed file when the project is a folder below the top of the repository

probe: present qf-studio/pilot func[[:space:]]\(r[[:space:]]\*Runner\)[[:space:]]captureAttempt\(
probe: present qf-studio/pilot func[[:space:]]\(g[[:space:]]\*GitOperations\)[[:space:]]attemptPaths\(
probe: absent  qf-studio/pilot func[[:space:]]TestRunner_DirectRetryPrompt_ProjectBelowTheTop\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It is the follow-up of #7286.

When a quality gate fails in a run without a worktree, captureAttempt in `internal/executor/runner_retry_capture.go` reads what the attempt changed, and then the clone is reset. The prompt of the retry shows the diff, the changed paths and the names of the new files that git did not track. The review of #7286 found two gaps:

- captureAttempt runs the diff first and gives the lists the same context. When a clean filter hangs in the diff, the context is over, and git ls-files --others fails at once, although it runs no filter. The reset then deletes the new files, and the prompt cannot name them.
- When the project path is a folder below the top of the repository, attemptPaths in `internal/executor/git.go` compares two kinds of names. git diff --name-status prints a path from the top (sub/f.go), and git ls-files --modified prints it from the project folder (f.go) and lists only that folder. So an edit with no commit is not in the list of changed paths. With an adopted commit and no other path, the section on the removed changes is then left out in `internal/executor/prompt_builder.go`, although the diff has the edit.

## Scope

1. captureAttempt reads in this order: the untracked files, the changed paths, the diff. Split attemptPaths into two methods, one for each list, so that each result has its own error. The one context with its limit of 10 seconds for each part stays, and also the field retryCaptureTimeout. For a commit against its parent there is no list of untracked files, as today.
2. git ls-files --modified gets --full-name and the pathspec :(top), so that it lists the whole repository with names from the top.
3. git ls-files --others gets --full-name and no pathspec: git clean in ResetHardToCommit also works only in the project folder and below it. A file outside of that folder stays on the disk and must not be named as removed.
4. dropExisting gets the top folder of the repository and joins the names with it. Read the top with git rev-parse --show-toplevel, with gitHardened and runGitInGroup, in captureAttempt before the lists. Remove only the line end from its output, because a folder name can end with a space. When it cannot be read, the list of untracked files counts as not read, and the prompt says so.
5. In buildRetryPrompt, the section on the changes that the reset removed is also there when that part has a diff and no path.

### Who reads this state
- The lists and the diff have one reader, the prompt of the retry. The reset, the commit of the retry edits and the recovery ref do not read them.
- For a project at the top of the repository, each name and each text stays as it is.

### What ends it
- The commands of one part: git ends them, or the one context of 10 seconds of the part. The run waits for them, at most two parts for one retry, as today. At the limit the process group gets SIGTERM and after the wait delay SIGKILL. A command after the limit fails at once, and its result counts as not read.
- The reset and the retry loop: no change.

## Tests

Put them into the test file of #7286 and use its helpers.

- A new test TestRunner_DirectRetryPrompt_ProjectBelowTheTop. The project path is a folder below the top of the repository. The attempt edits one tracked file in it with no commit and adds one new file there. The prompt names both from the top of the repository, and the new file only once, as removed.
- The same folder with an adopted commit and only an edit of a tracked file on top of it: the section on the removed changes is there and names the file.
- The same folder, and a new file outside of it: the prompt does not name that file as removed, and it is still on the disk.
- The same folder, and a new file in the folder build inside of it, which git clean keeps: the prompt does not name that file as removed, and it is still on the disk.
- The clean filter that hangs (TestRunner_DirectRetryPrompt_HangingCleanFilter): the attempt also leaves a new file that git does not track. The prompt names it and still says that the diff could not be read.
- buildRetryPrompt with an adopted commit and a removed part that has only a diff: the section is there.
- The tests of #7286 pass with no change of a text that they check.

If the runner does not accept a project path below the top in a test, call captureAttempt and buildRetryPrompt directly.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run RetryPrompt` passes; paste the output into the PR body.
- [ ] Read the diff before the untracked files -> the test with the clean filter that hangs fails
- [ ] Leave out --full-name of git ls-files --modified -> TestRunner_DirectRetryPrompt_ProjectBelowTheTop fails
- [ ] Join the names with the project path in dropExisting -> the test with the file in the folder build fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The folders .agent and .claude, and the excluded folders such as build, of a project below the top: isAgentStatePath and isExcluded know them only at the top of the repository, in the commit and in the reset too. The text of the prompt in each other mode.

## Refs

- #7286 (the code) · #6902 (report) · Navigator TASK-703 in this repo

## Refs

- B1 → https://github.com/qf-studio/pilot/issues/7285
- A1 → https://github.com/qf-studio/pilot/issues/7286
- A2 → https://github.com/qf-studio/pilot/issues/7298

- [#6902](https://github.com/qf-studio/pilot/issues/6902) (report, open) · [PR 7080](https://github.com/qf-studio/pilot/pull/7080) (merged 12-27 10:08Z)

---

**Last Updated**: 2026-12-27
