# TASK-667: Dashboard history — a failed, stalled or held row shows its outcome, not the word "running"

**Status**: ✅ **DONE 2026-12-02 11:45Z — archived.** The founder's screenshot of the history zoom view on v2.331.3 shows the new labels: GH-582 and GH-44 read "stalled", GH-6852 reads "held", LIN-QF-312 reads "failed"; no failed row reads "running". Before: ✅ **12-02 11:31Z: RELEASED in v2.331.3** (a hand tag on `d85ad89c3` after the founder's word "Release"; the local push gate passed at the first try; release 11:28Z). The box daemon runs it (build metric 2.331.3 at 11:30Z). **Open: the look at a failed row.** The history panel of the box shows five rows at 11:31Z, each one merged, so no failed row is on the screen; the dashboard pane also shows the banner "2.331.2 -> v2.331.3 available". The founder sees the rows in the zoom view. Before: ✅ **12-02 10:45Z: the ticket merged (#6881 → PR#6882, 10:43Z, `d85ad89c3`) and is reviewed after the merge (https://github.com/qf-studio/pilot/pull/6882#issuecomment-7342934353): the package tests pass, three mutations each fail the intended test, no defect.** One note: a run that failed in CI showed `ci_failed` and shows `failed` now; the meter keeps the CI step. Open: a release (v2.331.2 does not hold it), then a look at a failed row on the box dashboard. Before: 🚀 **The ticket is DISPATCHED 2026-12-02 10:15Z → [pilot#6881](https://github.com/qf-studio/pilot/issues/6881) (`pilot` + `no-decompose`).** Nothing is held. Planned 2026-12-02. Founder go: 12-02 ("Approved, go" on the list with "a ticket for the dashboard label"). One ticket.
**Created**: 2026-12-02
**Assignee**: Pilot

---

## Context

**Problem**: on 2026-12-02 the founder asked about history rows with a failed icon and the word "running" ("How should I understand this, failed, but running?"). The row shows two facts. The icon is the outcome of the run. The word is the last stage that the run reached. A run that failed in the agent stage reads "✗ … running". A run that is held for a person reads "· … running".

**Facts (read on main, 12-02)**:

- stageInfoForExecution in `internal/dashboard/stage_strip.go` builds the label from the event stream. For the statuses in mutedOutcomes it puts the status word in the label. The statuses failed and stalled keep the stage word by design (GH-4212: "show where the run died"). The status needs_human has no rule and keeps the stage word too.
- The label column of a history row is 10 characters wide (stageLabelWidth in `internal/dashboard/tui.go`). The text "failed @ running" has 16 characters and does not fit.
- The meter of 7 steps beside the label shows the reached stage already (StageInfo.Reached), and its failed colour comes from StageInfo.Failed.
- resolveHistoryStatus is the one resolver for each history call site (the main view and the zoom view).

**Goal**: the label of a failed, stalled or held row is the outcome word. The meter keeps the place where the run stopped. No layout change.

---

## Known Pitfalls & Patterns

- **LEARNING** (mem-309): before a statement about the dashboard layout, read where the width comes from. The label column is a constant of 10 characters; the design fits it.
- **PITFALL** (mem-151): helper code with tests that no production path calls. The change is in the resolver that each history call site already uses; no new helper.
- **PITFALL** (mem-363): a ticket must say what the agent does when a test fails that its change cannot cause.

---

## Acceptance Criteria

- [ ] A row with the status failed and events to the stage running has the label "failed", and its meter fields are unchanged.
- [ ] A row with the status stalled has the label "stalled".
- [ ] A row with the status needs_human has the label "held".
- [ ] A row with no events is unchanged (no label).
- [ ] A row that is running, completed or in a muted outcome is unchanged.

---

## Route

### Phase 1: The label
- [x] 1. A failed, stalled or held history row shows its outcome word; the meter keeps the stage (#6881)

### Waits for you
- [ ] Nothing.

---

## Implementation

### LEG H1 — repo: qf-studio/pilot — title: fix(dashboard): a failed, stalled or held history row shows its outcome word — the label no longer reads "running"

probe: present qf-studio/pilot func[[:space:]]stageInfoForExecution\(
probe: present qf-studio/pilot func[[:space:]]resolveHistoryStatus\(
probe: present qf-studio/pilot func[[:space:]]TestStageInfoForExecution_StalledKeepsRung\(
probe: absent  qf-studio/pilot func[[:space:]]TestStageInfoForExecution_OutcomeLabel

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-667. A history row of the dashboard has an icon for the outcome of the run and a label for the last stage that the run reached. A run that failed in the agent stage shows a failed icon and the label "running", and a reader takes it for a run that is still in progress. The function stageInfoForExecution in `internal/dashboard/stage_strip.go` calls buildStageInfo and then puts the status word in the label for each status in mutedOutcomes. The statuses failed, stalled and needs_human keep the stage label. The label column is 10 characters wide (stageLabelWidth in `internal/dashboard/tui.go`). The meter beside the label shows the reached stage from the field Reached and the failed colour from the field Failed.

Keep the change small: only the two files named in the scope.

## Scope

1. In stageInfoForExecution: when the StageInfo of buildStageInfo is known (the field Known is true) and the status is failed, the label is "failed"; when the status is stalled, the label is "stalled"; when the status is needs_human, the label is "held". The fields Reached, Failed, Known and Muted keep the values that they have today.
2. A row with no events (Known is false) keeps the result of today for these three statuses.
3. buildStageInfo, mutedOutcomes and displayStatus do not change.
4. The comments of stageInfoForExecution and of mutedOutcomes say the new rule: the label names the outcome, the meter shows where the run stopped.
5. In `internal/dashboard/stage_strip_test.go`: TestStageInfoForExecution_StalledKeepsRung expects the label "stalled" with Reached 3 (rename it so that the name fits). A new table test with a name that starts with TestStageInfoForExecution_OutcomeLabel has these rows: failed with events to running (label "failed", Reached is the position of running, Failed true); stalled with events to commit; needs_human with events to running (label "held", Failed false); failed with no events (the empty StageInfo); running with events to running (label "running"); completed with events to merged (unchanged). Update each other test of the package that expects a stage label on a failed or stalled row from resolveHistoryStatus or stageInfoForExecution; do not change tests of buildStageInfo.

When a test fails for a reason that this change cannot cause, do not change that test and do not change code outside the scope. Name the test and its output in the PR body.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/dashboard/` passes; paste the output into the PR body.
- [ ] Remove the rule for the status failed -> the row "failed with events to running" fails.
- [ ] Apply the rule also when Known is false -> the row "failed with no events" fails.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The width of the label column. The icon of a row. The meter. The desktop app and the web console. Any file other than `internal/dashboard/stage_strip.go` and `internal/dashboard/stage_strip_test.go`, and other test files of the package only where a test expects the old label.

## Refs

- Navigator TASK-667 in this repo · GH-4212 (the label of a failed row) · GH-4368 · GH-4537

---

## Out of Scope

- A wider label column with the outcome and the stage in one text ("failed@running"). It takes 8 characters from the title.
- The same label in the desktop app and the web console.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Label of a failed row | "failed @ running" in a wider column; the outcome word in the column of today | The outcome word | The column has 10 characters; the meter shows the stage already |
| Word for needs_human | "needs_human"; "held" | "held" | "needs_human" has 11 characters and does not fit |
| Place of the rule | buildStageInfo; stageInfoForExecution | stageInfoForExecution | The rule depends on the status, as the rule for muted outcomes does |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/dashboard/
```

---

## Done

- [x] The ticket is merged and reviewed after the merge.
- [x] A release holds the change; a failed row on the box dashboard reads "failed".

---

## Refs

- The founder's question of 2026-12-02 with a screenshot of the history panel

---

**Last Updated**: 2026-12-02

## Refs

- H1 → https://github.com/qf-studio/pilot/issues/6881
