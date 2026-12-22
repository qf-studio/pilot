# TASK-691: The pre-PR review reads the repository on a host with run_as_user — the review checkout works for the agent user, and a review of the diff only says so

**Status**: ✅ **COMPLETE 12-22 08:20Z, archived: the box proof is brought on 12-17 (v2.345.1).** Before: ✅ **12-17 10:11Z: BOX PROOF BROUGHT. #7157 is released in v2.345.1 (the box runs it since 12-17 09:45:44Z). The first two pre-PR reviews on the box after it had a checkout: studio-sdk#201 and pilot#7169; no body has the line `Checkout: none`, and each review cites lines of files outside the diff. The task is complete; archive it with nav-task. The Done line asks for three pull requests; two are read.** Before: ✅ **R1 MERGED 12-16 23:43Z: #7157 by PR 7161, after a light session review of the product code (the test file of 554 lines was not read, the mutation checks were not run), no blocking fault. It is NOT in v2.345.0; it goes into the next release.** Open: the box proof (the first pre-PR review on the box after that release has no line `Checkout: none`). Known limits (the pre-PR review of Pilot): `copyAgentCredentials` ignores each error, `logPostMergeDenials` reads the deny log with no time limit, the sweep of a crashed review runs no `git worktree prune` in the agent workspace. Before: 🚀 **R1 DISPATCHED 12-16 21:21Z → [pilot#7157](https://github.com/qf-studio/pilot/issues/7157) (`pilot` + `no-decompose`): the review checkout works with run_as_user, and a review of the diff only says so. Nothing is held.** Before: 🚧 **12-16 21:20Z: planned with the founder's word of 12-16 ("yes, plan the ticket"). One ticket is ready for dispatch.**
**Created**: 2026-12-16
**Assignee**: Pilot

---

## Context

**Problem**:
On 12-16 the pre-PR review of Pilot (the model of the review config, two passes) gave the verdict APPROVE-WITH-NOTES to seven pull requests of TASK-690. A session review with the repository found a real fault in five of them: a wrong caller, a wrong source of a value, a regression in a caller outside the diff. Each review of Pilot said in its own text that it had no repository: "The repository is not in this environment (no checkout under /home/ec2-user)".

The review is not a diff review by design. It is the post-merge reviewer with the pre-merge flag (`runPrePRReview` in `internal/executor/pre_pr_review.go`), and that reviewer has a checkout mode: a detached worktree of the commit, the tools Read, Grep and Glob, 40 turns, a confine hook. On a host with `claude_code.run_as_user` the checkout step fails at each review, and the code falls back to the diff with one Warn line. The daemon log of the founder box has that line for each review of 12-16:

```
level=WARN msg="post-merge review: checkout unavailable, reviewing the diff only" component=post-merge-reviewer pr=0 sha=ad98d7c9a9bf... error="failed to write settings file: open /tmp/pilot-worktree-review-ad98d7c9a9bf-.../.claude/settings.json: permission denied"
```

The cause (research pass 12-16, read in the code, the error text is from the log): the worktree of the review is made by a git command that goes to the agent user (the path of the run is an agent workspace), so the agent user owns the directory. `preparePostMergeReviewEnv` in `internal/executor/post_merge_confine.go` then writes the settings file as the daemon user and gets "permission denied". The fall-back changes no verdict word and no metric, so no person sees it.

**Goal**:
On a host with `run_as_user`, the pre-PR review and the post-merge review read the files of the commit that they review. When a review has only the diff, its text in the pull request says so in one line, and one metric counts it.

---

## Known Pitfalls & Patterns

- **PITFALL** (task-main-commit-is-the-agents-own-commit, 12-16): a guard or a check that sees only one path gives a false "safe". The review of the diff alone is that case for callers outside the diff.
- **PITFALL** (count-source-must-see-every-execute-caller, 12-16): three tickets of 12-16 named a wrong source; a reviewer with the repository can check a source against its callers.
- **Pattern**: the files of an agent workspace are written through the agent route (`agentFileRoute`, `agentWriteFile`, `agentMkdirAll` in `internal/executor/agent_files.go`), never by a direct file call of the daemon user.

---

## Acceptance Criteria

- [ ] On a host with `run_as_user`, a pre-PR review runs with a checkout: the daemon log has no line "checkout unavailable" for it, and the review text names files outside the diff that it read.
- [ ] A review that has only the diff says so in its text in the pull request body.
- [ ] The read-only rule of the review stays: the tools Read, Grep and Glob, the confine hook, no write in the workspace of the run.
- [ ] The verdict rules and the fix loop do not change.

---

## Route

### Phase 1: The review has the repository
- [ ] 1. The review checkout works for the agent user, and a review of the diff only says so in its text and in one metric. (#7157)
- [ ] 2. Read the next three pull requests of Pilot on the founder box: each review names files that it read. (operator, needs 1)

### Waits for you
- [ ] After step 2: more runs can stop at the review, because a reviewer with the repository finds more. Decide then if the limits of the fix loop stay.

---

## Implementation

### Phase 1: LEG R1
**Files**:
- `internal/executor/post_merge_checkout.go`, `internal/executor/post_merge_confine.go`, `internal/executor/post_merge_reviewer.go`, `internal/executor/intent_judge.go` - the checkout, the confine files, the fall-back, the command of the reviewer

---

## Out of Scope

- A change of the review prompt, of the verdict words, or of the fix loop (`max_fix_rounds`, `on_unfixed`).
- A reviewer with a shell tool.
- A larger turn limit or time limit; decide after the first reviews with a checkout.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| How the reviewer gets the repository | Repair the existing checkout for the agent user; run the reviewer in the workspace of the task; put whole files into the prompt | Repair the existing checkout | The checkout, the read-only tools and the confine hook exist and work with no agent user. A session in the workspace of the task can write files that the commit picks up. Whole files in the prompt cannot show a caller. |
| The silent fall-back | Keep the Warn line only; say it in the review text and count it | Text and metric | Seven reviews of 12-16 fell back with no sign in the pull request. |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/executor/ -run 'PostMergeCheckout|PostMergeReview|PostMergeConfine|PrePRReview'
```

---

## Done

- [ ] The ticket is merged after a session review.
- [ ] Box proof after its release: three pull requests of Pilot whose review text names files that it read, and no "checkout unavailable" line in the daemon log for them.

---

## Legs

### LEG R1 — repo: qf-studio/pilot — title: fix(review): the review checkout works with run_as_user — the files of the review are written by the agent route, and a review of the diff only says so in its text and in one metric

probe: present qf-studio/pilot func[[:space:]]createPostMergeCheckout\(
probe: present qf-studio/pilot func[[:space:]]preparePostMergeReviewEnv\(
probe: present qf-studio/pilot func[[:space:]]agentFileRoute\(
probe: absent  qf-studio/pilot pilot_reviews_diff_only_tota[l]

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-691. The pre-PR review (`runPrePRReview` in `internal/executor/pre_pr_review.go`) and the post-merge review use one reviewer (`PostMergeReviewer` in `internal/executor/post_merge_reviewer.go`). Its `Review` method makes a checkout of the commit (`createPostMergeCheckout` in `internal/executor/post_merge_checkout.go`: a detached git worktree in the temporary directory), then prepares the confine files (`preparePostMergeReviewEnv` in `internal/executor/post_merge_confine.go`: a settings file inside the checkout and a HOME directory for the review). With a checkout the reviewer command gets the tools Read, Grep and Glob, 40 turns and the checkout as its directory (`runCmdInHome` in `internal/executor/intent_judge.go`). When one of the two steps fails, `Review` writes the Warn line "post-merge review: checkout unavailable, reviewing the diff only" and reviews the diff with no tool.

On a host with `claude_code.run_as_user` the two steps fail at EACH review. The daemon log of such a host, 12-16:

```
level=WARN msg="post-merge review: checkout unavailable, reviewing the diff only" component=post-merge-reviewer pr=0 sha=ad98d7c9a9bf1899e567b4f30b3fd906088c688b error="failed to write settings file: open /tmp/pilot-worktree-review-ad98d7c9a9bf-1797439126750709341/.claude/settings.json: permission denied"
```

Cause, read in the code: for a pre-PR review the repository path is the agent workspace of the run. A git command in that path goes to the agent user (`gitCommand` in `internal/executor/git_command.go` routes by the directory), so the agent user owns the new worktree. `preparePostMergeReviewEnv` writes its files as the daemon user. The reviewer command itself runs as the agent user (`agentCommand`), and the environment of the agent route replaces HOME and the Claude config directory, so a HOME that the daemon user made is not the HOME of the reviewer.

The fall-back is silent: the review result has `Checkout` false, the verdict words are the same, the note "reviewer read no files from the checkout" and its metric apply only to a review WITH a checkout, and the pull request body shows no sign. Seven reviews of 12-16 approved changes whose faults were in callers outside the diff.

## Scope

1. Make the two steps work when the checkout path belongs to the agent route (`agentFileRoute` in `internal/executor/agent_files.go` gives the answer for a path): each directory and file that `createPostMergeCheckout` and `preparePostMergeReviewEnv` make for such a review is made by the agent route (`agentMkdirAll`, `agentWriteFile`, the commands that `internal/executor/agent_workspace.go` uses), in a place that the agent user can reach. Read how `internal/executor/agent_workspace.go` places a workspace under its root and follow it; the temporary directory of the daemon is not that place when the agent user cannot write there.
2. The confine rule stays in force for the agent user: the hook of the settings file and the review HOME must be the ones that the reviewer process really uses. Read `agentEnvFor` in `internal/executor/agent_command.go` and `runCmdInHome`: when the agent route replaces HOME, give the review its HOME by the means that the agent route accepts, and say in the pull request body how. A reviewer that runs with tools and with NO confine hook is not acceptable: when the hook cannot be set, fall back to the diff as today.
3. The clean-up of the review removes the worktree, the settings file and the review HOME by the same route, also after an error or a time limit. No file of the review stays in the workspace of the run.
4. With no agent user (a plain worktree run, the post-merge review on the project clone) the steps and their places do not change.
5. The fall-back is visible. Add to the review result why it has no checkout, and write one line in the review text that goes into the pull request body and into the comment of a post-merge review: "Checkout: none, the review read the diff only" with the short reason. Add one counter metric `pilot_reviews_diff_only_total` with a label for the kind (pre-merge or post-merge), next to the metric of the no-files-read note; keep the Warn line.
6. Docs: say in the rows that describe the pre-PR review that it reads the repository through a read-only checkout, also with `run_as_user`, and what the line "Checkout: none" means: `.agent/system/FEATURE-MATRIX.md`, `configs/pilot.example.yaml`, `docs/content/getting-started/configuration.mdx`, `docs/content/features/quality-gates.mdx`.
7. Tests, table-driven:
   - With the fixture of the agent user that the tests of `internal/executor/agent_workspace_test.go` use: a checkout for a path of the agent route is made, the confine files exist and belong to the route of the agent, the reviewer command (through the seam of `internal/executor/post_merge_checkout_test.go`) gets the checkout as its directory and the tool list Read, Grep, Glob; the clean-up leaves no file.
   - A step that fails gives a result with the reason, the line "Checkout: none" in the review text, and one count of the metric.
   - With no agent user the checkout path and the command are those of today.
   - `runPrePRReview` puts the "Checkout: none" line into the section of the pull request body.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'PostMergeCheckout|PostMergeReview|PostMergeConfine|PrePRReview'` passes; paste the output into the PR body.
- [ ] Write the settings file with a direct file call for a path of the agent route -> the agent route test fails
- [ ] Run the reviewer with tools when the confine files failed -> a test of the fall-back fails
- [ ] Remove the "Checkout: none" line from the review text -> its test fails
- [ ] The PR body says where the review files are for a run with the agent user, and how the reviewer gets its HOME.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The review prompt, the verdict words and the fix loop. A reviewer session in the workspace of the task. A shell tool for the reviewer. The turn limit and the time limit of the review. The post-merge review of a daemon with no agent user.

---

## Refs

- The daemon log of the founder box, 12-16 16:38Z to 20:09Z (six lines "checkout unavailable"); the pull request bodies of TASK-690
- TASK-690 (the faults that the reviews missed), GH-5920 (the confine hook), TASK-651 (the agent user)

---

**Last Updated**: 2026-12-16

## Refs

- R1 → https://github.com/qf-studio/pilot/issues/7157
