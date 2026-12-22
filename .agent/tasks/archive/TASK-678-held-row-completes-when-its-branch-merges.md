# TASK-678: A held ticket that a person finishes is shown as done — the `needs_human` row becomes `completed` when the pull request of its branch merges

**Status**: ✅ **COMPLETE 12-22 08:20Z, archived: the founder accepts the test evidence (12-21). The proof on the box stays open by observation: the case did not occur up to 12-13.** Before: ⏳ **12-13 13:25Z: the case did not occur on the box. The daemon log has no line "held execution completed after merge of its task branch" from 12-10 15:05Z to 12-13 12:55Z. The proof stays open.** Before: ✅ **12-12 19:23Z: released in v2.338.0 (12-10 15:05Z). The box runs v2.339.0 since 12-12 15:21Z. Open: the box proof (a held ticket that a person finishes from its branch shows `completed`).** Before: ✅ **12-09 15:43Z: the ticket is merged and reviewed, no defect (#6989, PR 6994). It rides the next release.** Before: 🔁 **12-09 13:49Z: filed again as [#6989](https://github.com/qf-studio/pilot/issues/6989).** The first ticket (#6984) made PR 6986; its CI failed on a data race in a test of the package internal/alerts that the change does not touch; the fix ticket #6987 could not push on v2.336.0 (three runs ended as `infra`; the cause is the defect of TASK-674, repaired and not released yet). The session closed #6987 and #6984. Before: 🚀 **12-09 11:55Z: one ticket dispatched with the founder's go (`pilot` + `no-decompose`): [#6984](https://github.com/qf-studio/pilot/issues/6984).**
**Created**: 2026-12-09
**Assignee**: Navigator session (research), then Pilot

---

## Context

**Problem**: Pilot parks a ticket with the status `needs_human` when its pre-PR review reports a blocking defect; the branch `pilot/GH-N` is pushed and the issue gets the label `pilot-needs-human`. The procedure for this hold (`.agent/sops/operations/resolve-pre-pr-review-hold.md`) allows a person to open the pull request from the pushed branch. When that pull request merges and the issue closes, the execution row keeps the status `needs_human`. Seen on 2026-12-09 on a production host: a ticket parked at 09:07Z, a pull request from its branch merged at 09:14Z, the issue closed as done, and the board still showed the hold. The founder asked whether that state is correct.

The row has no effect on other tickets (the overlap rule reads open issues and open pull requests; the re-arm rule needs an open issue). It is wrong in three displays: the "Needs human" count of the metrics, the "held" mark of the dashboard, and the queue history. Each such row asks for a person who has no work left.

No supported path changes the row (research of 2026-12-09):

- `pilot task cancel` refuses a row with a final status.
- The re-arm path (`ReclassifyNeedsHumanForRearm`) needs an open issue and sets the row to `failed` for a new run. For merged work that is wrong.
- The row repair after a merge (`SelfHealExecutionAfterMerge`, `SelfHealExecutionByPRURL`, `ReconcileFailedExecutionAfterMerge` in `internal/memory/store.go`) covers `failed`, `no_op`, `stalled`, `rate_limited`, `infra` and `skipped`. The status `needs_human` is not in the set.
- Autopilot sees the merge: both merge paths in `internal/autopilot/controller.go` call `selfHealForPR` with the issue number, also for a pull request of a `pilot/` branch that a person opened.

**Goal**: when a pull request whose branch is exactly `pilot/GH-N` merges, the newest row of ticket N with the status `needs_human` becomes `completed`, with the URL of the pull request and one event in the ledger. A merged pull request of a different branch changes no held row.

---

## Known Pitfalls & Patterns

- **PITFALL** (95%, terminal-status-without-rearm-probe-kills-operator-recovery): a final status needs its way back. The ticket leaves the re-arm path of `needs_human` as it is: an open issue with the label removed still starts a new run.
- **PITFALL** (GH-3513, in the comment of `selfHealForPR`): a repair of the row of a parent issue at the merge of the first child gave a false success. The new repair never touches a parent row.
- **PATTERN** (GH-6276): `ReconcileFailedExecutionAfterMerge` changes only the newest row of one task and project and returns whether it changed a row. The new function follows it.

---

## Acceptance Criteria

- [ ] A ticket with a `needs_human` row and a merged pull request of the branch `pilot/GH-N` shows `completed` with the pull request URL, in the board, the dashboard and the metrics.
- [ ] A merged pull request of a different branch that closes the same issue leaves the `needs_human` row as it is.
- [ ] An older `needs_human` row below a newer row of the same ticket does not change.
- [ ] The repair runs one time: a second merge scan changes nothing and writes no second event.
- [ ] The procedure document says what happens to the row and to the count.

---

## Route

### Phase 1: The repair
- [x] 1. The daemon sets the held row of a ticket to completed when the pull request of its own branch merges, and the procedure document says so (#6989)

### Side tracks
- (none)

### Waits for you
- (nothing)

---

## Legs

### LEG H1 — repo: qf-studio/pilot — title: fix(autopilot): a held ticket that a person finishes is shown as done — the needs_human row becomes completed when the pull request of its branch merges

probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]ReconcileFailedExecutionAfterMerge\(
probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Controller\)[[:space:]]selfHealForPR\(
probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]LatestNeedsHumanExecution\(
probe: absent  qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]CompleteHeldExecutionAfterMerg[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-678. Pilot parks a ticket with the execution status needs_human when the pre-PR review reports a blocking defect: the branch pilot/GH-N is pushed, no pull request is opened, and the issue gets the label pilot-needs-human. The procedure in `.agent/sops/operations/resolve-pre-pr-review-hold.md` allows a person to open the pull request from that branch. When it merges, the row keeps the status needs_human. Seen on a production host on 2026-12-09: the hold at 09:07Z, the merge at 09:14Z, the issue closed, the board still shows the hold.

The row repair after a merge is in `internal/memory/store.go`. SelfHealExecutionAfterMerge and SelfHealExecutionByPRURL share the clause healOrBackfillCandidateClause (the statuses failed, no_op, stalled, rate_limited, infra, skipped, and a completed row with no final event); needs_human is not in it. ReconcileFailedExecutionAfterMerge changes only the newest failed row of one task and returns whether it changed a row.

Autopilot calls the repair from two merge paths in `internal/autopilot/controller.go`, both through selfHealForPR with the issue number and the pull request URL: the path of a pull request that autopilot tracks (it has prState.BranchName), and the scan of merged pull requests (it has the head branch of the pull request and treats each branch that starts with pilot/ as a Pilot pull request, also one that a person opened). selfHealForPR also repairs the row of a parent issue when all its children are closed.

What must not happen: a needs_human row changes because a pull request of a different branch closed the issue (the held branch is then not merged); a row of a parent issue changes; a row in the status running, queued or pending changes; the re-arm path of needs_human (an open issue with the label removed starts a new run) changes.

## Scope

1. `internal/memory/store.go`: a new method of Store with the name CompleteHeldExecutionAfterMerge, with the arguments task ID, project path and pull request URL, that returns whether it changed a row, and an error. It follows ReconcileFailedExecutionAfterMerge: it reads the newest row of the task (the same order, the same rule for an empty project path); only when that row has the status needs_human it sets completed, sets completed_at, sets pr_url, and writes one ledger event through recordExecutionEventOn in the same transaction (the stage for a merge, with a detail text that says "held, then merged by a pull request of the task branch" and holds the URL). It keeps the error column: the text of the hold is the history of the row. An empty URL changes nothing and returns false. A second call changes nothing and returns false.
2. Do not add needs_human to healOrBackfillCandidateClause. Its comment gets one sentence: a held row is repaired only by CompleteHeldExecutionAfterMerge, when the task branch itself merged.
3. `internal/autopilot/controller.go`: the store interface of the controller (the one that declares ReconcileFailedExecutionAfterMerge and SelfHealExecutionAfterMerge) gets the new method. A new method of Controller, beside reconcileExecutionAfterMerge, calls it for the task GH-N and logs one Info line when a row changed. Both merge paths call it, and only when the head branch of the merged pull request is exactly pilot/GH-N for the issue number N of that call (compare the full name, not a prefix). No call for a parent issue.
4. Each test double of that store interface in the repository gets the method (search for types that implement SelfHealExecutionByPRURL). A double records its arguments.
5. `.agent/sops/operations/resolve-pre-pr-review-hold.md`: in the step about the pull request that a person opens, two sentences: the merge sets the row to completed with the pull request URL, and the ticket leaves the "Needs human" count; a pull request from a different branch does not do this. In the section about metrics, one sentence with the same fact.
6. Tests:
   - `internal/memory/store_test.go`, table-driven, test names that begin with TestCompleteHeldExecutionAfterMerge: the newest row needs_human becomes completed with the URL, completed_at and one event, and its error text stays; a second call returns false and the count of events stays; the newest row failed (or completed, running, queued) with an older needs_human row below it changes nothing; a row of a different project path does not change when a project path is given; an empty URL changes nothing.
   - one more case in the existing test of SelfHealExecutionAfterMerge that pins the clause: a needs_human row is not changed by SelfHealExecutionAfterMerge.
   - `internal/autopilot`, test names that begin with TestHeldRowAfterMerge: the scan of merged pull requests with a pull request of the branch pilot/GH-581 for the issue 581 calls the new method one time with the task GH-581 and the URL; a merged pull request of the branch fix/other whose body closes the issue 581 does not call it; a pull request of the branch pilot/GH-5810 does not call it for the issue 581; the path of a tracked pull request calls it when prState.BranchName is the task branch.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/memory/ -run 'TestCompleteHeldExecutionAfterMerge'` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/memory/ -run 'TestSelfHealExecutionAfterMerge'` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ -run 'TestHeldRowAfterMerge'` passes; paste the output into the PR body.
- [ ] Compare the branch by the prefix pilot/GH-581 -> the case of the branch pilot/GH-5810 fails
- [ ] Take the newest needs_human row in place of the newest row -> the case with an older needs_human row fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A CLI command that changes a row. A repair for the statuses declined, cancelled, canceled or superseded. A repair when the issue closes with no merged pull request of the task branch. The label pilot-needs-human (the merge path removes it today). The re-arm path. Rows that are held today on a host (the repair works at the next merge scan only for a merge inside its window).

## Refs

- Navigator TASK-678 in this repo

---

## Out of Scope

- A command such as "resolve" for an operator. The automatic repair covers the case that was seen.
- A rule for an issue that a person closes with no merge. That row stays `needs_human`; it is a true record of a hold that nobody finished through the branch.
- Old rows on the box. The session reads after the release whether the row of the seen ticket is inside the scan window; no hand edit of the database.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| How the row changes | Add `needs_human` to the shared repair clause; a narrow function for the newest row | The narrow function | The shared clause repairs each row of the task for each pull request that names the issue; a hold must end only when its own branch merged |
| Which merge counts | Each merged pull request that closes the issue; the pull request of the branch `pilot/GH-N` | The task branch | A fix from a different branch does not prove that the held work is on main |
| The error text of the row | Clear it (as the other repairs do); keep it | Keep it | The reason of the hold is the history that a reader wants beside "completed" |
| An operator command | Add `pilot task resolve`; no command | No command | The seen case needs no hand step after this change |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/memory/ -run 'TestCompleteHeldExecutionAfterMerge|TestSelfHealExecutionAfterMerge'
go test -race -count=1 ./internal/autopilot/ -run 'TestHeldRowAfterMerge'
```

---

## Done

- [x] The ticket is merged and reviewed
- [ ] A release holds it and the box runs it
- [ ] The next held ticket that a person finishes from its branch shows `completed` on the board

---

## Refs

- Research of 2026-12-09 (session report): the CLI commands, the store functions that write a status, the merge paths of autopilot, the readers of a `needs_human` row
- Question of the console session of 2026-12-09 about a held ticket with merged work
- GH-6276 (the newest failed row becomes completed after a merge), GH-5414 (the re-arm of a held ticket), GH-3513 (no repair of a parent row at the first child)

---

**Last Updated**: 2026-12-09

## Refs

- H1 → https://github.com/qf-studio/pilot/issues/6989
