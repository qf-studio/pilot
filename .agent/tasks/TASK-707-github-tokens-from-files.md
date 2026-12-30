# TASK-707: GitHub tokens from files — Pilot works with tokens of one hour that an external process writes, with no app key on the host and no restart

**Status**: 🚀 **12-30 11:16Z: all eight tickets are DISPATCHED (`pilot` + `no-decompose`): [#7325](https://github.com/qf-studio/pilot/issues/7325) (token file), [#7326](https://github.com/qf-studio/pilot/issues/7326) (refused workflow push), [#7327](https://github.com/qf-studio/pilot/issues/7327) (read token of the agent), [#7328](https://github.com/qf-studio/pilot/issues/7328) (review wait), [#7329](https://github.com/qf-studio/pilot/issues/7329) (git and gh), [#7330](https://github.com/qf-studio/pilot/issues/7330) (own login), [#7331](https://github.com/qf-studio/pilot/issues/7331) (hold without a fresh token), [#7332](https://github.com/qf-studio/pilot/issues/7332) (other commands, documentation). The founder confirmed the four decisions and the dispatch on 12-30. Three rounds of the ticket question: 17 points, 15 repaired, two named as known limits. The numbers are with the session of the external process; the final key names and the release number go there after the release.**
**Created**: 2026-12-30
**Assignee**: Pilot

---

## Context

**Problem**:
A host can get its GitHub access from an external process that writes tokens valid for one hour to files. Pilot cannot use such files. It knows a fixed token, GITHUB_TOKEN, the login of the gh CLI, or a GitHub App whose private key is on the host. A token that changes each half hour stops the poller, the pull requests and the merges, until a restart.

**Goal**:
Pilot reads its GitHub tokens from files, follows each new token with no restart, and never uses another login when a token file is configured. The agent gets a token that can only read. When no fresh token comes, Pilot holds its deliveries and starts no new work until one is there.

**The contract of the files** (agreed 2026-12-28, confirmed 2026-12-30):
- One write token file for the daemon, which covers the watched repositories. One read token file for each repository, for the agent.
- JSON with `token` and `expires_at` (RFC 3339). Owner is the daemon user, mode 0400, in a directory with mode 0700.
- The writer replaces a file with a rename, about every 30 minutes, with a new token. So the path is opened at each read.
- Below 20 minutes of validity: no new push and no merge; wait for a fresh file.
- No other login takes the place of the file. Without the new keys everything stays as it is today.

**Key names**: `adapters.github.token_file`, `adapters.github.read_token_dir` (files `<owner>__<repo>.json`, lower case), `adapters.github.bot_login`.

---

## Known Pitfalls & Patterns

- **PITFALL** (90%, research 12-28): a check "is the token empty" at the start switches autopilot and the poller off for the life of the process. Leg A1 asks "is a source configured".
- **PITFALL** (90%, research 12-28): the git and gh providers are installed in polling mode only, and an error falls back to the login of the host. Leg A2 closes both.
- **PITFALL** (85%, research 12-28): a merge that waits for a review uses the merge attempts and ends as failed at 5. Leg A5.
- **PATTERN** (90%): the token function with its invalidate hook is the one seam of both GitHub clients. No change of studio-sdk is needed.
- **LEARNING** (95%, mem-375): a ticket names each reader of the state that it changes, and what happens to the work when a step fails.
- **PITFALL** (95%, auto-preserve-push-then-rewrite-non-ff-infra-repick-loop): a refused push with status infra starts new model runs. Leg A7 ends such a run at once.

---

## Acceptance Criteria

- [ ] With a token file, polling, pull requests, merges, git and gh follow each new token with no restart.
- [ ] A missing or expired file at the start switches nothing off for the life of the process.
- [ ] No command and no request uses another login when a token file is configured.
- [ ] A config with a token file and no agent user does not load, and one error names both keys.
- [ ] The agent never sees the token that can write.
- [ ] `/ready` shows `github: false` while the write token is expired or unreadable, and true again after a fresh file.
- [ ] A pull request that waits for a required review stays open, uses no merge attempt, and merges after the approval.
- [ ] A push that GitHub refuses because of a workflow file ends the run with one readable reason and no retry.
- [ ] A host with none of the new keys behaves as before, except for the wait for a review and the refused workflow push, which are for each host.

---

## Route

### Phase 1: The base
- [ ] 1. Pilot reads its write token from a file and follows each new one with no restart. (#7325)
- [ ] 2. A pull request that waits for a required review waits, and merges after the approval. (#7328)
- [ ] 3. A push with a refused workflow change ends with a readable reason and no retry loop. (#7326)

### Phase 2: Each user of a token
- [ ] 4. The git and gh commands of the daemon use the file and never another login. (#7329, needs 1)
- [ ] 5. The agent gets a token that can only read, for its own repository. (#7327, needs 1)
- [ ] 6. Pilot knows its own login from the config. (#7330, needs 1, 2)

### Phase 3: No fresh token
- [ ] 7. Pilot holds deliveries and starts no new work while no fresh token is there. (#7331, needs 4, 6)

### Phase 4: The other commands
- [ ] 8. The doctor, the single commands and the documentation know the token file. (#7332, needs 4)

### After the release
- [ ] 9. The final key names and the release number go to the session of the external process. (operator, needs 7, 8)

### Waits for you
- [x] The four decisions and the go for the dispatch.

---

## Out of Scope

- A change of `.github/workflows` by Pilot on hosts whose token has no permission for it (founder, 12-30: not in the first version).
- A new delivery of finished commits without a new model run. The engine has no such path today. When no fresh token comes until the token is expired and the wait of leg A8 ends, the commits stay under the recovery ref, and the next run does the work again.
- The GitHub App block (`adapters.github.app`). Its fallback stays as it is.
- GitHub Enterprise hosts, GitLab and the other trackers: no change. A clone with an SSH address keeps its key.
- Sequential mode: a pull request that waits for a review holds the lane up to pr_timeout, and the hold of a scope ends at the same limit. Known limit, no ticket.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Read token for the agent (founder, 12-30; lifts the decision of 11-30 in TASK-662 for hosts with token files) | none; the write token; a read token | a read token | The agent needs the repository and its issues. Each credential that can write stays with the daemon |
| Token file with no agent user (founder, 12-30) | warn; refuse | refuse | A process of the same user can read the write token |
| Required review (founder, 12-30) | GitHub auto-merge; wait and merge | wait and merge | Auto-merge passes the gates of the daemon |
| Where the refusal lives | the start of the daemon; the check of the config | the check of the config | It covers each command that runs an agent, and it is in the same release as the file |
| A token beside a token file | config error; the file wins | the file wins | The example config sets `token` from GITHUB_TOKEN, so an error would hit a normal config |
| How a review wait is found | the text of the refusal; ask GitHub for reviewDecision after a refused merge | reviewDecision | The text is not stable, and a refused merge of a token that may pass the protection never happens |
| The wait before a push | no limit; the end of the token; 10 minutes | 10 minutes | It fits in the time budget of the end of a run. A token that still has minutes left is good enough for one push |
| Number of tickets | six (research 12-28); eight | eight | The refused workflow push and the hold of deliveries were in no ticket, and they are two separate concerns |

---

## Verify

The commands are in the Acceptance section of each leg.

---

## Done

- [ ] All eight tickets are merged and reviewed after the merge.
- [ ] A release holds them.
- [ ] A test host ran for more than two rotations with no restart, with one ticket from pick-up to merge.

---

## Legs

### LEG A1 — repo: qf-studio/pilot — title: feat(github): Pilot reads its GitHub token from a file that an external process replaces — no restart, no other login, and no start without a separate agent user

probe: present qf-studio/pilot func[[:space:]]resolveGitHubToken\(
probe: present qf-studio/pilot func[[:space:]]invalidateGitHubAppToken\(
probe: absent  qf-studio/pilot func[[:space:]]NewFileTokenSource\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

An external process on the host writes a GitHub token that is valid for one hour to a file and replaces the file with a rename about every 30 minutes. Pilot cannot use it. resolveGitHubToken in `cmd/pilot/main.go` knows a GitHub App, the config token, GITHUB_TOKEN and the gh CLI. Both GitHub clients (newGitHubClient and newGitHubSDKClient) already ask for the token at each request, so a file fits there.

Two things are in the way. Several places ask at the start "is the token empty" and then switch a feature off for the life of the process. And verifySDKGithubToken in `cmd/pilot/poller_github.go` switches the poller off after one 401.

## Scope

1. Two new keys in Config of `internal/adapters/github/types.go`: TokenFile (`token_file`) and ReadTokenDir (`read_token_dir`). This issue uses the second one only in the config check.
2. The config check, in Validate of `internal/config/config.go` beside the check of the App block. Each case is an error that names the keys:
   - token_file or read_token_dir is not an absolute path;
   - token_file together with the app block;
   - read_token_dir without token_file;
   - token_file while executor.claude_code.run_as_user is empty after a trim, or while the executor type is not claude-code (an empty type is claude-code). This is ONE error that names adapters.github.token_file and executor.claude_code.run_as_user, because an agent with the user of the daemon can read the file.
   A token beside token_file is no error: the file wins, because the example config sets token from GITHUB_TOKEN.
3. A new file, plain text internal/adapters/github/filetoken.go, with NewFileTokenSource(path) and a method Read that returns the token, its expiry and an error:
   - it opens the path at each call and keeps no file open, because the writer renames a new file over it;
   - the path must be a regular file (check before the open, so that a pipe cannot block), and at most 16 KiB are read;
   - the content is JSON with token and expires_at (RFC 3339); unknown fields are ignored;
   - it is an error when the file is missing, is unreadable, is no JSON, has no token, has a token with white space or a control character, has no expires_at, or has an expires_at that is not in the future;
   - each error matches one exported value ErrTokenFile through errors.Is, names the path and the cause, and never holds a part of the content, also not the text of the JSON decoder.
4. In `cmd/pilot/main.go`:
   - resolveGitHubToken returns early when token_file is set: the token of the file, or an empty token, and in both cases a new source value "token file (adapters.github.token_file)". It never goes on to the config token, GITHUB_TOKEN or the gh CLI. A failed read is one Error line when the cause changes, not one for each call, and one Info line when the file is good again;
   - githubTokenFunc returns the error of the file when token_file is set;
   - invalidateGitHubAppToken returns a function that does nothing when token_file is set, so that both clients read the file again and retry once after a 401;
   - a new function githubTokenConfigured(cfg) is true when token_file is set, without a read, and else when resolveGitHubToken gives a token. Use it for each check that decides if a feature exists: buildCommsIssueCreator, the autopilot blocks of gateway mode and of polling mode, the wiring of the review webhook (GH-2080), the merge waiter with the label cleaner, buildAdapterVerifiers in `cmd/pilot/adapter_preflight.go`, and the checks in `cmd/pilot/handlers.go`, `cmd/pilot/review_merge.go` and `cmd/pilot/secretalerts.go`.
5. verifySDKGithubToken returns true when the source is the token file, also after a 401. The Error line and the alert stay; the fix text for this source says that the next file ends the fault, not a restart. The same text goes into validateGitHubToken.
6. Redaction. Each new token of the file must be masked in logs, rows and recordings. RegisterSecretValues in `internal/executor/secretpatterns/patterns.go` keeps each value for ever, and a new token comes 48 times a day. Add RegisterRotatingSecretValue(name, value) there: it holds the last four values of a name with their encoded forms and drops older ones, but never a value that RegisterSecretValues or another name holds. Call it with each token that a read returns, before the token is used.
7. Add token_file and read_token_dir to notSecretConfigKeys in `cmd/pilot/secret_values.go`. Their names match the pattern for secrets, but they hold a path. Without this the path is masked in the very error that must name it.
8. Describe the two keys in `configs/pilot.example.yaml` beside the app block, as comments, with the format of the file and the need for run_as_user.

### Who reads this state
- `/ready` runs the GitHub verifier. With token_file set the verifier is always registered, so github is false and the status is 503 while the file is missing, unreadable or expired, and it is true again after a good file. This is the behaviour of each other adapter with a dead token.
- The source value goes into logs and alerts only.

### What ends it
- A read of the file: the end of the file or 16 KiB. It waits for nothing.
- A missing or expired file: the next good file. Requests fail until then, the poller tries again at its interval, and nothing is switched off.
- The retry after a 401: one retry, as today.

## Tests

- A table test TestFileTokenSource for each case of point 3, with a check that no error text holds the token or the content.
- TestFileTokenSource_FollowsRename: a second file renamed over the first one gives the new token on the next read.
- TestGitHubTokenFile in the package of the command: no fallback with GITHUB_TOKEN set; the features of point 4 exist although the file is missing; the clients send the new token after a rename; one retry after a 401 with a new file; the poller check returns true after a 401; the verifier goes from false to true.
- TestValidate_GitHubTokenFile for each case of point 2.
- TestGitHubTokenFile_PathIsNoSecret: the values that are registered from a config with both keys do not hold the paths.
- TestRegisterRotatingSecretValue: the fifth value drops the first, and a value that is also registered as fixed stays masked.
- The present tests of the resolver, of the poller and of the preflight stay as they are.

## Acceptance

- [ ] `go test -race ./internal/adapters/github/ -run TestFileTokenSource` passes; paste the output into the PR body.
- [ ] `go test -race ./cmd/pilot/ -run TestGitHubTokenFile` passes; paste the output into the PR body.
- [ ] `go test -race ./internal/config/ -run TestValidate_GitHubTokenFile` passes; paste the output into the PR body.
- [ ] `go test -race ./internal/executor/secretpatterns/ -run TestRegisterRotatingSecretValue` passes; paste the output into the PR body.
- [ ] Let resolveGitHubToken go on to GITHUB_TOKEN after a failed read -> TestGitHubTokenFile fails
- [ ] Keep the file open between two reads -> TestFileTokenSource_FollowsRename fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The git and gh commands of the daemon, the token of the agent, bot_login, the doctor and the static clients of `cmd/pilot/commands.go` have their own issues. A host with an App block or a fixed token does not change. The writer of the file is not part of this repository.

## Refs

- Navigator TASK-707 in this repository

### LEG A5 — repo: qf-studio/pilot — title: fix(autopilot): a pull request that needs a review waits for it and then merges — no used merge attempt, no failed state and no deadlock alert

probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Controller\)[[:space:]]handleMerging\(
probe: absent  qf-studio/pilot func[[:space:]]TestHandleMerging_ReviewWait

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

When the protection of a branch asks for a review, GitHub refuses the merge until a person approves. handleMerging in `internal/autopilot/controller.go` counts each refusal in MergeAttempts and returns an error, so the pull request also gets a strike of the circuit breaker. At MaxMergeAttempts (5) it goes to StageFailed and asks for a person. A review that takes a day thus ends as a failure.

A draft, and a pull request with requested changes, are already held in handleMerging with a plain return and no attempt (GH-5263). The wait for a review must work the same way.

## Scope

1. A new field ReviewWait (bool) on PRState in `internal/autopilot/types.go`, in memory only, copied in snapshot. No column in the store: after a restart one refused merge sets it again.
2. In handleMerging, after a merge error that is not ErrMergeHeadMoved and not a conflict, and before the check of MaxMergeAttempts, look at the kind of the error. Only when GitHub itself refused the merge request with status 405 (errors.As with APIError of `internal/adapters/github/client.go`) ask for reviewDecision of the pull request with ExecuteGraphQL of the client that the controller has. A server error, a failed CI read before the merge, a 403 and an error without a status count as today, so that a token that may pass the protection never waits because of a short fault. On REVIEW_REQUIRED or CHANGES_REQUESTED:
   - take the counted attempt back, set ReviewWait and return nil. Set RebaseAttempts to 0 when the pull request has no conflict at this point: the last repair worked. The counter resets only at a merge today, and a review of many days would else reach MaxRebaseAttempts with repairs that all worked;
   - write one Info line, and one comment on the pull request that says that Pilot waits for a required review and merges after the approval. The comment has a hidden marker; list the comments first, as postMisconfigComment in `internal/autopilot/auto_merger.go` does, so that a restart does not post a second one. When the list cannot be read, post nothing at this tick and try again at the next one.
   Any other answer, null, or a failed query: go on as today.
3. While ReviewWait is set, handleMerging asks for reviewDecision directly before the place that counts the attempt. All present checks (platform breaker, moved head, draft, requested changes, CI, base branch, stack) run first. On REVIEW_REQUIRED or CHANGES_REQUESTED, or when the query fails: return nil with no attempt. On any other answer: clear ReviewWait and go on to the merge in the same tick.
   During the wait no merge is tried, so nothing else would find a conflict. Before the query, when the pull request that handleMerging read at the start of the tick has a conflict (isMergeConflict), clear ReviewWait and call handleMergeConflict, as a refused merge does. The reviewer then sees the repaired head.
   reviewDecision does not say if the token may pass the protection, and GitHub also answers 405 for a short time after another merge. So once in 30 minutes of the wait, try the merge anyway: a success ends the wait, and a refusal with 405 takes the attempt back and the wait goes on. The time of the last try is in memory only, beside ReviewWait. A refusal with 405 in the wait posts no second comment.
4. Do not ask before the first merge of a pull request. A token that may pass the protection merges today and must still do so.
5. In `internal/autopilot/metrics_alerter.go`, a pull request in the review wait (StageMerging with ReviewWait) is no deadlock. When each active pull request is in that wait, restart the progress clock as it is done with no active pull request. With another active pull request the clock runs as today, and the alert names that other one, not the waiting one.
6. In `docs/content/features/autopilot.mdx`, one paragraph: Pilot waits for a required review with no time limit, then checks CI again and merges; it does not use the auto-merge of GitHub; in sequential mode the lane goes on after pr_timeout.

### Who reads this state
- A new commit moves the pull request to waiting_ci through headMovedBackToWaitingCI, as today; a ReviewWait that is still set then costs one query at the next merge.
- An approval that is dismissed before the merge: the next refused merge or the next query gives REVIEW_REQUIRED again.
- A merge that GitHub refuses with 405 for a second reason too, for example a missing check, while the review is missing: the pull request waits. After the approval the other reason counts attempts as today.

### What ends it
- The wait for a review: the approval, a new commit, the close of the pull request, or a merge by a person. It has no time limit, because a review is work of a person. Nothing blocks: each tick returns at once, and the other pull requests go on.
- The try in the wait: one request in 30 minutes; a refusal with 405 costs no attempt. Each other error counts as today.
- The query: the deadline of the stage. A failed query during the wait holds the merge for one tick.
- MaxMergeAttempts: no change for each other cause.

## Tests

In a new test file of the autopilot package, with a fake GitHub server:

- TestHandleMerging_ReviewWait, a table: REVIEW_REQUIRED and CHANGES_REQUESTED hold (attempts as before, no strike, stage merging, one comment after three ticks); null, APPROVED and a failed query count as today; a 502, a 403 and a failed CI read before the merge count as today with no query; a refused merge at the cap with no review reason still ends in StageFailed.
- TestHandleMerging_ReviewWait_MergesAfterApproval: refused, waits for more ticks than MaxMergeAttempts, approved, merged at the next tick with the head sha.
- TestHandleMerging_ReviewWait_Conflict: the main branch moves during the wait, and the conflict is handled at the next tick, before an approval. More good repairs than MaxRebaseAttempts, each followed by the wait, do not end in StageFailed; repairs that fail one after the other still do.
- TestHandleMerging_ReviewWait_TriesAgain: refused once with 405 and REVIEW_REQUIRED, then GitHub takes the merge although reviewDecision stays REVIEW_REQUIRED: merged after 30 minutes, not before.
- TestHandleMerging_ReviewWait_NoQueryBeforeFirstMerge.
- TestMetricsAlerter_ReviewWait: no deadlock alert after two hours with only waiting pull requests; an alert with one more stuck pull request, which it names.

## Acceptance

- [ ] `go test -race ./internal/autopilot/ -run TestHandleMerging_ReviewWait` passes; paste the output into the PR body.
- [ ] `go test -race ./internal/autopilot/ -run TestMetricsAlerter_ReviewWait` passes; paste the output into the PR body.
- [ ] Do not take the attempt back on REVIEW_REQUIRED -> TestHandleMerging_ReviewWait fails
- [ ] Ask for reviewDecision before the first merge -> TestHandleMerging_ReviewWait_NoQueryBeforeFirstMerge fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The auto-merge and the merge queue of GitHub. The release of the lane and of the scope hold after pr_timeout: it stays, and the documentation names it. A protection rule that GitHub does not show in reviewDecision ends at the cap of attempts as today.

## Refs

- #5263 (the hold for a draft and for requested changes) · Navigator TASK-707 in this repository

### LEG A7 — repo: qf-studio/pilot — title: fix(executor): a push that GitHub refuses because of a workflow file ends the run with a clear reason — one push, no new model run

probe: present qf-studio/pilot func[[:space:]]refusalComment\(
probe: present qf-studio/pilot var[[:space:]]ErrPushRefused
probe: absent  qf-studio/pilot type[[:space:]]WorkflowPushError

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

GitHub refuses a push that adds or changes a file in `.github/workflows` when the token has no permission for workflows. Git then prints a line like this one: "refusing to allow a GitHub App to create or update workflow .github/workflows/ci.yml without workflows permission". For a personal token and an OAuth app the words are the same after "refusing to allow". This text is knowledge about GitHub; nothing in this repository reads it today.

Today the push of a task branch runs three times. Then the run ends as infra, and the dispatcher starts a new model run that makes the same change and meets the same refusal. In direct-commit mode the run ends as failed. No text tells a person what to do.

The refusal of the secret gate already has the right end: an error that matches ErrPushRefused gets no retry, and failPushRefused in `internal/executor/secret_gate.go` parks the task as needs_human, with a recovery ref and one comment.

## Scope

1. A new error type WorkflowPushError in the executor package. Its method Is returns true for secretpatterns.ErrPushRefused. Its text is "push refused: " and then one line: GitHub does not let this token create or change the workflow file, with the path of the file when the output names one. The raw output of git is not in the text.
2. One function that makes this error from the output of git, with a match on one line of the output: "refusing to allow", then "to create or update workflow". Letter case does not matter. Both parts must be on the same line and in this order, so that the name of a branch or a file does not match.
3. Use it at each push of `internal/executor/git.go` that reads the output of git: Push, PushForceWithLease, pushHandOver and PushToMain. Any other output keeps its present error.
4. refusalComment gets its own text for this error, found with errors.As. It says: the change holds a workflow file; the token of Pilot has no permission for workflows; nothing was pushed (and no PR was opened, by the rule that is there); then the two ways out: give the token the permission for workflows, or add the workflow change by hand and take it out of the ticket; then clear the label to let Pilot retry. It does not say that a secret was found or that something must be rotated. The line with the recovery ref stays.
5. In `docs/content/guides/troubleshooting.mdx`, one short entry with the reason and the two ways out.

### Who reads this state
- Each caller that asks IsPushRefused gets the end of the secret refusal: pushTaskBranch, pushDirectCommit, holdPushedBranch, pushAndCreatePRAfterTimeout, finalizeEpicBranchPR and the parent of a decomposed task. Check each one: none of them may use a text that says that the secret gate refused the commits.
- The dispatcher reads the outcome needs_human and does not start the task again until a person clears the label of the GitHub issue.
- pushFailureForgiven and pushNeverForgiven: a refused workflow push must never count as a success, also when the remote branch exists.
- A task from another tracker, or with no issue number, gets no GitHub comment, as today; its row has the reason.

### What ends it
- The retry of the push: this error ends it after the first push.
- The hold: a person clears the label. A run after that with the same token and the same change ends the same way, with one more comment.

## Tests

- TestWorkflowPushError, a table with the three texts of GitHub (GitHub App, personal access token, OAuth app), a branch with the name refusing-to-allow-workflow and a plain non-fast-forward text; only the first three match.
- TestPushRefused_Workflow with a real local repository whose remote has a hook that prints the text and refuses: one push, outcome needs_human, a recovery ref, one comment without the word secret, for a task branch, for direct commit and for a repair of an open pull request.
- The present tests with push_refused in their file names stay as they are.

## Acceptance

- [ ] `go test -race ./internal/executor/ -run TestWorkflowPushError` passes; paste the output into the PR body.
- [ ] `go test -race ./internal/executor/ -run TestPushRefused_Workflow` passes; paste the output into the PR body.
- [ ] Remove the method Is of WorkflowPushError -> TestPushRefused_Workflow fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A task from another tracker that ends as needs_human: no probe starts it again after a new label, for a refused secret and for each other hold too. This is a limit of today, and this issue does not change it. A warning before the run that the ticket needs a workflow file. An update of a branch through the API of GitHub that brings a workflow change from the main branch: autopilot reports its error as today. A check of the permissions of the token at the start.

## Refs

- #6272 (the end of a refused push) · Navigator TASK-707 in this repository

### LEG A2 — repo: qf-studio/pilot — title: feat(executor): git and gh of the daemon use the token file on each start path — and stop with an error in place of another login

probe: present qf-studio/pilot func[[:space:]]withGitCredentials\(
probe: present qf-studio/pilot func[[:space:]]installAgentReadTokenProvider\(
probe: absent  qf-studio/pilot func[[:space:]]installDaemonGitHubCredentials\(

Depends on: #{{A1}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

The first issue of this task lets Pilot read its GitHub token from a file (`adapters.github.token_file`). The git and gh commands of the daemon do not use it yet:

- SetGitCredentialProvider and SetGhCredentialProvider are called only in runPollingMode of `cmd/pilot/main.go`, and only for a GitHub App. Gateway mode, pilot task, pilot github run, the interactive mode and pilot review-merge install nothing.
- withGitCredentials and withGhCredentials return the command unchanged when the provider fails. It then runs with whatever login the host has.
- Some git commands that contact the remote do not go through withGitCredentials.

## Scope

1. A new function installDaemonGitHubCredentials(cfg) in `cmd/pilot/main.go`. With token_file set it installs both providers from the token file; else it does nothing. Call it at each place that calls installAgentReadTokenProvider, and in `cmd/pilot/review_merge.go` before its first git or gh command. The block for the GitHub App in runPollingMode moves into its own function installGitHubAppCredentials(cfg) and is still called only there: on the other start paths a GitLab project of an App host would lose its login.
2. A new switch SetDaemonCredentialsRequired(bool) in the executor package. installDaemonGitHubCredentials sets it to true for a token file and to false else. With the switch on:
   - withGitCredentials and withGhCredentials set cmd.Err when the provider fails or gives no token, so the command never starts. The error names the GitHub credential of the daemon and wraps the cause;
   - withGitCredentials sets cmd.Err also when the askpass helper cannot be made. gitAskpassHelperPath keeps its first error for the life of the process today: keep only a good result, and try again at the next call after an error, so that a full disk is not a fault until the restart;
   - withGitCredentials returns the command unchanged when the origin of its directory is on a host that is known and is no GitHub host, or is a local path, or is an SSH address of any host. So a GitLab project keeps its login and never sees the GitHub token, and a clone with an SSH key keeps its key: SSH cannot use the token, and the token rule sets GIT_SSH_COMMAND. The directory is cmd.Dir, or the last -C argument. Read the origin as originOnGitHub in `internal/executor/runner_git.go` does. When no origin can be read, the token rule applies.
   With the switch off, nothing changes for these two functions.
3. A new exported function WithDaemonGitCredentials(ctx, cmd): withGitCredentials when the switch is on, else the command unchanged. Use it for the git commands that contact the remote and do not use a credential today:
   - gitOutput in `internal/autopilot/conflict_worktree.go`, for the arguments fetch, push, pull and ls-remote only; `internal/autopilot/conflict_stacked.go` uses the same function;
   - the fetch in `internal/autopilot/post_merge_review.go`;
   - the fetch in `internal/dashboard/gitgraph.go`;
   - localProbeFetchOrigin in `internal/executor/base_presence.go`: correct its comment, which says that the fetch deliberately runs without credentials;
   - the ls-remote of headOnRemote in `internal/executor/preflight_selfheal.go`.
   Look for others with a search for exec commands of git and for gitCommand, and name in the PR body each one that stays without a credential, with the reason.

### Who reads this state
- A command with cmd.Err set returns this error from Run, Output and CombinedOutput. The callers handle it as a failed command, as they do today for a failed login. No caller may take it as "nothing found": check localProbeFetchOrigin, where a failed fetch must not read as a missing file, and headOnRemote, where false is the safe answer.
- The agent route of withGitCredentials (agentCmdUser) stays first and unchanged: a command of the agent user never gets this token.

### What ends it
- none: the switch adds no wait. A command that has no token ends at once with an error. The retries of the callers stay as they are.

## Tests

- TestDaemonCredentialsRequired_Git and TestDaemonCredentialsRequired_Gh: the provider fails and the environment has GITHUB_TOKEN and GH_TOKEN; the command does not start and its error names the cause. A GitLab origin, a local path and an SSH address of GitHub: the command is unchanged and has no token in its environment.
- TestDaemonCredentialsRequired_Askpass: the first try to make the helper fails and the second one works; the second command has the token.
- TestInstallDaemonGitHubCredentials: token file; App and neither install nothing and leave the switch off; a second token after a rename is used by the next command.
- TestWithDaemonGitCredentials: unchanged with the switch off.
- The tests in `internal/executor/git_credentials_test.go` and `internal/executor/gh_credentials_test.go` that expect the login of the host stay as they are; they cover the switch off. Each new test puts the switch back at its end.

## Acceptance

- [ ] `go test -race ./internal/executor/ -run TestDaemonCredentialsRequired` passes; paste the output into the PR body.
- [ ] `go test -race ./cmd/pilot/ -run TestInstallDaemonGitHubCredentials` passes; paste the output into the PR body.
- [ ] `go test -race ./internal/executor/ -run TestWithDaemonGitCredentials` passes; paste the output into the PR body.
- [ ] Return the command unchanged after a failed provider with the switch on -> TestDaemonCredentialsRequired_Git fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A clone that fetches over HTTPS and pushes over SSH (pushurl or pushInsteadOf): only the fetch address is read, so its push needs the default SSH key. A clone with an SSH address: its key is the choice of the operator, and the documentation of the token file asks for an HTTPS origin. The fallback of the GitHub App after a failed mint. The token of the agent. A wait for a fresh token before a push: it has its own issue. The static clients of pilot github run and pilot release: they have their own issue too.

## Refs

- #4743, #4746, #4753 (the providers) · Navigator TASK-707 in this repository

### LEG A3 — repo: qf-studio/pilot — title: feat(executor): the agent user gets its read token from a file for each repository — without a GitHub App on the host

probe: present qf-studio/pilot func[[:space:]]agentReadTokenProvider\(
probe: absent  qf-studio/pilot func[[:space:]]agentReadTokenFileName\(

Depends on: #{{A1}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

With executor.claude_code.run_as_user the agent runs as its own user and gets a read token for the repository of its project. agentReadTokenProvider in `cmd/pilot/main.go` makes this token with a GitHub App and returns nil without an App block. A host whose tokens come from files has no App block, so its agent has no token.

An external process writes one read token for each repository into `adapters.github.read_token_dir`. The key and the reader of such a file (NewFileTokenSource) come from the first issue of this task.

## Scope

1. A new function agentReadTokenFileName(owner, name) in `cmd/pilot/main.go`: owner, two underscores, name, .json, all in lower case. It returns an error when a part is empty, is one or two dots, or holds a slash, a backslash or a control character.
2. agentReadTokenProvider: with read_token_dir set, the provider reads the file of the repository. The check against the repositories of the config stays first and is the same as today, and the owner and the name come from the config entry that matched. With token_file set and no read_token_dir the provider is nil; a GitHub App never takes its place. Without both keys nothing changes.
3. The provider returns as expiry the earlier one of the expiry in the file and 16 minutes from now. The refresh of the token file of a run (agentTokenFile in `internal/executor/agent_token.go`) reads again 15 minutes before the expiry and at least one minute after the last read, so the run sees a new file within about one minute. Put this reason into the comment. The refresh itself does not change.
4. Mask each read token: RegisterRotatingSecretValue with a name that holds the repository.
5. The Warn text in startRunAgentTokenFile says that the read token provider needs adapters.github.app. Say: adapters.github.app or adapters.github.read_token_dir.
6. In `docs/content/deployment/agent-isolation.mdx`, a short part on read_token_dir: the names of the files, the format, the owner and the mode, and that the token must have only read permissions, because Pilot does not check them.

### Who reads this state
- The gh shim (`cmd/pilot/ghguard.go`) and the git credential helper of a run read the copy of the token that the daemon writes for this run, not the file in read_token_dir. The agent user needs no access to read_token_dir.
- The write token never comes to the agent: the model environment of run_as_user has no GITHUB_TOKEN and no GH_TOKEN (runAsAllowedEnv), and the config does not load with token_file and no run_as_user.

### What ends it
- The refresh of a run: Stop at the end of the run, as today. A missing or expired file is a failed refresh: the old token stays, and the next tries come with the present waits.
- A first read that fails: the run goes on without a token and with one Warn line, as today with an App.

## Tests

- TestAgentReadTokenFileName: the name in lower case, and each refused part.
- TestAgentReadTokenProvider_File: a good file; a missing one; an expired one; a repository that is not in the config gives an error and no read; an App block is not used when token_file is set; the returned expiry is at most 16 minutes away.
- The present tests in `cmd/pilot/agent_read_token_test.go` stay as they are.

## Acceptance

- [ ] `go test -race ./cmd/pilot/ -run TestAgentReadToken` passes; paste the output into the PR body.
- [ ] Take the name of the repository from the argument and not from the config entry -> TestAgentReadTokenProvider_File fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A second try for a run whose first read failed. A check of the permissions of the token. A login that the agent user has in its own home: that is a matter of the host. Private dependencies in other repositories: the token is for one repository.

## Refs

- Navigator TASK-707 and TASK-651 in this repository

### LEG A4 — repo: qf-studio/pilot — title: feat(github): Pilot knows its own GitHub login from the config — a token of an app cannot ask for it

probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Controller\)[[:space:]]getBotLogin\(
probe: absent  qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Controller\)[[:space:]]SetBotLogin\(

Depends on: #{{A1}}
Depends on: #{{A5}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Pilot asks GET /user for its own login. GitHub answers 403 to a token of an app installation. This has these effects:

- getBotLogin in `internal/autopilot/controller.go` returns an empty login. The guard for a recovery pull request of a person is then off, so a retry can replace the branch of a person.
- The re-arm in `cmd/pilot/rearm_stalled.go` returns an error, so a ticket that a restart of the daemon stalled is not started again.
- The two checks at the start (validateGitHubToken in `cmd/pilot/main.go` and verifySDKGithubToken in `cmd/pilot/poller_github.go`) write a warning about a token that is good.

## Scope

1. A new key BotLogin (`bot_login`) in Config of `internal/adapters/github/types.go`: the login as the REST API shows it, for an app its name with the suffix [bot]. It works with each kind of token. Trim it; empty means that Pilot asks GitHub as today. Describe it in `configs/pilot.example.yaml`.
2. A new method SetBotLogin on the Controller that fills cachedBotLogin; an empty value does nothing. Call it for each controller that is built, in gateway mode and in polling mode, before its loop starts.
3. The re-arm of a stalled ticket takes the login of the config when it is set, and asks GitHub only without it.
4. The two checks at the start: with bot_login set, a 403 in validateGitHubToken is followed by Verify of the client, which has its own way for an app token: good means one Info line and no warning. The texts for a 401 stay. With bot_login set, verifySDKGithubToken takes a 403 as "the token is valid, it belongs to an app": one Info line, no warning. A 401 stays as it is.

### Who reads this state
- cachedBotLogin is read by getBotLogin and by isTrustedReviewer, which compares it with the author of a review. The value must be the login that owns the token. With the login of a person in it, Pilot takes the pull requests and the reviews of this person for its own: a retry can then replace the branch of this person, and requested changes are ignored. Put this warning into the comment of the key and into the example config. When GET /user does answer and its login differs from bot_login, validateGitHubToken writes one Error line that names both logins; it changes nothing else.
- The comparison of a login ignores letter case at each place that uses it; check the places in `internal/autopilot/controller.go` and correct one that does not.

### What ends it
- none: no wait, limit or retry changes.

## Tests

- TestBotLogin_Controller: with a login set there is no request to /user, and the guard for a recovery pull request is on with a server that answers 403.
- TestBotLogin_Rearm: a ticket stalled by a restart is started again with a server that answers 403 to /user.
- TestBotLogin_StartChecks: with the key and a 403 there is no warning; with a 401 the error stays; with another login in the answer there is one Error line.
- The present tests of the re-arm stay as they are.

## Acceptance

- [ ] `go test -race ./internal/autopilot/ -run TestBotLogin` passes; paste the output into the PR body.
- [ ] `go test -race ./cmd/pilot/ -run TestBotLogin` passes; paste the output into the PR body.
- [ ] Ask GitHub for the login although the key is set -> TestBotLogin_Controller fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A login that Pilot finds by itself for an app token. The name and the email address of the commits. The doctor, which has its own issue.

## Refs

- #3417, #6177 (the readers of the login) · Navigator TASK-707 in this repository

### LEG A8 — repo: qf-studio/pilot — title: feat(executor): no push, merge or new run without a fresh GitHub token — Pilot waits for the next token file and then goes on

probe: present qf-studio/pilot func[[:space:]]\(d[[:space:]]\*Dispatcher\)[[:space:]]PauseAdmissionFor\(
probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Controller\)[[:space:]]processAllPRs\(
probe: absent  qf-studio/pilot func[[:space:]]SetDeliveryCredentialCheck\(

Depends on: #{{A2}}
Depends on: #{{A4}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

With `adapters.github.token_file` an external process writes a token that is valid for one hour, about every 30 minutes. In normal operation the token has at least 30 minutes left. When the external process stops, the token gets old and then expires. Today Pilot would then start new model runs whose work it cannot push, end each finished run with a failed push, and count failures on open pull requests.

## Scope

1. One function in the command package, in a new file, plain text cmd/pilot/github_token_health.go, that reads the token file and returns the validity that is left, or the error of the read. All parts below use it. They exist only with token_file set; on each other host nothing changes. The threshold is one constant of 20 minutes.
2. New runs. A small loop reads the file every 30 seconds. With an error, or with less than 20 minutes left, it calls PauseAdmissionFor of the dispatcher with the owner "github-token"; with more it calls ResumeAdmissionFor. One Warn line at the pause with the cause, one Info line at the resume. Do the first read before the dispatcher takes its first task. Start it for the dispatcher of gateway mode and for the one of polling mode; it ends with the context of the daemon.
3. The push at the end of a run. A new setter SetDeliveryCredentialCheck in the executor package takes the function of point 1. Before the first push in pushBranchCounting and in pushDirectCommit of `internal/executor/runner.go`, before the push of finalizeEpicBranchPR, and before the push of holdPushedBranch when it does not go through pushBranchCounting:
   - at 20 minutes or more: push at once;
   - else read again every 15 seconds, for at most 10 minutes and never past 3 minutes before the deadline of the context. One Info line at the start of the wait and one at its end. A cancelled context ends the wait with the error of the context;
   - at the end of the wait: when the token is still valid for one minute or more, push. A token that is about to expire is good enough for one push. Else return an error that says that no fresh GitHub token came, without a push. The callers treat it as a failed push: status infra, commits under the recovery ref. pushDirectCommit writes "push to main failed", which is no infra text, and makes no recovery ref: for this error it uses formatGitStepFailureWithRecovery, as pushTaskBranch does.
   One wait for each delivery, not one for each of the three tries. The wait is only for a push that uses the GitHub token of the daemon: a push to a GitLab origin, a local path or an SSH address goes on at once, by the same rule for the origin as in withGitCredentials.
4. Autopilot. A new setter on the Controller takes the same function:
   - in handleMerging, directly before the attempt is counted: with less than 20 minutes left return nil, with no attempt and one Info line for each hold, not for each tick;
   - in processAllPRs: while the file cannot be read or the token is expired, process no pull request in this tick. RecordTick is still called, so that no alert for a stopped loop fires. One Warn line at the start and one Info line at the end.
   When autopilot goes on, the clock of a wait for CI must not end a pull request only because of the pause. handleWaitingCI reads CI before its limit. handlePostMergeCI checks its limit before it reads CI: change this order, so that a finished CI counts also after the limit. A CI that is pending, and a read of CI that fails, both end at the limit as today: the branch for a failed read must also check the limit, else a commit whose CI can never be read stays in this stage for ever. This order is then the same on each host.
5. In `docs/content/integrations/github.mdx`, one paragraph: what Pilot does when no fresh token comes.

### Who reads this state
- The status answer of the daemon lists the owners of the pause, so "github-token" is visible there. ResumeAdmissionFor touches only its own owner; the pauses of an operator, of billing, of the self-upgrade and of the usage limit stay.
- A task that is refused at admission gets ErrDispatchGated and stays for the next poll, as with the billing pause.
- A run that ended with status infra because no token came is started again only after the pause ends, because admission is closed until then. It does the work again; its commits stay under the recovery ref.
- A self-upgrade that drains waits for a run in this wait as for each other running task.

### What ends it
- The wait before a push: a fresh file, 10 minutes, 3 minutes before the deadline of the context, or a cancel. The run keeps its slot; no other run could start, because admission is paused.
- The pause of new runs: a file with 20 minutes or more. When the external process never comes back, the pause stays, `/ready` shows github false after the expiry, and the adapter health check raises its alert.
- The hold of merges and of the loop of autopilot: the same fresh file. Nothing blocks; each tick returns.
- The loop of point 2: the context of the daemon.

## Tests

With a clock or short durations that the test sets, no real minutes:

- TestDeliveryCredential_Wait: fresh token, one push at once; an expired token and a GitLab origin, one push at once; a new file during the wait, push after it; no new file and a valid token, push at the limit; an expired token, no push, an error, a recovery ref and the status infra, for a task branch and for direct commit; a cancel ends the wait; one wait for three failed pushes.
- TestGitHubTokenHealth_Admission: pause below 20 minutes and on a missing file, resume after a fresh one; a pause of another owner stays.
- TestAutopilotCredential_PostMergeCI: the limit passed during the pause and CI is green: the pull request goes on; CI is still pending, or its read fails: it ends at the limit as today.
- TestAutopilotCredential_Hold: no merge and no attempt below 20 minutes; no request for a pull request with an expired token, and the tick is recorded; the merge goes on after a fresh file.
- Without token_file no part is installed.

## Acceptance

- [ ] `go test -race ./internal/executor/ -run TestDeliveryCredential` passes; paste the output into the PR body.
- [ ] `go test -race ./cmd/pilot/ -run TestGitHubTokenHealth` passes; paste the output into the PR body.
- [ ] `go test -race ./internal/autopilot/ -run TestAutopilotCredential` passes; paste the output into the PR body.
- [ ] Push with an expired token at the end of the wait -> TestDeliveryCredential_Wait fails
- [ ] Release the pause of another owner at the resume -> TestGitHubTokenHealth_Admission fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A delivery of finished commits without a new model run after the wait has ended. The pause of new runs is for the whole daemon, so on a host with GitHub and GitLab projects it holds both. The command pilot task, which has no dispatcher: it gets the wait before the push only when it installs the check, and it has no pause. A failed creation of a pull request after a good push: it ends as today.

## Refs

- #6016 (the billing pause as the model) · Navigator TASK-707 in this repository

### LEG A6 — repo: qf-studio/pilot — title: feat(cli): the doctor, pilot github run, pilot release and the config check know the GitHub token file

probe: present qf-studio/pilot func[[:space:]]resolveGitHubTokenForDoctor\(
probe: absent  qf-studio/pilot func[[:space:]]TestDoctor_GitHubTokenFile

Depends on: #{{A2}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Pilot can read its GitHub token from a file (`adapters.github.token_file`). Some commands still read only the config token or GITHUB_TOKEN:

- pilot github run and pilot release in `cmd/pilot/commands.go` build a client from a fixed text and stop with "token not configured".
- The doctor in `internal/health/health.go` has its own copy of the token order. It reports a missing token or tests the login of the gh CLI, which Pilot does not use then. It also takes the 403 to an app token as an unexpected answer.
- The config check in `cmd/pilot/config_cmd.go` warns that no token is set.
- The onboarding (`cmd/pilot/onboard_ticket.go` and `cmd/pilot/project_wizard.go`) asks for a token and writes it into the config.

## Scope

1. pilot github run and pilot release use newGitHubClient and newGitHubSDKClient, and githubTokenConfigured for the check. The order of the sources is then the one of the daemon. This also adds the GitHub App and the gh CLI login to these two commands; say it in the PR body. The error text names each source. pilot github run also runs git and gh: the issue before this one calls installDaemonGitHubCredentials at its start. With an App block and no token file, call installGitHubAppCredentials there too: this command runs only for a GitHub repository. So the push and the pull request use the same source as the check. Both calls come before the first label is set; a test pins it.
2. The doctor. resolveGitHubTokenForDoctor returns the token of the file and the source "token file" when token_file is set, and never another login. NewFileTokenSource is in `internal/adapters/github`, which the health package can import; check for an import cycle first. The rows for this case:
   - a file that cannot be read or is expired: an error row with the cause and without a part of the content; the fix names the process that writes the file;
   - less than 20 minutes left: a warning with the minutes;
   - a good file: the live test. An app token cannot read /user, so a 403 there says nothing. After a 403 with a token file, ask GET /installation/repositories with one entry: 200 is good; any other answer is the warning of today, with the status, because a suspended installation or a used rate limit also gives 403. A 401 is an error.
   The presence check near the end of the file must not start the gh CLI when token_file is set.
3. The config check does not warn about a missing token when token_file is set. When read_token_dir is not set beside it, it warns that the agent gets no GitHub token.
4. The onboarding does not ask for a token and does not write one when token_file is set. It says that the token comes from the file.
5. Documentation: one section on the token file in `docs/content/integrations/github.mdx` with the three keys, the format of the file, the rename, the 30 minutes, the need for run_as_user and the behaviour with no fresh file; a line for each key in `docs/content/getting-started/configuration.mdx`; and the new source in `.agent/sops/config/github-token-architecture.md`, where the note that the SDK client is static only is out of date.

### Who reads this state
- The doctor rows go to the output of pilot doctor and to its JSON form. The names of the present rows stay.

### What ends it
- none: no wait, limit or retry changes. Each request of the live test of the doctor keeps its 5 seconds; there are two at most.

## Tests

- TestDoctor_GitHubTokenFile: missing, expired, 10 minutes left, good with 200, 403 and then 200, 403 and then 403 (a warning), 401; the gh CLI is never started.
- TestStaticCommands_TokenFile: both commands send the token of the file, and pilot github run has the git and gh providers before it sets a label.
- TestConfigCheck_TokenFile: no warning for the token, one for the missing read_token_dir.

## Acceptance

- [ ] `go test -race ./internal/health/ -run TestDoctor_GitHubTokenFile` passes; paste the output into the PR body.
- [ ] `go test -race ./cmd/pilot/ -run TestStaticCommands_TokenFile` passes; paste the output into the PR body.
- [ ] `go test -race ./cmd/pilot/ -run TestConfigCheck_TokenFile` passes; paste the output into the PR body.
- [ ] Take GITHUB_TOKEN in the doctor after a failed read of the file -> TestDoctor_GitHubTokenFile fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A command that writes a token file. The wizard for a GitHub App.

## Refs

- Navigator TASK-707 in this repository

---

## Dispatched

- A1 → https://github.com/qf-studio/pilot/issues/7325
- A7 → https://github.com/qf-studio/pilot/issues/7326
- A3 → https://github.com/qf-studio/pilot/issues/7327
- A5 → https://github.com/qf-studio/pilot/issues/7328
- A2 → https://github.com/qf-studio/pilot/issues/7329
- A4 → https://github.com/qf-studio/pilot/issues/7330
- A8 → https://github.com/qf-studio/pilot/issues/7331
- A6 → https://github.com/qf-studio/pilot/issues/7332

## Refs

- Research: 2026-12-28 (six points, two rounds) and 2026-12-30 (open points: review wait, refused workflow push, expiry at delivery, `/ready`)
- TASK-662 (the decision that this task lifts for hosts with token files), TASK-651 (agent user)

**Last Updated**: 2026-12-30
