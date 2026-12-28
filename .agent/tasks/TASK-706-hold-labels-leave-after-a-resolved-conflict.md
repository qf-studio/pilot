# TASK-706: A ticket stops asking for a person as soon as its merge conflict is resolved

**Status**: ⏳ **12-28 18:22Z: #7313 is merged ([PR 7316](https://github.com/qf-studio/pilot/pull/7316)) after the approval of the founder, reviewed with no defect found. It waits for the next release; then close and archive.** Before: 🚧 **12-28 16:45Z: R1 (#7313) has [PR 7316](https://github.com/qf-studio/pilot/pull/7316), reviewed with no defect found, CI in progress. It is held on purpose for the approval test of TASK-704. It also gives `make test-changed` a limit of 25 minutes in place of the default 10: the first test gate of three runs of today took about 23 minutes, a later one about 11, and #7300 and #7306 had no time left for the fix round of their review. No log line proves the limit.** Before: 🚀 **R1 DISPATCHED 12-28 15:13Z (founder's word) → [pilot#7313](https://github.com/qf-studio/pilot/issues/7313) (`pilot` + `no-decompose`).**
**Created**: 2026-12-28
**Assignee**: Pilot

---

## Context

**Problem** (seen 12-28 on #7292): PR 7303 had a merge conflict, so autopilot held it and gave the ticket the labels `pilot-needs-human` and `needs-manual-rebase`. A person pushed the resolved branch at 14:07Z. Autopilot took the pull request up again 10 seconds later, but both labels stayed until the merge at 14:34Z. For that time the ticket asked for a person who had no work left, and the founder asked what is needed there.

Autopilot has two ways back from a hold after a new commit. redriveHeldPR (holds of the CI) removes the labels through releaseHoldLabels. reAdoptHeldRebasePR (holds for a conflict) does not.

**Goal**:
When autopilot takes a pull request up again after a resolved conflict, the ticket loses both labels at once. A label that asks for a person then always means that a person has work.

---

## Known Pitfalls & Patterns

- **PITFALL** (90%, autopilot-hold-redrive-strips-pilot-needs-human-failed-issue-with-open-pr-re-picked): a ticket with a failed row and no hold label can start a second run while its pull request is open. The gate of #6020 stops that, but it looks only for the branch pilot/GH-N of the ticket itself. So the labels stay when the pull request is on the branch of another ticket.
- **PITFALL** (85%, autopilot-restorestate-drops-held-failed-prs-on-restart): RebaseHoldActive survives a restart since TASK-529, so the way back also works after an upgrade.
- **LEARNING** (95%, mem-375): a ticket names each reader of the state that it changes. The leg does.

---

## Acceptance Criteria

- [ ] After a push that resolves the conflict, the ticket has neither `pilot-needs-human` nor `needs-manual-rebase`.
- [ ] A new conflict gives both labels back, and a pull request that is parked at the limit of the rebases or of the merge attempts has the label `pilot-needs-human`.
- [ ] No second run starts while the pull request is open.

---

## Route

### Phase 1: The repair
- [x] 1. A ticket loses the labels that ask for a person when its conflict is resolved. (#7313)

### Waits for you
- [x] The word on the ticket (12-28).

---

## Out of Scope

- The gate of #6020: it does not know a pull request on the branch of another ticket, and it lets a ticket pass when GitHub does not answer. This is the present rule for each hold.
- The labels after a retarget of the base branch (redriveFailedPRForBaseRetarget).

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| How the labels go away | a new removal; releaseHoldLabels | releaseHoldLabels | It has the rule for a spent retry budget and the log line already |
| The branch of another ticket | remove the labels too; keep them until the merge | keep them | The gate against a second run does not see that pull request |

---

## Verify

The commands are in the Acceptance section of the leg.

---

## Done

- [x] The ticket is merged and reviewed.
- [ ] A release holds it.

---

## Legs

### LEG R1 — repo: qf-studio/pilot — title: fix(autopilot): a ticket stops asking for a person when its merge conflict is resolved — the hold labels leave as soon as autopilot takes the pull request up again

probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Controller\)[[:space:]]reAdoptHeldRebasePR\(
probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Controller\)[[:space:]]releaseHoldLabels\(
probe: absent  qf-studio/pilot func[[:space:]]TestReAdoptHeldRebasePR_HoldLabels\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

When an automatic rebase fails, escalateAndHold in `internal/autopilot/controller.go` holds the pull request and gives the ticket the labels pilot-needs-human and needs-manual-rebase. When a person pushes a new head, reAdoptHeldRebasePR takes the pull request up again and posts a comment, but it leaves both labels on the ticket until the merge. Seen on 2026-12-28 on #7292: taken up again at 14:07Z, labels until 14:34Z.

redriveHeldPR, the same way back for the holds of the CI, removes the labels of its hold through releaseHoldLabels.

## Scope

1. reAdoptHeldRebasePR calls releaseHoldLabels with labelNeedsManualRebase and its own name as the caller, after it has set the new stage and before its log line, in the same place as redriveHeldPR.
2. It makes this call only when the branch of the pull request is the branch of its own ticket: parsePilotGHBranch of prState.BranchName gives prState.IssueNumber. A repair ticket can have its pull request on the branch of another ticket. The gate against a second run (#6020, in `cmd/pilot/handlers.go`) looks only for the branch with the number of the ticket, so there the labels stay until the merge, as today. One comment says this.
3. Four places before the merge set StageFailed and post "Manual intervention is required", but they give the ticket no label: the limit config.MaxMergeAttempts in handleMerging, and the limit config.MaxRebaseAttempts at the automatic rebase, the stacked rebase and the mechanical resolution of go.mod and go.sum. Each one calls one new small helper that adds pilot-needs-human and removes pilot-retry-ready through mutateIssueLabels, as escalateAndHold does, when prState.IssueNumber is above 0. They do not call escalateAndHold, and they do not add needs-manual-rebase, because a new head does not bring such a pull request back. Without this, point 1 removes the labels, and a later stop leaves a parked pull request with no label.
4. The comment of reAdoptHeldRebasePR gets one sentence on the labels.

### Who reads this state
- The admission of a ticket: pilot-needs-human stops a new run. After the removal the gate of #6020 stops it, because the pull request of the branch is open. When GitHub does not answer that lookup, the gate lets the ticket pass; this is the present rule after each other hold too.
- The re-arm of a held row (`cmd/pilot/rearm_needs_human.go`) reads the removal of pilot-needs-human as a sign to run again. It concerns only a row with the status needs_human, and the same gate stops the run. After redriveHeldPR it is the same today.
- escalateAndHold adds both labels again at the next conflict that it holds, and the four places of point 3 add pilot-needs-human. At the limit of maxReadoptAttempts nothing is removed.
- The merge path removes both labels too. A removal of a label that is not there is harmless today and stays so.

### What ends it
- none: no wait, lock or limit changes. releaseHoldLabels makes one read of the ticket and the removals with the context of the poll. When the read fails, the labels stay until the merge, there is a warning, and the pull request goes on.

## Tests

- TestReAdoptHeldRebasePR_HoldLabels in `internal/autopilot/gh4610_test.go`, a table with the recording server: a new head on pilot/GH-67 for the ticket 67 removes both labels, one time each; the same head removes none; at the limit of maxReadoptAttempts it removes none; the ticket has the label of a spent retry budget (github.LabelFailedRetryExhausted), so it removes none; the pull request of the ticket 67 is on the branch pilot/GH-60, so it removes none, and the stage is StageWaitingCI all the same; the read of the ticket fails, so it removes none, and the stage is StageWaitingCI all the same.
- A hold, a new head and a second hold through escalateAndHold: the ticket gets both labels again.
- The four places of point 3: the ticket gets pilot-needs-human one time, and with no ticket number there is no label call. Extend the present test of the merge attempts, and the tests in `internal/autopilot/gh3715_test.go`, `internal/autopilot/conflict_stacked_test.go` and `internal/autopilot/conflict_mechanical_test.go`.
- The present tests of reAdoptHeldRebasePR pass with no change of what they check.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ -run ReAdoptHeldRebasePR` passes; paste the output into the PR body.
- [ ] Leave out the call of releaseHoldLabels -> TestReAdoptHeldRebasePR_HoldLabels fails
- [ ] Leave out the label at the limit of the automatic rebases -> its test in gh3715_test.go fails
- [ ] Leave out the check of the branch -> TestReAdoptHeldRebasePR_HoldLabels fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The gate of #6020 and its rule for a lookup that fails. The other stops: a rejected or expired approval, a confirmed CI timeout, an API outage, wrong required checks and a failed release. Each has its own label, error or way back today, and that stays. redriveHeldPR and the other ways back from a hold. The text of the comments on the pull request.

## Refs

- #7292 (the case) · #4610 (the way back) · #5378 (the labels of the other holds) · #6020 (the gate) · Navigator TASK-706 in this repo

## Refs

- R1 → https://github.com/qf-studio/pilot/issues/7313

---

**Last Updated**: 2026-12-28
