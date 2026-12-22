# TASK-679: The merge gate checks the CI of the commit that it merges — a push after the CI pass sends the pull request back to the wait for CI

**Status**: ✅ **COMPLETE 12-22 08:20Z, archived: the founder accepts the test evidence (12-21). The proof on the box stays open by observation: the case did not occur up to 12-13.** Before: ⏳ **12-13 13:25Z: the case did not occur on the box. The daemon log has no line "head moved after CI pass" from 12-10 15:05Z to 12-13 12:55Z. The proof of the case stays open.** Before: ✅ **12-12 19:23Z: released in v2.338.0 (12-10 15:05Z). The box runs v2.339.0 since 12-12 15:21Z. Seen on the box at each merge since then: "verifyCIBeforeMerge: CI passed" before the merge call. Open: the box proof of the case itself (a push after "CI passed" gives "head moved after CI pass — back to waiting_ci").** Before: ✅ **12-09 15:05Z: the ticket is merged and reviewed, no defect (PR 6991). It missed the tag v2.337.0 by two minutes and rides the next release.** Before: 🚀 **12-09 13:47Z: one ticket dispatched with the founder's go (`pilot` + `no-decompose`): [#6988](https://github.com/qf-studio/pilot/issues/6988).**
**Created**: 2026-12-09
**Assignee**: Navigator session (research, box read), then Pilot

---

## Context

**Problem**: on 2026-12-09 autopilot merged a pull request about one minute after a new commit was pushed to its branch, while the CI of that commit still ran. The daemon log of the host shows the path (times in UTC):

| Time | Log line | Meaning |
|---|---|---|
| 11:56:49 | `CI passed` with the first head commit | The stage goes from `waiting_ci` to `ci_passed` |
| 11:57:51 | `proceeding to merge` | The stage goes to `merging` |
| 11:58:50 | `handleMerging: PR is a draft — holding merge until marked ready for review` | A person had set the pull request to draft; in this minute the person pushes a fix commit (a new head) |
| 11:59:50 | `MergePR: starting merge process` with the FIRST head commit | The pull request is ready again; autopilot still holds the old commit |
| 11:59:51 | `verifyCIBeforeMerge: CI passed` | The check before the merge reads the CI of the old commit |
| 11:59:54 | `PR merged` | GitHub merges the new head; its CI is not complete |

No line "refreshed stale HeadSHA from GitHub" is in the window, and no fail-open line.

The cause, from the code (research of 2026-12-09):

1. Autopilot stores the head commit of a pull request (`prState.HeadSHA`). Only the handler of the stage `waiting_ci` compares it with GitHub and takes a new head. After `ci_passed`, no handler compares it.
2. `handleMerging` in `internal/autopilot/controller.go` fetches the pull request from GitHub (for the draft check) and then checks the CI of the stored commit, not of the fetched head. `verifyCIBeforeMerge` in `internal/autopilot/auto_merger.go` does the same.
3. `MergePullRequest` in `internal/adapters/github/client.go` sends no `sha` value, so GitHub merges the head of that moment. With the `sha` value GitHub refuses the merge when the head moved.

The window is wide: with no pull request in `waiting_ci`, the loop runs one time each 60 seconds, so the way from `ci_passed` to the merge takes about two minutes. A draft hold makes it longer. The earlier repair of this place (GH-4477) covers a late failure of the SAME commit only.

**Goal**: autopilot merges only a commit whose CI it has seen green. When the head on GitHub differs from the stored commit at a stage after `waiting_ci`, the pull request goes back to `waiting_ci` with the new head. The merge call names the commit, so GitHub refuses a head that moved in the last second.

---

## Known Pitfalls & Patterns

- **DECISION** (90%, approvals-off-stage-auto-merge): approvals are off on the stage environment; the CI check at the merge is the rail that makes this safe. This task repairs that rail.
- **PITFALL** (90%, github-stuck-merge-ref-blocks-pr-ci-close-reopen-fixes-autopilot-ci-timeout-is-terminal): after a push GitHub can be slow with the state of a pull request. The ticket makes each new check fail open on a fetch error only, never on a head that differs.
- **PATTERN** (GH-4477): `rescindApprovalOnCIRegression` and `resetApprovalForReescalation` take an approval back when the state of a pull request changes. The ticket uses the second one when the head moves.
- **PATTERN** (GH-4859): the handler of `waiting_ci` resets the clock of the CI wait when it takes a new head. The way back to `waiting_ci` does the same.

---

## Acceptance Criteria

- [ ] A pull request in `ci_passed`, `awaiting_approval` or `merging` whose head on GitHub differs from the stored commit is not merged; it goes to `waiting_ci` with the new head and one log line that names both commits.
- [ ] An approval that a person gave for the old head does not release the new head.
- [ ] The merge request to GitHub carries the commit that autopilot checked.
- [ ] When GitHub refuses the merge because the head moved, the pull request goes to `waiting_ci`; no merge attempt is counted and no failure is recorded.
- [ ] A pull request whose head did not move merges as today.

---

## Route

### Phase 1: The gate
- [x] 1. Autopilot merges only the commit whose CI it checked: a head that moved goes back to the wait for CI, and the merge call names the commit (#6988)

### Side tracks
- [ ] In the mode with no list of needed checks, a check that GitHub does not list yet is not waited for (seen in the same case: the log says `CI checks discovered` with two of three checks). Research first, then decide on a ticket.

### Waits for you
- (nothing)

---

## Legs

### LEG M1 — repo: qf-studio/pilot — title: fix(autopilot): the merge gate checks the CI of the commit that it merges — a push after the CI pass sends the pull request back to the wait for CI

probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Controller\)[[:space:]]handleMerging\(
probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Client\)[[:space:]]MergePullRequest\(ctx[[:space:]]context\.Context,[[:space:]]owner,[[:space:]]repo[[:space:]]string,[[:space:]]number[[:space:]]int,[[:space:]]method,[[:space:]]commitTitle[[:space:]]string\)
probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Controller\)[[:space:]]resetApprovalForReescalation\(
probe: absent  qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Controller\)[[:space:]]headMovedBackToWaitingC[I]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-679. Seen on a production host on 2026-12-09: autopilot merged a pull request one minute after a person pushed a new commit to its branch, while the CI of that commit still ran. The log: "CI passed" with the first head commit, the stage ci_passed, then merging; a draft hold; then "MergePR: starting merge process" with the FIRST commit, "verifyCIBeforeMerge: CI passed", and "PR merged". GitHub merged the new head.

The cause is in three places:

1. `internal/autopilot/controller.go`: the stored head commit of a pull request (prState.HeadSHA) is compared with GitHub only in handleWaitingCI (the log line "refreshed stale HeadSHA from GitHub"). handleCIPassed, handleAwaitApproval and handleMerging do not compare it. handleMerging fetches the pull request (the variable ghPRForHold, for the draft check) and then calls the CI check with prState.HeadSHA.
2. `internal/autopilot/auto_merger.go`: verifyCIBeforeMerge reads the CI of prState.HeadSHA. MergePR calls MergePullRequest with no commit.
3. `internal/adapters/github/client.go`: MergePullRequest sends merge_method and commit_title only. The merge endpoint of GitHub accepts a value with the name sha: the merge is refused with the status 409 when the head of the pull request is not that commit.

The earlier repair GH-4477 (rescindApprovalOnCIRegression) covers a late CI failure of the same commit. The tests of GH-4859 cover the reset of the CI wait clock at a head change in the stage waiting_ci.

What must not happen: a pull request whose head did not move behaves in a new way; an error of the fetch blocks a merge (the fail-open rule of today stays for a fetch error); a head that moved is merged because the fetch gave an empty commit (an empty commit from GitHub is "not known" and changes nothing); a merge that GitHub refused for a moved head counts as a merge attempt or as a failure.

## Scope

1. `internal/autopilot/controller.go`: a new method of Controller with the name headMovedBackToWaitingCI. It gets the pull request state and the head commit that GitHub reports. When that commit is not empty and differs from prState.HeadSHA, it: writes one Info line "head moved after CI pass — back to waiting_ci" with the pull request number, the old commit, the new commit and the stage it came from; sets prState.HeadSHA to the new commit; sets the stage to waiting_ci; resets the clock of the CI wait and the stored CI status in the way handleWaitingCI does when it takes a new head (use the same fields; make a small common function when that is the clean way); calls resetApprovalForReescalation so a decision for the old head does not release the new one; records one execution event with the same text; returns true. In each other case it returns false and changes nothing.
2. handleMerging: after the fetch for the draft check and before the draft hold returns, call the method with the head of the fetched pull request; when it returns true, return with no merge. The CI check of handleMerging then reads prState.HeadSHA as today (it is now proved current). When the fetch failed, the behaviour of today stays.
3. handleCIPassed: it fetches the pull request for its body; call the method with the head of that fetch before the gates run; when it returns true, return. handleAwaitApproval: before a decision is applied, fetch the pull request (use the fetch that the handler has when it has one), call the method, and return when it is true; a fetch error keeps the behaviour of today.
4. `internal/adapters/github/client.go`: MergePullRequest gets one more argument, the expected head commit; when it is not empty the request body holds sha. Each caller and each test double of the client interface gets the argument. A double records its arguments (the CI check "Check Argument-Discarding Mocks" refuses a double that discards them).
5. `internal/autopilot/auto_merger.go`: MergePR gives prState.HeadSHA to MergePullRequest. When GitHub answers 409 to a merge that named a commit, MergePR returns a typed error for "head moved" (a sentinel that errors.Is finds). handleMerging treats that error as a head change: it fetches the pull request one time, calls headMovedBackToWaitingCI with the fetched head, and when the fetch fails or gives the stored commit it sets the stage to waiting_ci with the stored commit; in both cases it does not raise the count of merge attempts and does not go to the failed stage. Read how the client reports a status code today and use that; do not parse the text of an error when a typed status is there.
6. Tests in the package internal/autopilot, in the style of the file `internal/autopilot/gh4477_test.go` (a test server for GitHub), test names that begin with TestHeadMoved:
   - merging, the head differs: no PUT to the merge path; the stage is waiting_ci; prState.HeadSHA is the new commit; the approval state is reset.
   - merging, the pull request is a draft and the head differs: the stage is waiting_ci (the head check runs before the draft hold).
   - ci_passed, the head differs: the stage is waiting_ci and no gate ran.
   - awaiting_approval with a recorded approval, the head differs: no merge; the stage is waiting_ci.
   - merging, the head is the same: the merge runs and the request body holds sha with the stored commit.
   - merging, the fetch fails: the behaviour of today (pin it).
   - merging, GitHub answers 409 to the merge and then reports a new head: the stage is waiting_ci with the new head; the count of merge attempts did not rise.
   - a test of the client: the body holds sha when the argument is set and no sha when it is empty.
7. `.agent/system/FEATURE-MATRIX.md`: where a row describes the CI check before the merge (GH-4477), add one sentence about the head check and the sha value. When no row describes it, change nothing there.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ -run 'TestHeadMoved'` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ -run 'TestHandleMerging'` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/adapters/github/` passes; paste the last lines of the output into the PR body.
- [ ] Remove the call of headMovedBackToWaitingCI in handleMerging -> the case "merging, the head differs" fails
- [ ] Send the merge request with no sha -> the case "merging, the head is the same" fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The rule for a check that GitHub does not list yet (the mode with no list of needed checks). The loop interval. The draft hold. The gates of handleCIPassed. Adapters for GitLab and Azure DevOps (when they share the interface, give them the argument and send nothing new). A change of the fail-open rule for a fetch error.

## Refs

- Navigator TASK-679 in this repo

---

## Out of Scope

- The second gap of the same case: with no list of needed checks, a check that is not listed yet is not waited for. It is a side track of this task and needs its own research.
- A shorter loop interval after `ci_passed`. The head check closes the gap for each interval.
- A branch protection rule on GitHub. It is a setting of each repository and does not replace the check of the engine.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Where the head is compared | In `handleMerging` only; in each stage after `waiting_ci` | Each stage, through one method | `handleMerging` is the last door; the earlier stages then do not run gates and ask for an approval of a commit that is gone |
| What happens with a moved head | Check the CI of the new head in place; go back to `waiting_ci` | Go back | `waiting_ci` has the full logic: check discovery, the wait clock, the failure path. No second copy of it |
| The `sha` value of the merge call | Not sent; sent | Sent | The compare and the merge are two requests; only GitHub can close the gap between them |
| A refused merge for a moved head | A failed merge attempt; a head change | A head change | The pull request is healthy; a counted attempt would move it to the failed stage after a few pushes |
| An approval for the old head | Keep it; reset it | Reset it | A person approved a different content |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/autopilot/ -run 'TestHeadMoved|TestHandleMerging'
go test -race -count=1 ./internal/adapters/github/
```

---

## Done

- [x] The ticket is merged and reviewed
- [ ] A release holds it and the box runs it
- [ ] On the box: a push to a pull request after `CI passed` gives the log line "head moved after CI pass — back to waiting_ci" and no merge before the CI of the new head is green

---

## Refs

- Box read of 2026-12-09 12:01Z (read-only): the daemon lines of the pull request between 11:50Z and 12:01Z
- Research of 2026-12-09 (session report): the state machine, the CI computation, the merge path, the tests, the records
- Report of the console session of 2026-12-09
- GH-4477 (a late CI failure of the same commit takes the approval back), GH-4859 (the wait clock at a head change in `waiting_ci`), GH-5263 (the draft hold)

---

**Last Updated**: 2026-12-09

## Refs

- M1 → https://github.com/qf-studio/pilot/issues/6988
