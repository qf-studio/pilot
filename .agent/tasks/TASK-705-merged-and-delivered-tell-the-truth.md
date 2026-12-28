# TASK-705: "Merged" means merged, and the delivery rate counts the work that shipped

**Status**: ⏳ **12-28 16:15Z: both tickets are merged and reviewed, no defect: #7304 (PR 7310, in v2.348.4) and #7305 (PR 7311, 15:19Z, waits for the next release). The box runs v2.348.4 since 15:22Z; its start wrote no false "merged", and the start with v2.348.3 wrote one in the same second (10:30:56Z). Open: the check of the new rate on the box after the next release, and one week with no false event (until 2027-01-04).** Before: 🚧 **12-28 15:13Z: M1 (#7304) is merged (PR 7310, 14:15Z) and in v2.348.4. D1 (#7305) has PR 7311, reviewed with no defect found, CI in progress. The new formula on the box data: 355 of 361.** Before: 🚀 **BOTH LEGS DISPATCHED 12-28 13:00Z (founder's word) → M1 [pilot#7304](https://github.com/qf-studio/pilot/issues/7304), D1 [pilot#7305](https://github.com/qf-studio/pilot/issues/7305) (`pilot` + `no-decompose`). D1 waits for M1. Founder's decision: the other steps of the merge scan stay asleep.**
**Created**: 2026-12-28
**Assignee**: Pilot

---

## Context

**Problem** (founder's question of 12-28: the delivery rate fell, but the history shows merged work):
1. The history can say "merged" for a pull request that is not merged. HealFrozenHistoryLadders runs each time the TUI loads its data. It gives each completed run that has a pull request and no final event the event "merged", and it does not ask GitHub. On the box, #7286 got "merged" at 10:30:56Z, 8 seconds after its pull request was opened; PR 7297 merged at 10:53:06Z. Three tickets of the last 30 days have only this false event, and their pull requests closed with no merge (#7216, and #623 and #697 of the console UI).
2. The delivery rate reads only the status `completed`. Work that merged another way does not count. In the 30 days to 12-28, seven tickets with a real "merged" event have no completed run (five on hold for a person, two superseded). Two more tickets failed, and a pull request from another branch closed them (582 of the auth service, 44 of the site); the ledger does not know of that merge at all.

3. The merge scan of autopilot, the only part that could correct both, does nothing in production. It tests the field `merged`, and the pull request list of GitHub does not send that field (only a read of one pull request does). The box log from 12-14 to 12-28 has 17,199 scans and no result. The ledger has no event "self-heal by PR URL" at all. The tests pass because their doubles send the field. So the repair of a held ticket through the scan (TASK-678) also never ran.

The logged rate was 0.9888 on 12-16 and 0.9799 on 12-28 (342 of 349). The fall has two causes: 7 misses in place of 5, and a smaller total (349 in place of 448).

**Goal**:
The word "merged" is in the history only after GitHub reports the merge. The delivery rate says which part of the tried tickets shipped, also when a person or another branch finished the work. The success rate of the runs stays the measure of Pilot alone.

---

## Known Pitfalls & Patterns

- **DECISION** (GH-3928, comment in the merge scan): a merge by a person must not change the merge metrics, the execution rows or the board. Leg D1 writes only an event and changes no status.
- **DECISION** (TASK-678): a pull request of a different branch does not complete a held row. It stays so.
- **PITFALL** (80%, mem-285): `needs_human` was invisible to the counts. Leg D1 keeps the count of the holds as it is.
- **PITFALL** (95%, mem-019): `executions.project_path` holds a path on the disk and not owner/repo. Leg D1 passes the project path of the controller.
- **PITFALL** (95%, go-time-cutoff-vs-sqlite-current-timestamp-timezone): a time that Go binds is in UTC. Leg D1 keeps the present bind of the window.
- **PITFALL** (95%, box-logs-info-debug-lines-never-land): the box has no debug lines. The new event has one line at level info.
- **PITFALL** (SOP release-train-first-release-no-tags): the pull request list does not fill `merged`; test `MergedAt`. Both legs do, and their test doubles send no `merged` field.
- **LEARNING** (95%, mem-375): a ticket names each reader of the state that it changes. Both legs do.

---

## Acceptance Criteria

- [ ] A completed run with an open pull request never shows "merged".
- [ ] A ticket whose pull request merged counts as delivered, also when its run is on hold, superseded or failed.
- [ ] A ticket that a merged pull request from another branch closed counts as delivered, and its row keeps its status.
- [ ] A false "merged" event of the past counts for nothing in the delivery rate.
- [ ] The success rate of the runs and the count of the holds do not change.

---

## Route

### Phase 1: The repairs
- [x] 1. The history says "merged" only after GitHub reports the merge, and it gets each merge that nobody tracked. (#7304)
- [x] 2. The delivery rate counts each ticket whose work merged, also through another branch. (#7305, needs 1)

### Phase 2: After the release
- [ ] 3. The box shows no new false "merged" for one week, and the rate agrees with a count by hand. (operator, needs 2)

### Waits for you
- [x] The dispatch of the two tickets.
- [x] The sleeping part of the merge scan stays as it is (12-28).

---

## Out of Scope

- The other steps of the merge scan (merge metrics, the board, the alert for a wrong base, the release of a merged pull request). They sleep today. A repair of the one condition wakes all of them at one time, with releases and comments on tickets, so it needs its own plan.
- A repair of the old false events. The new count ignores them, and they get no successors. The lifetime counter and the time to merge keep them.
- A look back for merges through another branch from before the release. The two known cases leave the window on about 12-31.
- A ticket that a new ticket replaced (#7216 → #7222). It was tried and not delivered.
- The bootstrap runs in the rate. One failed test run counts today as a miss.
- The lifetime rate by ticket (`pilot_issue_level_success_rate`).
- Merges for trackers other than GitHub that come through another branch.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Who confirms the merge | the heal asks GitHub; the heal leaves pull requests alone and the scan writes the event | the scan | It reads the list from GitHub already, on its ticks and at the start. The memory store has no GitHub client |
| How the scan gets its answer | repair the condition of the loop; a step of its own before the loop that reads `merged_at` | a step of its own | It writes only to the ledger. The repair of the condition wakes release steps that never ran in production |
| How a merge of another branch is stored | the row becomes `completed`; an event of its own | an event of its own | A completed row would make the success rate of the runs false, and a status change can start or stop a retry |
| Name of the event | `merged`; `merged_elsewhere` | `merged_elsewhere` | The weekly count and the time to merge read `merged` as the merge of a Pilot pull request |
| Old false events | delete them; do not count them | do not count them | Their text is fixed, so one condition is enough, and the ledger keeps its history |

---

## Verify

The commands are in the Acceptance section of each leg.

---

## Done

- [x] Both tickets are merged and reviewed.
- [ ] A release holds them.
- [ ] On the box, no event with the text "historical archaeology heal (GH-4368): merged" is newer than the release.

---

## Legs

### LEG M1 — repo: qf-studio/pilot — title: fix(dashboard): the history says "merged" only after GitHub reports the merge — the heal at the start does not guess, and the merge scan reads the merge time

probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]HealFrozenHistoryLadders\(
probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Controller\)[[:space:]]ScanRecentlyMergedPRsAtStartup\(
probe: present qf-studio/pilot func[[:space:]]matchMergedPR\(
probe: absent  qf-studio/pilot func[[:space:]]TestHealFrozenHistoryLadders_LeavesAPullRequestAlone\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

HealFrozenHistoryLadders in `internal/memory/store.go` runs each time the TUI loads its data (hydrateFromStore in `internal/dashboard/tui.go`). It takes each execution row with the status completed and with no final event. When the row has a pull request URL, it writes the event merged with the text "historical archaeology heal (GH-4368): merged" and the URL. It does not know whether the pull request merged.

A normal run has the status completed when its pull request is open: the runner writes only pr_created, and the merge comes later. So a TUI that starts in that time makes the history say "merged". Seen on 2026-12-28: pr_created at 10:30:48Z, the false merged at 10:30:56Z, the real merge at 10:53:06Z. For three tickets the pull request closed with no merge, and the event stays.

The false event does more harm. SelfHealExecutionAfterMerge and SelfHealExecutionByPRURL skip a completed row that has a final event, so the real merge of a pull request with no autopilot state (for example the branch of a Linear ticket) is then never written.

The merge scan must write the real event, but it does nothing in production. ScanRecentlyMergedPRsWithWindow in `internal/autopilot/controller.go` lists the closed pull requests and skips each one with pr.Merged false. The list of GitHub does not send the field merged; only the read of one pull request does. The list sends merged_at. On one host 17,199 scans in 14 days had no result, and the ledger has no event of SelfHealExecutionByPRURL. The tests pass because their doubles send merged. `internal/autopilot/scope_schedule.go` has a comment with the same fact and tests MergedAt.

The sweep for orphaned runs uses the same list. sweepOrphanedRunningExecutions gives all closed pull requests to matchMergedPR, which tests no merge at all. So a pull request that closed with no merge sets an orphaned run to completed with the event merged.

## Scope

1. HealFrozenHistoryLadders takes only the completed rows with no final event and with no pull request URL (NULL and the empty text are both "no URL"). It gives them the event completed with its present text. A row with a pull request URL gets no event and stays a candidate for the scan.
2. A new method of Controller, recordMergesInLedger, with the list of closed pull requests and the cutoff time. ScanRecentlyMergedPRsWithWindow calls it one time, after sweepOrphanedRunningExecutions and before its loop. For each pull request whose branch starts with pilot/, whose MergedAt parses and is not before the cutoff, and whose base is the default branch (resolveMainBranchName), it calls SelfHealExecutionByPRURL with the URL, and completeHeldExecutionAfterMerge with the number of parsePilotGHBranch, the head branch and the URL. It never reads pr.Merged. An error is a warning, and the step goes on with the next one. With no eval store it does nothing.
3. matchMergedPR returns only a pull request whose MergedAt is not empty.
4. The comments of HealFrozenHistoryLadders and of its call in `internal/dashboard/tui.go` say the new rule and its reason: only autopilot, which reads GitHub, writes merged for such a row.
5. Do not change the condition on pr.Merged in the loop of the scan, or a step behind it. Those steps (merge metrics, the board, alerts, releases) never ran in production, and a repair would start all of them at one time. A comment at the condition says this in two sentences. Do not change the self-heal functions, terminalEventStages or healOrBackfillCandidateClause.

### Who reads this state
- The history of the TUI: a completed run with an open pull request shows its real last step (pr_created, ci_passed or awaiting_approval) and then merged.
- GetWeeklyProofInputs, GetLifetimePRCounters and the time to merge (earliestStageOccurrences) read the event merged. They get no false one from the heal any more, and the real one has the time when autopilot sees the merge.
- The run story of the gateway: merged_at is empty until the real merge.
- The status of a row: SelfHealExecutionByPRURL also sets a failed, stalled, infra, no_op, skipped or rate_limited row with exactly that pull request URL to completed, as its comment says. That pull request merged, so this is right. A held row becomes completed only when its own branch merged (#6989).
- A pull request that autopilot tracks: its own path writes merged too. A second merged event of one row is normal today, and each reader takes the first one or counts the row one time.

### What ends it
- The new step: it ends with the list, makes no call to GitHub, and has one short transaction or two for each merged pull request in the window (30 minutes on a tick, at most 30 days at the start). A second scan finds no candidate and writes nothing.
- The orphaned run: a run whose pull request closed with no merge now takes the present path for "no merge found".
- A row whose pull request never merges keeps its last real step, and a close with no merge sets the row to failed or superseded as today.

## Tests

- Change TestHealFrozenHistoryLadders in `internal/memory/gh4368_heal_frozen_history_test.go`: the two cases that expect merged for a pull request URL now expect no event; the case with no URL still expects completed.
- New test TestHealFrozenHistoryLadders_LeavesAPullRequestAlone: a completed row with the event pr_created and a URL. After the heal there is no merged event. Then SelfHealExecutionByPRURL with the same URL writes exactly one merged event, and a second heal and a second self-heal write nothing.
- A completed row whose pull request URL is NULL in the database: the heal gives the event completed and returns no error.
- TestRecordMergesInLedger in the package `internal/autopilot`, a table through ScanRecentlyMergedPRsWithWindow with a GitHub double that sends merged_at and no merged field, as the real list does: a pull request of pilot/LIN-QF-1 and one of pilot/GH-7 are written with their URL; pilot/GH-581 with a held row calls the repair of the held row; a pull request that closed with no merge, a merge before the cutoff, a base that is not the default branch and a branch build/x are not written; no release starts, no comment is posted and the merge metrics do not change; an error on the first one does not stop the second.
- The sweep for orphaned runs: the only pull request of the branch closed with no merge, so the row does not become completed.
- In `internal/dashboard/tui_test.go`: a model that loads from a store with a completed row, the event pr_created and a URL shows the label pr_created and not merged.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/memory/ -run HealFrozenHistoryLadders` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ -run RecordMergesInLedger` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ -run Orphan` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/dashboard/` passes; paste the output into the PR body.
- [ ] Give a row with a pull request URL the event merged again -> TestHealFrozenHistoryLadders_LeavesAPullRequestAlone fails
- [ ] Test pr.Merged in recordMergesInLedger -> TestRecordMergesInLedger fails
- [ ] Leave out the check of MergedAt in matchMergedPR -> the test of the orphaned run fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The false events that are in the ledger today: they stay, and a follow-up does not count them. A completed row whose pull request merged before the time that the start scan reads keeps the label of its last step. A call to GitHub from the memory store or from the TUI. The other steps of the merge scan.

## Refs

- #4368 (the heal) · #4292 (the self-heal writes the event) · Navigator TASK-705 in this repo

### LEG D1 — repo: qf-studio/pilot — title: feat(metrics): the delivery rate counts each ticket whose work merged — also a held or superseded one, and one that a pull request from another branch closed

probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]GetWindowedStats\(
probe: present qf-studio/pilot func[[:space:]]resolveIssueNumFromPR\(
probe: absent  qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]RecordMergeFromOtherBranch\(

Depends on: #{{M1}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

GetWindowedStats in `internal/memory/store.go` gives the delivery rate: the tickets with a completed row, divided by the tickets with a completed or failed row. A ticket is one pair of task_id and project_path. The rate does not know of a merge when the row has another status. Two groups are missing:

- The ledger has a real merged event, but the row is needs_human or superseded. A person opened the pull request from the held branch, or merged the work after a fix ticket went on with it. Seven tickets in the 30 days to 2026-12-28.
- The runs failed, and a person did the work on a branch that does not start with pilot/. The pull request said "Closes #N" and GitHub closed the ticket. ScanRecentlyMergedPRsWithWindow in `internal/autopilot/controller.go` records nothing in the ledger for such a pull request; recordMergesInLedger of #{{M1}} handles only the branches of Pilot. Two tickets in the same 30 days.

Two rules stay. A merge by a person does not change the merge metrics, the execution rows or the board (#3928). A pull request of a different branch does not complete a held row (#6989).

## Scope

1. `internal/memory/store.go`: a new event stage StageMergedElsewhere with the value merged_elsewhere: a pull request that is not of a Pilot branch merged and closed the ticket. It is not in terminalEventStages.
2. A new method of Store, RecordMergeFromOtherBranch, with the arguments task ID, project path and pull request URL. It returns whether it wrote an event, and an error. In one transaction it reads the rows of the task (the exact task_id; the rule for an empty project path is the one of ReconcileFailedExecutionAfterMerge). It writes one merged_elsewhere event on the newest row, with the URL in the text. It writes nothing when: there is no row; the newest row is queued, pending or running; the newest row has a merged_elsewhere event; the URL is empty. It changes no column of executions. A completed row does not stop it: the pull request of Pilot can still be open and close later with no merge, which sets the row to failed.
3. `internal/autopilot/controller.go`, recordMergesInLedger: for a pull request whose branch does not start with pilot/, with the same checks of MergedAt, the cutoff and the base (never pr.Merged, which the list does not send): read each ticket number that its body closes, and call the new method for GH-N with the project path of the controller. The new method is in the interface EvalStore and in each test double of it. One log line at level info when an event was written; an error is a warning, and the step goes on. The loop of the scan does not change.
4. The ticket numbers come from a new expression of its own: the words of GitHub (close, closes, closed, fix, fixes, fixed, resolve, resolves, resolved, in any case, with an optional colon) before #N, each match in the body, each number one time. Do not change closesIssueRe, and do not read "Parent: GH-N".
5. GetWindowedStats: a row is shipped when its status is completed, or it has a merged_elsewhere event, or it has a merged event whose text does not start with "historical archaeology heal". Those heal events are from before #{{M1}} and are not proof of a merge. IssuesDelivered counts the tickets with a shipped row. IssuesAttempted counts the tickets with a completed or failed row or a shipped row, so the rate is never above 1. All other fields keep their present rule: the cost, AttemptCompleted, AttemptFailed, AttemptSuccessRate and AttemptNeedsHuman.
6. buildStageInfo in `internal/dashboard/stage_strip.go` ignores a merged_elsewhere event completely, so the label and the meter of a row are as before.
7. The comment of WindowedStats, the help texts of pilot_window_delivery_rate and pilot_window_cost_per_delivered_usd in `internal/gateway/prometheus.go`, and the row "Rolling-window headline cost/success" in `.agent/system/FEATURE-MATRIX.md` say the new meaning in one sentence each.

### Who reads this state
- The delivery rate and the cost per delivered ticket: the TUI cost card, the gateway metrics route, the MCP tool pilot_metrics and the two Prometheus gauges. All call GetWindowedStats, so all change together.
- The status of the row does not change. So the retry, the re-arm of a held ticket, the claim of a generation, the history and the brief are as before.
- The new event is not merged, so the weekly count of merges, the time to merge, the lifetime counters and merged_at of the run story do not see it.

### What ends it
- none: no wait, lock or limit changes. The new step makes no call to GitHub: the list of pull requests that the scan has already read holds the body, the base and merged_at. The transaction is a few reads and one insert.

## Tests

- TestRecordMergeFromOtherBranch, a table: newest row failed, stalled and needs_human (one event, the row is unchanged); newest row completed (one event, and after a change of the row to failed the ticket still counts as delivered); newest row running; no row; a row of another project; the task GH-58 does not touch GH-582; an empty URL; a second call returns false; an older row with the event and a newer failed row with none (the newer row gets one).
- TestGetWindowedStats_ShippedWork, a table: needs_human with a real merged event is attempted and delivered; superseded with a real merged event also; failed with merged_elsewhere also; failed with only a heal event is attempted and not delivered; needs_human with no event is in neither count; a ticket with a failed row and a completed row counts one time. AttemptSuccessRate and AttemptNeedsHuman are equal with and without the events.
- TestScanMergedFromOtherBranch in the package `internal/autopilot`, with a GitHub double that sends merged_at and no merged field: a merged pull request of the branch build/x with "Closes #582." and "fixes: #44" calls the method for GH-582 and GH-44 one time each; a body with only "Parent: GH-5" or "see #6" makes no call; a base that is not the default branch, a pull request closed with no merge, and a merge before the window make no call; a branch pilot/GH-7 makes no call of the new method; the self-heal functions are not called for the branch build/x.
- A needs_human row and a failed row with a merged_elsewhere event have the same StageInfo as with no such event.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/memory/ -run WindowedStats` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/memory/ -run RecordMergeFromOtherBranch` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ -run ScanMergedFromOtherBranch` passes; paste the output into the PR body.
- [ ] Count a heal event as a merge -> TestGetWindowedStats_ShippedWork fails
- [ ] Leave the shipped rows out of IssuesAttempted -> TestGetWindowedStats_ShippedWork fails
- [ ] Set the row to completed in RecordMergeFromOtherBranch -> TestRecordMergeFromOtherBranch fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

Merges from before the release that the scan no longer reads. A ticket that is running at the merge and ends after the scan window: it is not counted. A closing word inside a code block. A closing word with the name of another repository. Trackers other than GitHub. The lifetime rate by ticket (GetIssueLevelCounts). A ticket that a new ticket replaced: it was tried and not delivered.

## Refs

- #4735 (the window) · #3928 (a merge by a person) · #6989 (the held row) · Navigator TASK-705 in this repo

## Refs

- M1 → https://github.com/qf-studio/pilot/issues/7304
- D1 → https://github.com/qf-studio/pilot/issues/7305

- Research of 2026-12-28 in this session: the logged rate on the box, the events of the ledger, PR 7219 and PR 7297.

---

**Last Updated**: 2026-12-28
