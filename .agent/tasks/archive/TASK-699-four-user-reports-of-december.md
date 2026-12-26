# TASK-699: Four user reports of December — the fix of a gate retry is in the pull request, all check runs are read, a GitHub outage is no code failure, and test files do not block parallel runs

**Status**: ✅ **COMPLETE, archived 12-26 15:12Z: released in v2.348.1 (12-26 15:05Z); the founder box runs it since 15:09Z. The reporter has an answer on #7194, #7226, #7187 and #7241, and the four issues are closed.** Before: ✅ **12-25 18:10Z: all seven tickets are merged and reviewed; the repair of the retry commit is #7254 ([PR 7256](https://github.com/qf-studio/pilot/pull/7256), 17:55Z). Each mutation makes a test fail. Open: the release of 12-26 (15:00Z), and then the answer to the reporter on #7194, #7226, #7187 and #7241. KNOWN LIMITS of PR 7256 (session decision, no ticket): in direct mode the last retry after a refused commit does not get the first gate error; a run whose edits are not kept can move the recovery ref of an earlier run; the kept commit has no edits below .agent and .claude and no new file of the exclude list; a git command that the system kills in the commit counts as a failure of the task and not as infra; a real move onto an untracked private file is committed as a deletion only; a cancel during the retry commit does not stop the next retry.** Before: 🚀 **12-25 16:38Z: all six tickets are merged and reviewed after the merge (#7245 by [PR 7252](https://github.com/qf-studio/pilot/pull/7252), #7250 by [PR 7253](https://github.com/qf-studio/pilot/pull/7253)); each mutation of the tickets makes a test fail. The review of PR 7252 found faults in the rules of its ticket: a commit that a hook refuses loses the work of the task, and the text of a hook can be read as a rate limit. One repair ticket is dispatched: [pilot#7254](https://github.com/qf-studio/pilot/issues/7254). Open: #7254, and the release of 12-26 (15:00Z), which should hold it. KNOWN LIMITS (session decision, no ticket): with more than about 35 failed or cancelled checks the fix ticket can lose the log of the real failure and the Telegram message can be too long; more than 1000 check runs give no verdict; in a gate retry a new file of the exclude list is not committed, a file that a gate wrote and git does not ignore is, and a session that leaves HEAD on a different branch commits there.** Before: 🚀 **12-25 15:12Z: four of six tickets are merged and reviewed after the merge: a GitHub outage in a step (#7243, [PR 7247](https://github.com/qf-studio/pilot/pull/7247)), file names with two dots (#7244, [PR 7248](https://github.com/qf-studio/pilot/pull/7248); studio-sdk#205), all check runs (studio-sdk#204). Each mutation of these tickets makes a test fail. studio-sdk v0.41.0 holds both SDK repairs; the ticket for this version in Pilot is dispatched as [pilot#7250](https://github.com/qf-studio/pilot/issues/7250). Open: #7245 (the edits of a gate retry) and #7250. None of the merged repairs is in v2.348.0. KNOWN LIMITS from the reviews (session decision, no ticket): (1) a step that prints a 5xx of gh, goes on, and then fails on a command with no output is read as an outage, and so is "HttpError: Bad Gateway" of an action that calls a different server: two re-runs before the merge, a hold after it; (2) with more than 100 check runs, a re-run of a check between the reads of two pages can hide one run until the next poll, and a short page ends the read also when total_count is higher; (3) a ticket that gives only the bare name of a file and a ticket that gives its full path do not wait for each other, and a file in a folder such as [id] is not seen, as for files with one dot before; base.tsconfig.json counts as two keys in the split of an epic.** Before: 🚀 **12-25: five tickets dispatched with the founder's go (`pilot` + `no-decompose`): the edits of a gate retry [pilot#7245](https://github.com/qf-studio/pilot/issues/7245), a GitHub outage in a step [pilot#7243](https://github.com/qf-studio/pilot/issues/7243), file names with two dots [pilot#7244](https://github.com/qf-studio/pilot/issues/7244) and [studio-sdk#205](https://github.com/qf-studio/studio-sdk/issues/205), all check runs [studio-sdk#204](https://github.com/qf-studio/studio-sdk/issues/204). Held: the ticket for the new SDK version in Pilot (it needs a studio-sdk version with #204 and #205).** Before: 📝 12-25: planned; each report is checked in the code on main and is correct.
**Created**: 2026-12-25
**Assignee**: Pilot

---

## Context

**Problem**:
A user of Pilot (scrappydog) filed four faults between 12-22 and 12-25. Two of them give a wrong result with no message: a pull request that says "gates passed" holds the code that failed them (#7194), and a green pull request is marked as failed (#7226). One closes a correct pull request after a short GitHub outage (#7187). One makes parallel runs almost useless in a TypeScript repository (#7241).

**Goal**:
The code that passed the gates is the code in the pull request. A green pull request is not failed or closed for a reason that is not in its code. Tickets for different directories run side by side also when they name test files.

**What the check of 12-25 found**:

1. #7194: the retry loop in `internal/executor/runner.go` runs the gates on the worktree and never commits what the retry session left. `preserveDirtyWorktreeAsWIP` in `internal/executor/git_freshness.go` already commits left work with `GitOperations.Commit`, but only when the branch has no commit at all.
2. #7226: the report names `ListCheckRuns` in `internal/adapters/github/client.go`, but no code calls that one. The CI monitor uses the client of the studio-sdk (pinned v0.39.6), which has the same fault, also on its main (after v0.40.1). So the repair is a ticket there, and then a new pinned version here. The ticket question found this; the first text of the ticket had the wrong file.
3. #7187: `classifyCheckFailure` knows four signatures. A wide match of "HTTP 503" would be wrong: a test suite that fails can print the same text.
4. #7241: both patterns in `internal/executor/scope.go` allow one dot in a file name. The skip of a match after a dot, which the report proposes, would lose a real root file such as vite.config.ts; a pattern that reads the whole name does not.

---

## Known Pitfalls & Patterns

- **PITFALL** (95%, ci-infra-failure-misclassified-as-code): GitHub gives the same conclusion for a real failure and for an outage. The classifier stays strict: a match needs the exact shape of the line (leg C1).
- **PITFALL** (90%, github-matching-refs-ignores-per-page-and-page): one GitHub route ignores `page`, and a page loop then reads the same page many times. The check-runs route does honor it; the loop also stops at a short page and at `total_count` (leg K1).
- **PITFALL** (95%, evidence-rerun-of-quality-gates-blows-task-budget-pr-create-on-dead-ctx): no gate is run again as evidence (each leg).

---

## Acceptance Criteria

- [x] After a gate retry whose session did not commit, the pushed branch holds the edits of the retry.
- [x] A pull request with more than 100 check runs gets its status from all of them.
- [x] A step that fails only because the GitHub API answers 5xx starts the re-run of the jobs, and the pull request stays open.
- [x] Two tickets that name test files of different directories run at the same time.

---

## Route

### Phase 1: The repairs
- [x] 1. The edits of a gate retry are committed before the gates run again, so the pull request holds the code that passed. (#7245)
- [x] 2. The GitHub client of the studio-sdk reads all check runs of a commit and not only the first 30. (qf-studio/studio-sdk#204)
- [x] 3. A short GitHub outage inside a workflow step starts a re-run and does not close the pull request. (#7243)
- [x] 4. A path such as Axis.test.tsx counts for its directory and not for the root of the repository. (#7244)
- [x] 5. The poller of the studio-sdk sees such a path too, so two tickets for one directory wait for each other. (qf-studio/studio-sdk#205)

### Phase 2: The new SDK in Pilot
- [x] 6. The studio-sdk gets a new version (v0.41.0). (operator, needs 2, 5)
- [x] 7. Pilot uses the new version, and a test proves that a check on page 2 counts. (#7250, needs 6)

- [x] 9. A commit that a hook refuses loses no work, and its text is not read as a rate limit. (#7254, needs 1)

### Phase 3: After the release
- [x] 8. The reporter gets the version on each of the four issues, and the issues are closed. (operator, needs 1, 3, 4, 7, 9)

### Waits for you
- [x] The dispatch of the five tickets.

---

## Out of Scope

- The words of the retry prompt and the reset in direct mode (#6902, PR 7080 of a contributor).
- The method ListCheckRuns of `internal/adapters/github/client.go`, which no code calls.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| When the edits of a retry are committed | after the gates pass (report); before the gates run again | before | The gates then test the commit that is pushed, and files that the passing gates write do not enter the pull request |
| What a 5xx match needs | any line with a 5xx text (report); the exact shape of each error line | the exact shape | A failing test suite can print "status code 503"; a wrong "infra" costs two re-runs of a real failure |
| How a file name with two dots is read | skip a match after a dot (report); read the whole name | the whole name | The skip loses a root file such as vite.config.ts, and two tickets for it would run at the same time |

---

## Verify

The commands are in the Acceptance section of each leg.

---

## Done

- [x] The five tickets and the version ticket are merged and reviewed after the merge.
- [x] A release holds them, and the four issues have an answer.

---

## Legs

### LEG E1 — repo: qf-studio/pilot — title: fix(executor): the edits of a quality-gate retry are committed before the gates run again — the code that passed the gates is the code in the pull request

probe: present qf-studio/pilot func[[:space:]]\(r[[:space:]]\*Runner\)[[:space:]]buildRetryPrompt\(
probe: absent  qf-studio/pilot func[[:space:]].*commitRetryEdits\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It repairs the report #7194.

When a quality gate fails, the loop in `internal/executor/runner.go` calls the backend again with the prompt of buildRetryPrompt (`internal/executor/prompt_builder.go`) and then runs the gates on the worktree. When the session of the retry edits files and does not commit them, the gates test these edits and pass, but the branch still holds only the commit that failed. Pilot pushes that commit, opens the pull request, and removes the worktree with the fix.

`GitOperations.Commit` in `internal/executor/git.go` gives each changed path to git add. It fails when a file is deleted in the index (git rm): git add then says that the path matches no file. stageAndAmendCommit in `internal/executor/lint.go` stages in a different way, with git add -A and a reset of the new excluded paths, for exactly this reason.

## Scope

1. A new method on Runner, commitRetryEdits, is called in the quality-gate loop after the retry call of the backend returned with no error and before the next gate run. It applies when git is not nil, task.Branch is not empty, task.CreatePR is true and task.DirectCommit is false; in each other case nothing changes. It applies in worktree mode and in direct mode.
2. It stages with git add -A and then takes two groups of paths out of the index again (git reset of these paths to HEAD): the new paths for which isExcluded is true (unstageNewExcludedPaths), and each path below .agent and .claude, new or tracked. A change of a different tracked excluded file, for example package-lock.json, stays in the commit, because the gates tested it. The second group is stricter than stageAndAmendCommit: Pilot copies the .agent folder of the clone into the worktree, so tracked files there can differ with no edit of the session. A rename (found with -M) with exactly one side below .agent or .claude stays complete in the index, so that no move is committed as a deletion only. Use the parts of stageAndAmendCommit where they fit and keep its behaviour. Do not use GitOperations.Commit. When the index is equal to HEAD, there is no new commit and the run goes on as today. Else it makes a commit with a message that names the task and the attempt, for example "fix(GH-12): quality gate retry 1".
3. The context of these git commands is new, not the context of the attempt, with the limit finalizeGitTimeout for all of them; it keeps the values of the context of the run (context.WithoutCancel). Each git command of points 2 and 5, git add too, runs in its own process group (configureProcessGroup), and at the limit the whole group gets SIGTERM (killProcessGroup as cmd.Cancel), on which git removes its lock files; after the wait delay the whole group gets SIGKILL, so that a hook or a clean filter that hangs, and its children, end too. An exec.ErrWaitDelay after git ended with exit code 0 is a success: only a child of a hook still held the output. A command as the agent user already has its own group and its own kill; do not change it.
4. In the cases of point 1, after each retry, with or without a new commit, result.CommitSHA is the full SHA of HEAD (GetCurrentCommitSHA). Today it is the last SHA that was read from the output of the session, and that one is old when Pilot made a commit after it. When HEAD cannot be read, keep the value of today and log a warning. In each other case, for example a subtask with an empty branch, result.CommitSHA is set as today: a HEAD that is only the base would look like a delivered commit.
5. When the commit fails for a different reason, the task fails at once: no further gate run, no push, no pull request. The error says that the edits of the quality-gate retry could not be committed, lists the changed paths (at most 20, from git status) and holds the git error. Use the same failure steps as the case "failed to reset to pre-attempt state" in that loop (alert, webhook, recorder), with the category "commit_failed".
6. In buildRetryPrompt add one sentence before "Work autonomously.": commit the fix before the end. Change no other word of the prompt: an open pull request of a contributor edits the rest.

### What ends it
- The commit of the retry edits: git ends it, or the limit finalizeGitTimeout (5 minutes), for example when a pre-commit hook of the repository hangs. The run waits for it. At the limit the process group gets SIGTERM and then SIGKILL, the wait delay of configureProcessGroup ends a wait on an output pipe that a child still holds, and the task fails with the error of point 5.
- The retry loop: no change; two retries at most.

## Tests

In `internal/executor/runner_retry_worktree_test.go`, beside TestRunner_QualityRetry_RunsInWorktree: a table test TestRunner_QualityRetry_CommitsEdits in worktree mode, with a real git repository and its remote, a fake backend whose first call commits, and a fake checker that fails first and then passes. The checks read the branch on the remote.

- The retry edits a tracked file and does not commit: the pushed branch holds the edit; result.CommitSHA and QualityGates.HeadSHA are the new commit.
- The retry adds a new file and does not commit: the pushed branch holds the file.
- The retry deletes a file with git rm, edits a different file and does not commit: the pushed branch holds both changes.
- The repository tracks a file below .agent, and it is different in the worktree before the retry: it is not in the commit of the retry, and when the retry commits its own fix there is no more commit.
- The retry edits package.json and the tracked package-lock.json and does not commit: the pushed branch holds both.
- The retry moves a tracked document into .agent with git mv and does not commit: the pushed branch holds both sides of the move.
- The retry commits its own fix: no more commit is made.
- The retry changes only a file below .claude: no more commit, and the task succeeds.
- The gates fail two times: the first retry commits itself, the second one does not: the pushed branch holds both, and result.CommitSHA is the head of the branch.
- A pre-commit hook of the repository refuses the commit of Pilot: the task fails, the error names the file, and nothing of the retry is pushed.
- A pre-commit hook that starts a child and hangs, with a short limit (make the limit a variable that the test can set): the task fails soon after the limit, the child is gone, and no index.lock is left.
- A post-commit hook that ends well and leaves a child that holds the output: the task goes on, and the pushed branch holds the edit.
- A task with an empty branch whose retry makes no commit: result.CommitSHA is as before.
- The new commit exists before the second gate run: the fake checker reads HEAD and the state of the tree in its second call.

One test for buildRetryPrompt: the text tells the agent to commit.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'QualityRetry|BuildRetryPrompt|StageAndAmend|Lint'` passes; paste the output into the PR body.
- [ ] Remove the call of commitRetryEdits -> the cases with a tracked file and with a new file fail
- [ ] Stage with the path list of GitOperations.Commit -> the case with git rm fails
- [ ] Take only new excluded paths out of the index -> the case with the tracked file below .agent fails
- [ ] Kill only git at the limit and not its group -> the case with the hook that hangs fails
- [ ] Commit after the gates pass in place of before they run -> the case that reads HEAD in the second gate run fails
- [ ] Keep result.CommitSHA from the output of the session -> the case with two retries fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The reset in direct mode and the other words of the retry prompt (#6902). Edits that the first session left with no commit when its gates pass with no retry. Files that a gate or the simplification step writes: a file that a failed gate run wrote, that git does not ignore and that is not in the exclude list of Pilot, enters the commit of the retry, as in the lint step and in preserveDirtyWorktreeAsWIP today. A new file of the exclude list, for example a first lock file, does not enter the commit, as in each commit of Pilot today. The path list of GitOperations.Commit for its other callers. The retry after a run with no commit at all.

### LEG C1 — repo: qf-studio/pilot — title: fix(autopilot): a GitHub API 5xx inside a workflow step is an infra failure — the jobs run again and the pull request stays open

probe: present qf-studio/pilot func[[:space:]]classifyCheckFailure\(
probe: absent  qf-studio/pilot func[[:space:]]githubAPIOutageOnly\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It repairs the report #7187.

A deploy job ran a step with actions/github-script that lists issues. GitHub answered 503, and the log of the step ended with this line, after the time stamp:

    ##[error]Unhandled error: HttpError: No server is currently available to service your request. Sorry about that. Please try resubmitting your request and contact us if the problem persists.

classifyCheckFailure in `internal/autopilot/failure_class.go` knows four signatures and none fits, so the class was "code". Autopilot closed a pull request whose tests all passed and filed a fix issue. The infra class starts maybeRetryInfraFailure in `internal/autopilot/controller.go`: at most two re-runs of the failed jobs for one commit, and after them the path of today.

A wide match of "503" or "status code 5xx" is wrong: a test suite that fails can print the same words about its own server.

## Scope

1. A new function githubAPIOutageOnly(logs) in `internal/autopilot/failure_class.go`. It looks at each line of the log that holds the marker ##[error]. It returns true when there is at least one such line and each of them has one of these two shapes; one line with a different shape gives false.
   - Shape A, an action that calls the API: after the marker an optional "Unhandled error: ", then either "HttpError: " and one of "No server is currently available to service your request", "Service Unavailable", "Bad Gateway", "Gateway Time-out", "Gateway Timeout"; or, with no "HttpError: ", the first of these texts, which only GitHub writes. The text comes directly after the prefix.
   - Shape B, the gh program: the line is "##[error]Process completed with exit code N." and the line directly before it holds "HTTP 502", "HTTP 503" or "HTTP 504" and an address that starts with https://api.github.com/.
   Each line of a log can start with a time stamp of GitHub; ignore it, and also a carriage return at the end.
2. classifyCheckFailure takes this result as one more infra signature. Its other rules stay: an empty log is code, and a real annotation (realAnnotationRe) wins.
3. Correct the comment of classifyCheckFailure for the new signature. The signal for the log stays "prose".

### What ends it
- The re-runs: no change; maxInfraRerunBudget (two for one commit) ends them, and then the path of today follows.

## Tests

In `internal/autopilot/failure_class_test.go`, in the table of TestClassifyCheckFailure_TableDriven:

- infra: the two lines of the report, with and without time stamps; "##[error]HttpError: Bad Gateway"; a gh line "HTTP 502: Bad Gateway (https://api.github.com/graphql)" directly before the exit line.
- code: a jest log with "Request failed with status code 503" and the exit line; the line of the report together with "##[error]Process completed with exit code 1." of a test step; a gh line with HTTP 503 that has test output between it and the exit line; "##[error]HttpError: Not Found"; "HTTP 503" with an address of a different host before the exit line; the line of the report in a log that also has a Go annotation.

One test of the controller beside the present infra re-run tests in `internal/autopilot/controller_test.go`: a check with the log of the report -> the jobs run again, the pull request stays open, and no issue is created.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ -run 'ClassifyCheckFailure|Infra'` passes; paste the output into the PR body.
- [ ] Return true when one error line of several fits -> the case with the exit line of a test step fails
- [ ] Accept shape B with other lines between -> the case with test output between fails
- [ ] Remove the new signature -> the infra cases and the test of the controller fail
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A 5xx of a server that is not GitHub. The output of "gh api" and of curl, which has a different shape. A rate limit (403 or 429) inside a step. A re-run repeats each step of the failed job, also a deploy step: this is the behaviour of each infra re-run today. The number of re-runs. The Jev classifier.

### LEG S1 — repo: qf-studio/pilot — title: fix(executor): a file name with two dots counts for its directory — Axis.test.tsx is no root file, so tickets for different directories run side by side

probe: present qf-studio/pilot ^var[[:space:]]filePathPattern
probe: absent  qf-studio/pilot web/src/chart/Axis\.test\.ts[x]\"

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It repairs the report #7241.

filePathPattern and bareFilePattern in `internal/executor/scope.go` allow one dot in a file name. For web/src/chart/Axis.test.tsx the first one finds nothing, and the second one finds the tail test.tsx. ticketScope in `internal/executor/run_conflict.go` then gives the ticket the scope of the root of the repository, and the directory web/src/chart is lost. Two tickets that each name a test file share the root, so conflictsWithRunning refuses to run them at the same time. ExtractDirectoriesFromText has the same fault: its key is test.tsx.

## Scope

1. In `internal/executor/scope.go` both patterns accept more dots inside the file name: the name is one or more parts of word characters and hyphens with single dots between them, then a dot and one of the extensions of today. The list of extensions, the word boundaries and the part for the directories stay. Two dots in a row end a name.
2. The pattern reads the whole name, so the present check for "/" before a bare match skips the tail of a longer path. Do not add a skip for a match after a dot: a root file with two dots, for example vite.config.ts, must still count as a root file.
3. ExtractDirectoriesFromText then gives the full name (vite.config.ts) as the key of a bare file, and no longer the tail (config.ts). A name that rootConfigFilePattern also finds (vitest.config.ts) stays only the root key.
4. Correct the comments of both patterns, with one example with two dots.

## Tests

- TestTicketScope in `internal/executor/run_conflict_test.go`: web/src/chart/Axis.test.tsx gives web/src/chart only; server/src/mail/send.spec.ts gives server/src/mail; web/src/chart/Axis.module.css gives web/src/chart; a bare vite.config.ts gives the root key; "Edit internal/a/x.go. Then internal/b/y.go" gives both directories and nothing else.
- TestConflictsWithRunning: the two tickets of the report (Axis.tsx and Axis.test.tsx in one, send.ts and send.test.ts in the other) do not conflict; two tickets that name different test files of one directory conflict; two tickets that both name a bare vite.config.ts conflict.
- TestExtractDirectoriesFromText in `internal/executor/scope_test.go`: a path with two dots gives its directory and no key test.tsx; a bare Axis.test.tsx beside the full path of the same file gives only the directory; vitest.config.ts gives only the root key.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'TicketScope|ConflictsWithRunning|ExtractDirectories|IssuesOverlap|RootConfigFile|Verify|Epic|Decompos'` passes; paste the output into the PR body.
- [ ] Put filePathPattern back to one dot -> the cases with a path fail
- [ ] Skip a bare match that follows a dot and keep the old bareFilePattern -> the cases with vite.config.ts fail
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A root file that a ticket names only with ./ or ../ before it: ./version.go is not seen today, and ./vite.config.ts is then not seen either. An exception would read each import such as './theme.css' in a ticket as a root file. The copy of the pattern in the studio-sdk (its own ticket there). Directories with a dot in their name. File names with brackets or with an extension that is not in the list. The rule that a ticket with no known scope follows.

### LEG K1 — repo: qf-studio/studio-sdk — title: fix(github): ListCheckRuns reads all pages — a check run after the first 30 is not lost

probe: present qf-studio/studio-sdk func[[:space:]]\(c[[:space:]]\*Client\)[[:space:]]ListCheckRuns\(
probe: absent  qf-studio/studio-sdk check-runs\?per_pag[e]

## Context

This issue is for this repository (qf-studio/studio-sdk); the code is in the working tree. It is one half of the repair of a report to Pilot (qf-studio/pilot, issue 7226).

ListCheckRuns in `sdk/integrations/github/client.go` asks GitHub for the check runs of a commit with no per_page and reads one answer, so it gets 30 at most. On a commit with 36 finished check runs a required check was on page 2. The CI monitor of Pilot said "required check(s) never posted on this SHA" and failed a green pull request. A failed check on page 2 can be missed in the same way. ListPullRequests in the same file has a page loop to follow.

## Scope

1. ListCheckRuns asks with per_page=100 and page=1, 2, … and puts the runs of all pages in one CheckRunsResponse. It stops after a page with fewer than 100 runs or when it has total_count runs. TotalCount of the result is the total_count of the last page that was read. The signature stays.
2. An error on any page is the error of the whole call, not wrapped in a way that hides its status (the caller looks at a 403). No partial list is returned.
3. At most 10 pages are read. When page 10 is full and total_count says that there are more, return an error that names the commit and both numbers: a partial list could hide a failed check, and a caller must not merge on it.
4. Correct the comment of the method and each test that compares the full URL.

### What ends it
- The page loop: a short page, total_count, an error, or page 10. Each request has the time limit and the retries of doRequest as today. The caller waits for all pages.

## Tests

In `sdk/integrations/github/client_test.go`:

- 250 runs on three pages: all 250 come back, with exactly three requests, each with per_page=100.
- Exactly 100 runs with total_count 100: one request.
- An error 403 on page 2: an error of the same type and status as a 403 on page 1 gives, and no list.
- A total_count of 1500 with full pages: an error after 10 requests.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./sdk/integrations/github/ -run 'ListCheckRuns'` passes; paste the output into the PR body.
- [ ] Read only page 1 -> the test with 250 runs fails
- [ ] Return the runs of page 1 when page 2 gives an error -> the test with the 403 fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

GetCombinedStatus. The parameter filter of the check-runs route. The number of API calls for a commit with more than 100 check runs. A new version of the SDK.

### LEG K2 — repo: qf-studio/studio-sdk — title: fix(github): the poller sees a path whose file name has two dots — two issues that name test files of one directory wait for each other

probe: present qf-studio/studio-sdk ^var[[:space:]]filePathPattern
probe: absent  qf-studio/studio-sdk web/src/chart/Axis\.test\.ts[x]

## Context

This issue is for this repository (qf-studio/studio-sdk); the code is in the working tree. It belongs to a report to Pilot (qf-studio/pilot, issue 7241).

filePathPattern in `sdk/integrations/github/poller.go` allows one dot in a file name. It finds nothing in web/src/chart/Axis.test.tsx, so extractDirectoriesFromText gives no directory for such a path. Two issues that name only test files of one directory are then not held for each other and can run at the same time on the same files.

## Scope

1. The pattern accepts more dots inside the file name: the name is one or more parts of word characters and hyphens with single dots between them, then a dot and one of the extensions of today. The list of extensions, the word boundaries and the part for the directories stay. Two dots in a row end a name.
2. Correct the comment of the pattern, with one example with two dots.

## Tests

In a test file of the package `sdk/integrations/github`, a table for extractDirectoriesFromText: web/src/chart/Axis.test.tsx gives web/src/chart; server/src/mail/send.spec.ts gives server/src/mail; web/src/chart/Axis.module.css gives web/src/chart; "Edit internal/a/x.go. Then internal/b/y.go" gives internal/a and internal/b and nothing else; a bare Axis.test.tsx gives nothing, as today.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./sdk/integrations/github/ -run 'ExtractDirectories|Overlap'` passes; paste the output into the PR body.
- [ ] Put the pattern back to one dot -> the cases with two dots fail
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

Files of the root of a repository, which this poller does not see today. Directories with a dot in their name. A new version of the SDK.

### LEG E2 — repo: qf-studio/pilot — title: fix(executor): a refused commit of the gate retry edits loses no work — a second try for a hook that formats, the next retry reads the hook output, and the edits stay under a recovery ref

probe: present qf-studio/pilot func[[:space:]]\(r[[:space:]]\*Runner\)[[:space:]]commitRetryEdits\(
probe: absent  qf-studio/pilot func[[:space:]].*pinRetryEdits\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It follows #7245 (PR 7252), which is on main and in no release.

commitRetryEdits in `internal/executor/runner_retry_commit.go` commits what a quality-gate retry left uncommitted. The review after the merge found faults in the rules of that ticket:

- A pre-commit hook that formats files and ends with exit code 1 is common (the pre-commit framework does it). The first commit is refused, a second one would pass. Today the task fails at once, also when one more retry is left, and the cleanup deletes the worktree with the fix and the commits of the first session.
- The failure sets no result.Outcome. TerminalStatus in `internal/executor/runner.go` then searches the text of the error, which holds the output of the hook. A hook that prints "rate limit" makes the task rate_limited, and that stops the admission of all tasks.
- pathsToUnstage keeps a rename from outside into .agent complete. Git pairs any deleted file with a similar new file. Pilot copies untracked files of the .agent folder of the clone into the worktree, so a private file there can enter the pull request.
- buildRetryPrompt in `internal/executor/prompt_builder.go` tells each task to commit, also a local task, for which Pilot never commits.
- On a system that is not Unix, runGitInGroup replaces the kill of os/exec with a SIGTERM that has no effect there, so a git command that hangs never ends.

## Scope

1. When the commit is refused, the limit is not reached and the hook changed the working tree (it is different from the index that was staged), commitRetryEdits stages again and tries the commit one more time. Both tries are inside the one limit of today. When the second try reaches the limit, the error holds the output of the first refusal too.
2. When the commit still fails and one more retry is left (retryAttempt < maxAutoRetries), the task does not fail and the gates do not run. The next retry starts at once, in the same way as after a failed gate, and counts as one. In worktree mode it gets an own short prompt from a new function buildCommitRefusedPrompt and not buildRetryPrompt, which tells the agent to delete its work. The prompt says: the fix of the gates is in the working tree and is not tested yet, keep it; git refused its commit; repair only what the output names; commit and end. It holds the last 3000 characters of the error of the commit and the description of the task, and it goes through sanitizePromptReturn like the other prompts. In direct mode the reset before a retry removes the edits, so there the prompt is buildRetryPrompt, with these last 3000 characters as the feedback. The error text of the task (result.Error) holds at most the last 3000 characters of the output of git too.
3. When no retry is left, the task fails as today (category commit_failed) with two additions:
   - result.Outcome is OutcomeQualityGateFailed, so TerminalStatus gives "failed" and does not search the text.
   - A new method pinRetryEdits keeps the work before the cleanup: it commits the staged edits with no hooks (core.hooksPath set to an empty folder or /dev/null for this command, and --no-verify), and puts HEAD under a recovery ref with CreateRecoveryRef. It has a new limit, finalizeGitTimeout for all its commands together, and runs git with runGitInGroup. It pushes nothing to the remote. In an agent workspace CreateRecoveryRef takes the last hand-over commit of the run, which can be older; so hand the task branch over first (handOverBranch, setHandOver). After it, compare the commit of the ref with the new commit: only when they are equal does the error text name the ref as the place of the edits; else it says that the edits are not kept, and a warning is logged. In direct mode the task branch goes back to the HEAD from before this commit after the ref exists (ResetHardToCommit), so that the refused edits are not the base of the next run. When this commit fails, the ref is made for the HEAD of that moment, and a warning is logged. When the ref cannot be made, a warning is logged and the failure stays the same.
   - pinRetryEdits also runs when a retry that follows a refused commit ends with an error of the backend (a rate limit, a time limit, an API error), before that branch returns; its status and its error class stay as they are, and the error text gets the name of the ref at its end.
4. One time in a run, after Pilot prepared the worktree and before the first call of the backend, where commitRetryEdits applies, record the untracked files below .agent and .claude (git status with all untracked files, only these two folders). pathsToUnstage takes the target of a rename out of the index when it is in this record; the deletion of the other side stays. A rename to a target that is not in the record stays complete, as today. When the list cannot be read, no rename into the two folders is kept: both sides leave the index, and a warning is logged.
5. buildRetryPrompt leaves the sentence about the commit out for a task with LocalMode. Each other task keeps it: a subtask of a split ticket has no branch, and only its own session commits its work.
6. In runGitInGroup, the own group and the own cancel are set only on Unix. On other systems the default kill of os/exec stays, with a wait delay of 5 seconds.

### What ends it
- The two tries of the commit: git, or the limit finalizeGitTimeout (5 minutes) for both; the run waits for them. At the limit there is no second try, and point 2 or 3 follows.
- The retry loop: maxAutoRetries, two retries, as today; a refused commit uses one retry and never adds one.
- pinRetryEdits: git, or its limit of 5 minutes; then the task fails with a warning in the log. The run waits for it.
- A git command that hangs on a system that is not Unix: the default kill at the end of the context, and the wait delay for its output.

## Tests

In `internal/executor/runner_retry_worktree_test.go`, more cases of TestRunner_QualityRetry_CommitsEdits, with hooks as shell scripts as there:

- A hook that changes a file and ends with 1 the first time: the task succeeds with one retry, and the pushed branch holds the edit and the change of the hook.
- A hook that refuses the first retry until a second file exists; the second retry writes that file: the call of the backend after the refused commit has the output of the hook in its prompt and not the word DELETE, no gate ran between, and the pushed branch holds both files.
- A hook that always refuses, with two retries: the task fails with commit_failed, three calls of the backend in total, the recovery ref of the error exists in the clone and holds the edits and the commit of the first session, and nothing is pushed. Change the present case of a refused commit to this. The same case in direct mode: the task branch of the clone does not hold the refused edits after the run, and the recovery ref does.
- A hook that prints "rate limit" and refuses: TerminalStatus of the result is "failed".
- An untracked file .agent/private.md of the clone that is similar to docs/plan.md, and a retry that deletes docs/plan.md: the pushed branch has neither file. The present case with git mv into .agent still passes, also when the first session moved the file with a plain mv and left it with no commit.

- A refused commit, and then a backend call that fails with a rate limit: the terminal status is rate_limited as today, and the recovery ref holds the edits.

One test for buildRetryPrompt: a task with LocalMode has no sentence about a commit; a task with a branch and a subtask with no branch have it.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'QualityRetry|BuildRetryPrompt|TerminalStatus'` passes; paste the output into the PR body.
- [ ] Remove the second try -> the case with the hook that changes a file fails
- [ ] Fail at once when a retry is left -> the case with the second file fails
- [ ] Record the untracked files before the retry and not before the first session -> the case with the plain mv fails
- [ ] Leave result.Outcome empty -> the case with "rate limit" fails
- [ ] Remove the call of pinRetryEdits -> the case with the hook that always refuses fails
- [ ] Remove the reset after the pin in direct mode -> its case fails
- [ ] Keep each rename into .agent -> the case with private.md fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

New files of the exclude list and files that a gate wrote (named in #7245). A session that leaves HEAD on a different branch. A post-commit hook that runs in the foreground past the limit. A config key for the limit. The context of the task.failed webhook after the deadline of the task. The reset in direct mode.

### LEG B1 — repo: qf-studio/pilot — title: fix(autopilot): pin studio-sdk v0.41.0 — the CI monitor reads all check runs of a commit, so a green pull request with more than 30 is not failed

probe: present qf-studio/pilot studio-sdk[[:space:]]v0\.39\.6
probe: absent  qf-studio/pilot ^func[[:space:]]TestCIMonitor_RequiredCheckOnPageTwo

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It repairs the report #7226.

The CI monitor in `internal/autopilot/ci_monitor.go` calls ListCheckRuns of the studio-sdk client. The pinned version v0.39.6 reads only the first 30 check runs. A required check on page 2 then looks as if it never ran, and autopilot fails a green pull request. The studio-sdk v0.41.0 reads pages of 100, up to 10 pages, and gives an error and no partial list when a page fails or when there are more runs.

v0.41.0 also lets the poller see a path such as web/src/chart/Axis.test.tsx (#7241), passes the host logger to the pollers of five adapters, and gives the issue UUID in PRCreatedEvent.IssueID of Linear. Pilot does not read that field for Linear. The build and the tests of cmd/pilot, autopilot and the adapters pass with v0.41.0 (checked on 12-25).

## Scope

1. In `go.mod` and `go.sum`: studio-sdk v0.41.0, with go get and go mod tidy. No other module changes its version.
2. New tests in `internal/autopilot/ci_monitor_test.go`, whose names start with TestCIMonitor_RequiredCheckOnPageTwo and TestCIMonitor_UnlistedFailureOnPageTwo. Production code changes only when the new version needs it; say in the PR body what and why.

## Tests

A test server gives 120 check runs of one commit in two pages. It reads per_page and page from the query, with 30 and 1 when they are missing, as GitHub does.

- TestCIMonitor_RequiredCheckOnPageTwo: all runs passed, and the one required check is the last of the 120. The status is success, and there is no required-checks config mismatch, also after the grace time.
- TestCIMonitor_UnlistedFailureOnPageTwo: the required check on page 1 passed, and a check on page 2 that is not in the required list failed. The status is failure.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ -run 'CIMonitor|CheckRuns|RequiredCheck'` passes; paste the output into the PR body.
- [ ] `go test -count=1 ./cmd/pilot/ -run 'Linear|Poller|SDK|Adapter'` passes; paste the output into the PR body.
- [ ] Pin v0.39.6 again -> both new tests fail
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The method ListCheckRuns in `internal/adapters/github/client.go`, which no code calls. The combined status route. The use of the new close reasons and of the Forgejo client. A re-run of a check between the reads of two pages: the next poll reads the new state.

## Refs

- Reports: #7194, #7226, #7187, #7241 (user issues, 12-22 to 12-25). Related: #6902 and PR 7080.

---

**Last Updated**: 2026-12-25

## Refs

- C1 → https://github.com/qf-studio/pilot/issues/7243
- S1 → https://github.com/qf-studio/pilot/issues/7244
- K1 → https://github.com/qf-studio/studio-sdk/issues/204
- K2 → https://github.com/qf-studio/studio-sdk/issues/205
- E1 → https://github.com/qf-studio/pilot/issues/7245
- B1 → https://github.com/qf-studio/pilot/issues/7250
- E2 → https://github.com/qf-studio/pilot/issues/7254
