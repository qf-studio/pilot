# TASK-688: Control tools, review repairs — an operator pause holds the self-upgrade, the upgrade call gives a true answer, and the admission tools say what they did

**Status**: ✅ **COMPLETE 12-22 08:20Z, archived: released in v2.344.0. The box proof of the pause PASSED on 12-17 (recorded in TASK-690): paused 08:46Z, the owner `operator` still listed at 09:41Z after the release v2.345.1, the log line of the upgrade that waits, then the resume and the upgrade. The known limits stay by the founder's decision.** Before: ✅ **12-16 13:30Z: released in v2.344.0 (12-16 13:29Z, a hand tag with the founder's word; the founder box runs it since 13:29Z, source: the box through MCP). The tag push went past the pre-push gate with `--no-verify`, by the founder's decision: the gate failed on the laptop at one test of the `executor` package (`TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts`, 5 of 5 times on macOS, also on the code of v2.343.1, cause: two runs create a branch in one clone; repair in [TASK-689](TASK-689-two-run-tests-use-worktree-isolation.md)); the evidence in its place was the green CI of the release commit `603f0e462` and the 7 other gate steps. Open: the box proof of the Done section. It needs one MORE release: the hold of the self-upgrade exists only from v2.344.0, so the pause is set on v2.344.0 and the next release must not end it.** Before: ✅ **12-16 11:25Z: each ticket of this task is merged: #7105 (PR 7110), #7111 (PR 7117), #7112 (PR 7118), #7120 (PR 7123), #7125 (PR 7128, 12-16 11:24Z), and the engine's own follow-up of PR 7110 (PR 7119). On main, in no release yet (the newest release is v2.343.1; the founder box runs it). Each pull request had a session review (level high) and one research pass that verified the findings. Session review of PR 7128, verified on the pull request head: no blocking fault; the status line asks for a resume call only when the operator is one of the owners (seven owner sets walked), a log line says resumed only when no owner is left, a new owner of a pause is logged at Info, no other caller changed. KNOWN LIMITS, verified and left open by the founder's decision of 12-16 to stop the repair rounds: (1) with `auto_hot_upgrade: false` an upgrade call that got operator_pause does not start after the resume, though the tool text says so; (2) the stale release alert is silent for each operator pause, and the version checker still writes one warning line at each check; (3) a control call is answered `accepted` in a window of milliseconds while a pass of the version checker, the dashboard key or the ticker runs, and a pass that does not own the claim clears it: after a failed first attempt a second attempt runs (repeated work, nothing destructive); (4) a pause that starts while the release is downloaded is lost at the restart; (5) the billing pause: its two release paths clear the held flag under the mutex and resume after the unlock, so an arm in that gap leaves the flag set and admission open; very rare, the next retry timer clears it and a task in that window fails closed; (6) the self-upgrade line "drain timed out — admission reopened" is written also when the operator pause still holds; the resumed or stays-paused line reads the owners in a second lock step; (7) tests: the retry path of the billing pause has no log test, the race test of the billing pause has no seam, one test sits between the doc comment and the function of a different test. Open: the release; then the box proof of the Done section (pause through the MCP tool, wait for one release, the status still lists the owner `operator` and the old version, resume, the daemon upgrades).** Before: 🚀 **A2 DISPATCHED 12-16 10:33Z → [pilot#7125](https://github.com/qf-studio/pilot/issues/7125) (`pilot` + `no-decompose`): the admission pause texts are true. Founder decision 12-16 (one ticket of three offered): the status texts of admission; NOT chosen: the upgrade call keeps a held request, and the bootstrap end event in one statement. #7120 is merged (PR 7123, 12-16 09:52Z). Session reviews of the night merges, each verified by a research pass on main: PR 7117 (6 live points, 1 important), PR 7118 (6 live, 1 important, repaired by A2), PR 7123 (2 important). KNOWN LIMITS, verified and left open by the founder's decision: (1) with `auto_hot_upgrade: false` an upgrade call that got operator_pause does not start after the resume, though the tool text says so; (2) the stale release alert is silent for each operator pause, and one warning line is still written at each check; (3) a control call is answered `accepted` in a window of milliseconds while a pass of the version checker, the dashboard key or the ticker runs, and a pass that does not own the claim clears it: after a FAILED first attempt a second attempt runs (repeated work, nothing destructive); (4) a pause set while the release is downloaded is lost at the restart. Root cause noted: several of these faults came from the ticket texts of this session (memory `ticket-rule-must-name-every-writer-and-every-entry-point`).** Before: 🚀 **U1 DISPATCHED 12-16 09:09Z → [pilot#7120](https://github.com/qf-studio/pilot/issues/7120) (`pilot` + `no-decompose`). Nothing of this task is held. Merged in the night of 12-15: #7111 (PR 7117, the hold is complete), #7112 (PR 7118, the admission tools), and PR 7119 (GH-7114, a follow-up that the engine made from its own review of PR 7110). On main, in no release yet. Open: the session reviews of PR 7117, PR 7118, PR 7119; the box proof of the hold after the next release.** Before: 🚀 **P2 and A1 DISPATCHED 12-15 20:59Z → [pilot#7111](https://github.com/qf-studio/pilot/issues/7111) (the hold is complete) and [pilot#7112](https://github.com/qf-studio/pilot/issues/7112) (the admission tools say what they did), each `pilot` + `no-decompose`. #7105 is merged (PR 7110, 20:57Z; on main, in no release yet). Held: LEG U1 (the upgrade call) until #7111 is merged, because it edits the function that #7111 adds.** Before: 🔎 **12-15 20:40Z: session review of PR 7110 (#7105), level high, verified by one research pass on the pull request head: the main case is repaired (a pause before an upgrade request holds the upgrade). Two gaps: a pause that starts while the upgrade waits for runs is still lost at the restart; with `auto_hot_upgrade: false` a held upgrade never starts after the resume. Four small faults. No block for the merge. Repair: LEG P2, which also puts one pass of the loop into a function with tests. New order: P1, then P2 and A1 together, then U1 (it builds on the function of P2).** Before: 🚀 **P1 DISPATCHED 12-15 19:42Z → [pilot#7105](https://github.com/qf-studio/pilot/issues/7105) (`pilot` + `no-decompose`), with the founder's go ("Hold the upgrade", "Plan and dispatch all"). Held: LEG U1 (the upgrade call) and LEG A1 (the admission tools) until #7105 is merged, because P1 edits the pause warning and the upgrade request code that they edit too; they then go together. Change against the question round: the third ticket does not start together with the first.** Before: 📝 **12-15 19:42Z: planned from the session reviews of PR 7057 and PR 7063 (level high) and two research passes on `origin/main`.**
**Created**: 2026-12-15
**Assignee**: Pilot (legs), the session (plan, reviews)
**Parent**: [TASK-683](../TASK-683-mcp-control-tools.md) (MCP control tools) · **Sibling**: [TASK-685](TASK-685-upgrade-state-true-from-daemon-start.md) (upgrade state from the start)

---

## Context

**Problem**:
The control tools are live on the founder box since 12-15. Two of their pull requests had no session review: PR 7057 (admission pause and resume) and PR 7063 (upgrade start). The reviews of 12-15 found 14 points. Research on `origin/main` (v2.343.1) confirmed 8 as live; later repairs (#7089, TASK-685) already cover the others.

1. **Important.** An operator pause of admission is a set of owners in the memory of the dispatcher. The self-upgrade does not look at it. A paused daemon has no run to wait for, so the upgrade ends with a new process a few minutes after a release, and the new process starts with admission open. A pause that an operator set for an incident ends with no resume call and with no log line.
2. The upgrade call (`RequestUpgrade` of the upgrade requester in `cmd/pilot/upgrade.go`) reads "busy" from the upgrade phase and from a full channel. Between the receive of the request and the first phase of the upgrader both say "free". A second call in that window is accepted, and a second attempt runs when the first one ends with a failure.
3. With no result of a version check (a failed check, a Homebrew install) the call answers `no_update`. A client reads that as "up to date".
4. The MCP tool `pilot_upgrade_start` has the mark idempotent. With point 2 a repeat call can start a second attempt.
5. The feature matrix names only the admission tools as the tools that change state.
6. Two pause calls at the same moment can each write the pause warning.
7. `pilot status` prints no line for an operator pause, and promises a resume time while a second owner still holds.
8. A resume call with no pause of that owner logs "dispatcher admission resumed" and wakes each worker. One test reads the warning level from the wrong log line.

**Goal**:
An operator pause stays in force until the operator ends it or the daemon is restarted by hand. The upgrade call tells the caller what the daemon really does. The admission tools and `pilot status` show an operator pause.

---

## Known Pitfalls & Patterns

- **PITFALL** (95%, mem-209): the self-upgrade starts the new binary with the old process and its start state. → P1 treats the upgrade as "a start that the operator did not make" and holds it; it does not try to carry the pause into the new process.
- **PITFALL** (95%, unwired-config-field-validated-but-dead): a value that a test sets by hand proves nothing about the start code. → each leg has one test through the real constructor or the real handler, not only a unit of the helper.
- **Session fact (12-15)**: tickets that edit the same place of one file run one after the other. → U1 and A1 wait for P1: all three edit the control handlers or the upgrade request code.

---

## Acceptance Criteria

- [ ] With the operator pause in force, the self-upgrade does not start; it starts after the resume with no new call.
- [ ] The upgrade call during an operator pause answers 409 with the result `operator_pause`.
- [ ] A second upgrade call after the daemon took the first request answers `busy` until that attempt ends.
- [ ] With no version check result the upgrade call does not answer `no_update`.
- [ ] `pilot status` prints one line for an operator pause.
- [ ] One pause warning for two pause calls at the same moment; no "resumed" line for a resume with no pause.

---

## Route

### Phase 1: The pause is safe
- [ ] 1. The self-upgrade waits while an operator pause of admission is in force (LEG P1)

### Phase 2: True answers
- [ ] 2. The hold is complete: a pause set while the upgrade waits stops the install, and a held upgrade starts after the resume (LEG P2) (needs 1)
- [ ] 3. The admission tools write one warning, no false resume line, and the status command shows an operator pause (LEG A1) (needs 1)
- [ ] 4. The upgrade call starts no second attempt and says when it has no version check result (LEG U1) (needs 2)
- [ ] 5. The admission pause texts are true: the status line, the resume log lines, a new pause owner (LEG A2) (needs 3)

### Waits for you
- [ ] Nothing. Safe habit until step 1 is released: after a pause, read the status after each release and pause again when the pause is gone.

---

## Implementation

### Phase 1: LEG P1
**Goal**: the only automatic start of the daemon respects the operator pause.

**Files**:
- `cmd/pilot/main.go` - the consumer of upgrade requests
- `cmd/pilot/upgrade.go` - the helper and the requester
- `internal/gateway/server.go`, `internal/gateway/control.go` - the new result, the text of the pause warning
- `internal/mcpserver/tools.go`, `.agent/system/FEATURE-MATRIX.md` - the tool text and the matrix row

### Phase 2: LEG U1 and LEG A1
**Goal**: no second attempt, true answers, a visible pause.

**Files**:
- U1: `cmd/pilot/upgrade.go`, `cmd/pilot/main.go`, `internal/gateway/server.go`, `internal/gateway/control.go` (the upgrade handler), `internal/mcpserver/tools.go`, `.agent/system/FEATURE-MATRIX.md`
- A1: `internal/executor/dispatcher.go`, `internal/gateway/server.go` (the admission interface), `internal/gateway/control.go` (the admission handler), `cmd/pilot/commands.go`, tests

---

## Out of Scope

- A stored pause that survives a crash or a hand restart (the founder chose the hold of the upgrade, 12-15).
- A fresh version check inside the upgrade call: the call uses the last check, at most 5 minutes old; U1 says so in the tool text.
- An identity for each caller of a control route.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Repair of the lost pause | hold the self-upgrade; store the pause and apply it at each start; both | **hold the self-upgrade** (founder, 12-15) | About 15 lines and no stored state; a stored pause needs an expiry or a loud status so a forgotten pause does not hold a daemon after a restart. |
| Answer of the upgrade call during an operator pause | `busy`; a new result | **new result `operator_pause`, status 409** | `busy` says "an upgrade runs"; the caller must learn that a resume is necessary. |
| Guard against a second attempt | a phase set at the receive; a claim flag that the requester owns | **claim flag** | The phase belongs to the upgrader and has other readers (the status route); a flag set at the send and cleared at each end of the attempt has no window. |
| Answer with no version check result | `no_update`; `not_supported`; a new result | **new result `no_version_check`, status 503; Homebrew gets `not_supported`, status 501** | "No newer release" and "the daemon does not know" are different facts for an operator. |
| Order of the legs | all three together; P1 then U1 and A1 together; a full sequence | **P1, then U1 and A1 together** | P1 edits the pause warning and the upgrade request code, which A1 and U1 edit too; U1 and A1 touch different functions. Told to the founder as a change: the question round said that the first and the third ticket start together. |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./cmd/pilot/ ./internal/gateway/ ./internal/mcpserver/ ./internal/executor/ -run 'UpgradeRequester|UpgradeHeld|ControlUpgrade|ControlAdmission|MCPServerControl|AdmissionPauseLine|PauseAdmission|ResumeAdmission'
```

---

## Done

- [ ] P1, U1 and A1 are merged and released.
- [ ] Box proof for P1 (no spend): pause admission through the MCP tool, wait for one release, the status still lists the owner `operator` and the old version; resume; the daemon upgrades.

---

## Legs

### LEG P1 — repo: qf-studio/pilot — title: fix(upgrade): the self-upgrade waits while an operator pause of admission is in force — the pause no longer ends with the next release, and the upgrade call answers operator_pause

probe: present qf-studio/pilot const[[:space:]]AdmissionPauseOwnerOperator[[:space:]]=
probe: present qf-studio/pilot const[[:space:]]selfUpgradeAdmissionPauseOwner[[:space:]]=
probe: present qf-studio/pilot func[[:space:]]\(r[[:space:]]\*upgradeRequester\)[[:space:]]RequestUpgrade\(
probe: absent  qf-studio/pilot func[[:space:]]upgradeHeldByOperatorPaus[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-688. The control route POST /api/v1/control/admission/pause sets a pause of admission for the owner `executor.AdmissionPauseOwnerOperator`. The pause is one entry in a map in the memory of the dispatcher (`PauseAdmissionFor` in `internal/executor/dispatcher.go`). The handler writes a Warn line: "the pause stays until a resume call or the next start of the daemon".

The self-upgrade is a loop in `cmd/pilot/main.go` that reads `upgradeRequestCh`. The version checker puts a request there when it sees a newer release; the control route POST /api/v1/control/upgrade does the same through `RequestUpgrade` in `cmd/pilot/upgrade.go`. The loop checks only that an update exists. Then it pauses admission for its own owner (`selfUpgradeAdmissionPauseOwner`), waits for the active runs, installs the release and replaces the process. The new process starts with an empty map of pause owners.

So a daemon that an operator paused upgrades itself at the next release: no run is active, the wait ends at once, and the new process admits tickets. No resume call was made and no line says that the pause ended.

## Scope

1. `cmd/pilot/upgrade.go`: one helper `upgradeHeldByOperatorPause(owners []string) bool`. It is true when the list has `executor.AdmissionPauseOwnerOperator`.
2. `cmd/pilot/main.go`, the loop that reads `upgradeRequestCh`: after the check "no update available" and before `upgrade.NewHotUpgrader`, read the owners from the admission status of the dispatcher. When the helper is true: write one Warn line "self-upgrade waits: an operator pause of admission is in force" with the version that waits, show the same text with `upgradeNotifyLog`, and go to the next request. Do not pause admission for the upgrade owner, do not build the upgrader. A nil dispatcher means "not held".
3. The upgrade must start after the resume with no new call. Read `internal/upgrade/checker.go` and say in the pull request whether the checker calls its update callback at each check while an update exists. When it does, nothing more is necessary. When it calls it only one time for one version, the loop puts the request back itself: one timer in the same select of the loop, 60 seconds, that sends to the channel without a block; write a test for it.
4. `internal/gateway/server.go`: a new value of the type `UpgradeRequestResult`: `UpgradeRequestOperatorPause` with the text "operator_pause". `internal/gateway/control.go`, the handler of the upgrade route: this result gets status 409, the same body shape as the other results, and the audit word "operator_pause".
5. `cmd/pilot/upgrade.go`, the upgrade requester: a new field that returns the pause owners (a function, nil in a test that does not need it). `RequestUpgrade` answers the new result when the helper is true. Check this after the "no update" check and before the busy check, and send nothing to the channel. Set the field at the place in `cmd/pilot/main.go` that builds the requester.
6. `internal/gateway/control.go`, the Warn line of the pause handler: new text "admission paused by the operator: the pause stays until a resume call, a crash or a hand restart of the daemon; the self-upgrade waits while it is in force". Change no other part of the admission handler.
7. `internal/mcpserver/tools.go`: the description of `pilot_admission_pause` says that the self-upgrade waits during the pause; the description of `pilot_upgrade_start` names the answer operator_pause. `.agent/system/FEATURE-MATRIX.md`: the sentence of the control row about the pause ("the pause stays until a resume call or the next start of the daemon") gets the new rule. `docs/content/features/mcp-server.mdx`: the same rule in one sentence, when the page names the pause.
8. Tests, table-driven:
   - `cmd/pilot/upgrade_request_test.go`: `TestUpgradeHeldByOperatorPause` (no owners, only the upgrade owner, the operator owner, both). In `TestUpgradeRequester`: with the operator owner and an update, the result is operator_pause and the channel stays empty; with no update the result stays no_update.
   - `internal/gateway/control_upgrade_test.go`, `TestControlUpgradeResults`: one row for the new result: status 409, the body, one audit line with "operator_pause".
   - `internal/mcpserver/control_test.go`, `TestMCPServerControlUpgrade`: the tool gives the body of the 409 answer to the caller.
   - One test of the loop decision: extract the decision of point 2 so a test can call it with a fake owners source and assert "held" and "not held"; the test must fail when the check is removed from the loop code path that the daemon runs.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ ./internal/gateway/ ./internal/mcpserver/ -run 'UpgradeRequester|UpgradeHeld|ControlUpgrade|MCPServerControlUpgrade|ControlAdmission'` passes; paste the output into the PR body.
- [ ] Remove the operator check from the loop decision -> its test fails
- [ ] Answer busy for the operator pause in RequestUpgrade -> the case of TestUpgradeRequester fails
- [ ] Map the new result to status 202 -> the row of TestControlUpgradeResults fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A stored pause that survives a crash or a hand restart. The guard against a second upgrade attempt, the answer with no version check result and the idempotent mark of the upgrade tool (a later issue of TASK-688). The race of two pause calls, the resume log line and the status command (a later issue of TASK-688). A pause owner that is not the operator: the usage limit, the billing pause and the breaker do not hold the upgrade.

## Refs

- Navigator TASK-688 in this repo
- Navigator TASK-683 (the control tools); PR 7057 and PR 7063 (the changes that this issue completes)

### LEG P2 — repo: qf-studio/pilot — title: fix(upgrade): the hold of the self-upgrade is complete — an operator pause set while the upgrade waits for runs stops the install, a held upgrade starts after the resume with auto upgrade off too, and the hold writes one log line

probe: present qf-studio/pilot func[[:space:]]decideSelfUpgrade\(
probe: present qf-studio/pilot func[[:space:]]upgradeHeldByOperatorPause\(
probe: absent  qf-studio/pilot func[[:space:]]runUpgradeReques[t]\(
probe: absent  qf-studio/pilot ErrUpgradeHel[d][[:space:]]+=

Depends on: #{{P1}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{P1}} merged first: that issue adds the hold that this issue completes.

Navigator TASK-688. #{{P1}} made the loop in `cmd/pilot/main.go` that reads `upgradeRequestCh` drop an upgrade request while the pause owner of the operator holds admission (`decideSelfUpgrade` in `cmd/pilot/upgrade.go`), and made the upgrade call answer operator_pause. A review found two gaps and four small faults:

- The check runs one time for one request, before `PerformHotUpgrade` in `internal/upgrade/hot.go`. That function waits for the active runs (30 minutes), and after that limit it opens admission again and waits with no limit. An operator can pause in that time. Nothing reads the pause owners again before the install and the restart, so the pause is lost. In the same time the upgrade call answers operator_pause, which says that the upgrade waits.
- A held request is not kept. The version checker sends a new request at each check, but only when the config value `upgrade.auto_hot_upgrade` is true. With it false, an upgrade call that got operator_pause never starts after the resume, and the answer text says that it starts by itself.
- Each held request writes one Warn line and one notice line. With auto upgrade on that is two lines each 5 minutes for the full pause.
- The stale release callback of the version checker (registered above the loop) sends the alert "self-upgrade may not be firing" while the hold is on purpose.
- The dashboard key u sets the upgrade panel to "in progress" before it sends the request (`internal/dashboard/zoom.go`); the held arm of the loop sends no message that sets the panel back.
- The test of #{{P1}} calls only `decideSelfUpgrade`. No test fails when the held arm is removed from the loop.

## Scope

1. `internal/upgrade/hot.go`: the type `HotUpgradeConfig` gets the field `BeforeInstall func() error`. `PerformHotUpgrade` calls it one time, after the wait for the active runs returns with no error and before the state "installing" is emitted. A nil field means no check. When it returns an error: emit the idle state, do not install, and return that error. Add the exported error value `ErrUpgradeHeld` in the same package.
2. `cmd/pilot/upgrade.go`: move one pass of the loop into a function `runUpgradeRequest`. Its inputs are small function values, so a test can drive it with fakes: the decision (the version info and the result of `decideSelfUpgrade`), the notice to the dashboard, the upgrade step (it builds the hot upgrader and calls `PerformHotUpgrade`), the resume of the upgrade owner, and the failure report. It also gets a pointer to a small state with one bool, pending.
3. The pass, in order: "no update" keeps the behaviour of today and clears pending. "Held by the operator": when pending was false, write the Warn line and the notice line of #{{P1}} one time; each later held pass writes one Debug line; set pending; send `dashboard.NotifyUpdateAvailable` with the version info so the panel shows "available" again; return. Else run the upgrade step. When its error is `upgrade.ErrUpgradeHeld` (use errors.Is): resume the upgrade owner, set pending, write the held lines by the same one-time rule, send `dashboard.NotifyUpdateAvailable`, and do NOT call the failure report or the drain alert gate. Each other error keeps the behaviour of today. An end with no error clears pending.
4. `cmd/pilot/main.go`: the loop calls `runUpgradeRequest` for a request from the channel. The config of the hot upgrader sets `BeforeInstall` to a function that returns `upgrade.ErrUpgradeHeld` when `upgradeHeldByOperatorPause` is true for the owners of the dispatcher at that moment. Add one ticker arm to the select of the loop, with the interval `upgrade.DefaultCheckInterval`: when pending is true and the operator owner does not hold, run one pass. This arm does not depend on the config value auto_hot_upgrade. Stop the ticker when the loop ends.
5. The same file, the stale release callback: when `upgradeHeldByOperatorPause` is true for the owners of the dispatcher, write one Debug line and send no alert event and no notice line.
6. Text: the comment in `cmd/pilot/upgrade.go` and the description of `pilot_upgrade_start` in `internal/mcpserver/tools.go` say "the upgrade starts by itself within one check interval (5 minutes) after the resume". `docs/content/features/mcp-server.mdx`: the same sentence, and add the comma that is missing after the busy result in the table of the control tools.
7. Tests, table-driven:
   - The test file of the hot upgrader in `internal/upgrade/`: `TestPerformHotUpgrade_BeforeInstall`: the hook returns `ErrUpgradeHeld` -> the install step is not called, the last state is idle, and the returned error matches with errors.Is; a nil hook and a hook with no error -> the install step is called.
   - `cmd/pilot/upgrade_request_test.go`: `TestRunUpgradeRequest` with one row for each arm: no update; held (the upgrade step is never called, pending is true, one Warn line for two held passes in sequence); the upgrade step returns `ErrUpgradeHeld` (resume called, no failure report, pending true); a different error (failure report called); success (pending false).
   - `TestUpgradePendingStartsAfterResume`: pending true and the operator owner gone -> the ticker pass calls the upgrade step, with auto upgrade off in the test config.
   - A test of the stale callback decision: held -> no alert event.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ ./internal/upgrade/ ./internal/mcpserver/ -run 'RunUpgradeRequest|UpgradePending|UpgradeHeld|UpgradeRequester|PerformHotUpgrade|MCPServerControlUpgrade'` passes; paste the output into the PR body.
- [ ] Remove the held arm from runUpgradeRequest -> its row of TestRunUpgradeRequest fails
- [ ] Do not call BeforeInstall in PerformHotUpgrade -> TestPerformHotUpgrade_BeforeInstall fails
- [ ] Call the failure report for ErrUpgradeHeld -> its row of TestRunUpgradeRequest fails
- [ ] Remove the ticker pass -> TestUpgradePendingStartsAfterResume fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A callback of the dispatcher at a resume call (no change in `internal/executor/dispatcher.go` and none in the admission handler of the gateway). The claim flag against a second attempt, the answer with no version check result and the idempotent mark (a later issue of TASK-688). The short time between the check and the restart, while the release is downloaded. A stored pause.

## Refs

- Navigator TASK-688 in this repo
- #{{P1}} and its pull request 7110

### LEG U1 — repo: qf-studio/pilot — title: fix(upgrade): the upgrade call starts no second attempt and says when the daemon has no version check result — a claim flag, the answers no_version_check and not_supported, and the tool is not marked idempotent

probe: present qf-studio/pilot func[[:space:]]\(r[[:space:]]\*upgradeRequester\)[[:space:]]RequestUpgrade\(
probe: present qf-studio/pilot func[[:space:]]runUpgradeRequest\(
probe: absent  qf-studio/pilot UpgradeRequestNoVersionChec[k][[:space:]]+UpgradeRequestResult

Depends on: #{{P2}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{P2}} merged first: that issue puts one pass of the upgrade loop into the function `runUpgradeRequest`, which this issue edits.

Navigator TASK-688. `RequestUpgrade` of the upgrade requester in `cmd/pilot/upgrade.go` decides the answer of the control route POST /api/v1/control/upgrade. It answers busy when the phase of the upgrade state holder is not idle, or when the request channel (one slot) is full. The loop in `cmd/pilot/main.go` takes the request from the channel, then builds the upgrader, pauses admission and reads the active runs before the first phase that is not idle. In that window the channel is empty and the phase is idle, so a second call is accepted. Its request waits in the channel. When the first attempt ends with a failure, the phase goes back to idle and the loop starts a second attempt: a second pause of admission, a second download, a second failure alert.

With no result of a version check (`LatestInfo` returns nil), the function answers `no_update`. That occurs before the first check, after each failed check (the checker keeps nil and logs at Debug), and for a Homebrew install, where the checker skips the check (`internal/upgrade/checker.go`).

The MCP tool `pilot_upgrade_start` in `internal/mcpserver/tools.go` has the mark idempotent set to true. The mark is an annotation for the client and it selects the error text of a call with no answer.

## Scope

1. `cmd/pilot/upgrade.go`: the upgrade requester gets a claim flag (`atomic.Bool`). `RequestUpgrade` answers busy when the flag is set. It sets the flag only when the send to the channel succeeds. One method, `Release`, clears it.
2. `cmd/pilot/upgrade.go`, the function `runUpgradeRequest`: clear the claim on each way out of one pass with one `defer` at its start, so a new way out cannot miss it: no update, held by the operator pause, an error of the upgrade step, and an end with no error. A request that the version checker, the ticker or the dashboard starts has no claim; the clear is then a no-op with no error.
3. `internal/gateway/server.go`: two new values of `UpgradeRequestResult`: `UpgradeRequestNoVersionCheck` ("no_version_check") and `UpgradeRequestNotSupported` ("not_supported"). `internal/gateway/control.go`, the upgrade handler: no_version_check gets status 503; not_supported gets status 501 with the same body as the 501 of a daemon with no upgrade source. Each has its audit word.
4. `RequestUpgrade`: nil info answers no_version_check, not no_update. A Homebrew install answers not_supported: the requester gets a function field for it that the start code sets from `IsHomebrew` of the version checker (nil means false). `no_update` stays for a check that ran and sees no newer release.
5. `internal/mcpserver/tools.go`, the entry `pilot_upgrade_start`: idempotent false; the field `stateTool` set to "pilot_status"; the description names each answer (accepted, busy, no_update, no_version_check, operator_pause, not supported) and says that the decision uses the last version check, at most 5 minutes old.
6. `.agent/system/FEATURE-MATRIX.md`, the row of the MCP server: the sentence "The instructions text names the admission tools as the ones that change state only with a control token" becomes true for each control tool; the marks of `pilot_upgrade_start` in that row follow point 5. `docs/content/features/mcp-server.mdx`: the answers of the upgrade tool.
7. Tests, table-driven:
   - `cmd/pilot/upgrade_request_test.go`, `TestUpgradeRequester`: "accepted, then the channel is read, the phase is idle: the second call is busy"; "after Release the next call is accepted"; "a failed send (full channel) does not set the claim". `TestUpgradeRequesterBeforeChecker`: the expected result is no_version_check. One case for Homebrew: not_supported, nothing in the channel.
   - `internal/gateway/control_upgrade_test.go`, `TestControlUpgradeResults`: rows for 503 no_version_check and 501 not_supported with one audit line each.
   - `internal/mcpserver/control_test.go`: the tool list gives `pilot_upgrade_start` the idempotent hint false; a call with no answer gets the error text that names `pilot_status`.
   - In `TestRunUpgradeRequest`: each row asserts that a set claim is clear after the pass.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ ./internal/gateway/ ./internal/mcpserver/ -run 'UpgradeRequester|UpgradeHeld|ControlUpgrade|MCPServerControl'` passes; paste the output into the PR body.
- [ ] Decide busy from the phase and the channel only -> the case "the second call is busy" fails
- [ ] Clear the claim only at the end with no error -> the row "no update" of TestRunUpgradeRequest fails
- [ ] Answer no_update for nil info -> TestUpgradeRequesterBeforeChecker fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A fresh version check inside the call. The hold of the upgrade during an operator pause (#{{P2}} and the issue before it). The admission handlers. The phase names of the upgrade state and the status route.

## Refs

- Navigator TASK-688 in this repo
- PR 7063 (the change that this issue completes)

### LEG A1 — repo: qf-studio/pilot — title: fix(gateway): the admission tools say what they did — one pause warning for calls at the same moment, no resume line when nothing was paused, and pilot status shows an operator pause

probe: present qf-studio/pilot func[[:space:]]\(d[[:space:]]\*Dispatcher\)[[:space:]]ResumeAdmissionFor\(owner[[:space:]]string\)[[:space:]]\{
probe: present qf-studio/pilot func[[:space:]]admissionPauseLine\(
probe: present qf-studio/pilot func[[:space:]]upgradeHeldByOperatorPause\(

Depends on: #{{P1}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{P1}} merged first: that issue edits the Warn line of the same handler.

Navigator TASK-688. Four small faults of the admission control tools, all confirmed on main:

- The handler of the admission routes in `internal/gateway/control.go` reads the pause owners, calls `PauseAdmissionFor`, and then decides to write the Warn line of a new operator pause. No lock covers the three steps, so two pause calls at the same moment each write the line.
- `ResumeAdmissionFor` in `internal/executor/dispatcher.go` deletes the owner from the map with no check. When no owner is left it logs "dispatcher admission resumed" and signals each project worker, also when the owner held no pause.
- `admissionPauseLine` in `cmd/pilot/commands.go` returns an empty text unless the status has a resume time and the usage limit owner. An operator pause prints nothing in `pilot status`. With the usage limit owner and the operator owner together it prints "resumes at", which is false while the operator owner holds.
- `TestControlAdmissionAuditLine` in `internal/gateway/control_admission_test.go` looks for the text level=WARN in the whole captured log, not on the line of the pause text.

## Scope

1. `internal/executor/dispatcher.go`: `PauseAdmissionFor` returns a bool: true when the owner was not in the map before this call. `ResumeAdmissionFor` returns a bool: true when the owner was in the map. In `ResumeAdmissionFor`, when the owner was not in the map: no log line and no signal to the workers. Each caller that does not need the value ignores it; change no other behaviour of a caller.
2. `internal/gateway/server.go`: the interface `AdmissionControlSource` gets the two return values. Update each fake of the interface in the tests.
3. `internal/gateway/control.go`, the admission handler: write the Warn line of a new operator pause only when `PauseAdmissionFor` returns true. Remove the read of the owners before the call. Do not change the text of the line.
4. `cmd/pilot/commands.go`, `admissionPauseLine`: one line for each case. Only the operator owner: "admission paused: operator, until a resume call". Only the usage limit owner with a resume time: the line of today. The usage limit owner and one more owner: "admission paused: usage limit (window ends at TIME) and OWNERS; a resume call is necessary", with no promise "resumes at". Each other owner set that is not empty: "admission paused: OWNERS". Not paused: an empty text.
5. Tests, table-driven:
   - `internal/executor/dispatcher_test.go`: `TestDispatcher_AdmissionOwnerReturnValues`: pause new (true), pause again (false), resume held (true), resume not held (false, and no worker signal: assert with the signal channel or the log capture that the test file already uses).
   - `internal/gateway/control_admission_test.go`: `TestControlAdmissionOneWarnForParallelPause`: 20 pause calls in parallel give exactly one Warn line with the pause text. In `TestControlAdmissionAuditLine`: assert level=WARN on the line that holds the pause text, in the lines that the step added.
   - `cmd/pilot/status_admission_test.go`, `TestAdmissionPauseLine`: one row for each case of point 4.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ ./internal/gateway/ ./cmd/pilot/ -run 'AdmissionOwnerReturnValues|PauseAdmission|ControlAdmission|AdmissionPauseLine'` passes; paste the output into the PR body.
- [ ] Decide the Warn line from a read before the pause call -> TestControlAdmissionOneWarnForParallelPause fails
- [ ] Log the resume line with no check of the owner -> the case "resume not held" fails
- [ ] Return an empty text for the operator owner -> its row of TestAdmissionPauseLine fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A stored pause. The text of the Warn line and the hold of the upgrade (#{{P1}}). The upgrade route and its tool. A change of the JSON of the status route. The other callers of the pause functions (the usage limit, the billing pause, the breaker, the upgrade).

## Refs

- Navigator TASK-688 in this repo
- PR 7057 (the change that this issue completes)

### LEG A2 — repo: qf-studio/pilot — title: fix(executor): the admission pause texts are true — pilot status asks for a resume call only when the operator holds the pause, a log line says resumed only when admission is open, and a new pause owner is logged

probe: present qf-studio/pilot func[[:space:]]admissionPauseLine\(
probe: present qf-studio/pilot func[[:space:]].*releaseUsageLimitPause\(
probe: present qf-studio/pilot func[[:space:]].*armBillingKeyPause\(
probe: present qf-studio/pilot func[[:space:]]TestAdmissionPauseLine\(
probe: absent  qf-studio/pilot func[[:space:]]admissionOwnerLabe[l]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-688. #7112 changed the admission tools. A review of its pull request found these faults; each is confirmed on main:

- `admissionPauseLine` in `cmd/pilot/commands.go` prints "a resume call is necessary" when the usage limit owner and one more owner hold admission. The resume route (POST /api/v1/control/admission/resume) ends only the pause of the owner `executor.AdmissionPauseOwnerOperator`. For each other owner the text is false: the pause of the usage limit, of the billing key (`executor.AdmissionPauseOwnerBillingKey`), of the platform breaker of the autopilot and of the self-upgrade end by themselves.
- The last case of the same function prints the raw owner keys (for example usage-limit) and no hint, also when the operator is one of the owners.
- `releaseUsageLimitPause` in `internal/executor/usage_limit_pause.go` logs "task admission resumed" after its resume call with no check. Two places in `internal/executor/billing_admission.go` do the same. When a second owner still holds, admission is not open and the line is false.
- `PauseAdmissionFor` in `internal/executor/dispatcher.go` logs a pause that is already in force at Debug as "re-asserted", also when the owner is new. So the log has no line for the second owner, and later has a release line for it.
- `armBillingKeyPause` in `internal/executor/billing_admission.go` sets its held flag under its mutex and calls `PauseAdmissionFor` after the unlock. A release in that gap resumes an owner that is not in the set yet; the late pause call then leaves the owner with no timer and no release until a restart.
- The fake `gatedAdmissionControl` in `internal/gateway/control_admission_test.go` goes on after a wait of 5 seconds with no failure, so the test of parallel pause calls can pass with no overlap.

## Scope

1. `cmd/pilot/commands.go`: one helper `admissionOwnerLabel(owner string) string`: "usage limit" for the usage limit owner, "operator" for the operator owner, else the key as it is. `admissionPauseLine` gives these lines (TIME is the format of today):
   - not paused: an empty text.
   - only the operator: "admission paused: operator, until a resume call".
   - only the usage limit, with a resume time: the line of today.
   - the usage limit with a resume time and more owners, the operator one of them: "admission paused: usage limit (window ends at TIME) and LABELS; a resume call is necessary for the operator pause".
   - the usage limit with a resume time and more owners, the operator not one of them: "admission paused: usage limit (window ends at TIME) and LABELS".
   - each other set of owners: "admission paused: LABELS", and when the operator is one of them the same ending "; a resume call is necessary for the operator pause".
   LABELS are the labels of the owners in the order of the status answer, joined with a comma and a space.
2. `internal/executor/usage_limit_pause.go`, `releaseUsageLimitPause`: after the resume call read the pause owners of the dispatcher. With no owner left: the line of today. With an owner left: an Info line "usage-limit admission pause elapsed, admission stays paused" with the owners. `internal/executor/billing_admission.go`: the same rule for its two "resumed" lines.
3. `internal/executor/dispatcher.go`, `PauseAdmissionFor`: when a pause is already in force and the owner is new, write one Info line "dispatcher admission pause: owner added" with the owner and the owners. The Debug line "re-asserted" stays only for an owner that already holds. Change no return value and no other behaviour.
4. `internal/executor/billing_admission.go`, `armBillingKeyPause`: call `PauseAdmissionFor` before the unlock of the billing mutex, so the held flag and the owner entry change together. First read the lock order: the pause mutex of the dispatcher must not be held while a caller takes the billing mutex. Say in the pull request what you found. When the order is not safe, do not move the call: check the held flag again after the pause call and resume the owner when the flag is false.
5. `internal/gateway/control_admission_test.go`: the fake `gatedAdmissionControl` records when its wait ends by the time limit, and the test of parallel pause calls fails in that case.
6. Tests, table-driven:
   - `cmd/pilot/status_admission_test.go`, `TestAdmissionPauseLine`: one row for each line of point 1, with these owner sets: operator; usage limit; usage limit and operator; usage limit and platform-breaker; operator and self-upgrade; billing-key; usage limit with no resume time and operator.
   - `internal/executor/`: a test of `releaseUsageLimitPause` with a log capture: alone -> the "resumed" line; with the operator owner also in force -> the "stays paused" line and no "resumed" line.
   - `internal/executor/dispatcher_test.go`: a pause of a second owner writes the Info line "owner added"; a second pause of the same owner writes no Info line.
   - `internal/executor/`: a test that calls the arm and the release of the billing pause from two goroutines 200 times under the race detector and asserts at the end of each round: when the held flag is false, the billing owner is not in the set of pause owners.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ ./internal/executor/ ./internal/gateway/ -run 'AdmissionPauseLine|UsageLimitPause|PauseAdmission|BillingKey|ControlAdmission'` passes; paste the output into the PR body.
- [ ] Print the resume hint for the usage limit with the platform-breaker -> its row of TestAdmissionPauseLine fails
- [ ] Leave the resume hint out for the operator with the self-upgrade -> its row of TestAdmissionPauseLine fails
- [ ] Log "resumed" with no check of the owners -> the case with the operator owner fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The JSON of the status route. The Warn line of the operator pause in the gateway and its order against a resume at the same moment. The upgrade loop, the upgrade call and the task checker of the upgrade. The reconcile of a daemon start. A stored pause.

## Refs

- Navigator TASK-688 in this repo
- #7112 and its pull request 7118

---

## Refs

- Session reviews of PR 7057 and PR 7063 (12-15, level high) and two research passes on `origin/main` (12-15)
- [TASK-683](../TASK-683-mcp-control-tools.md), [TASK-685](TASK-685-upgrade-state-true-from-daemon-start.md)

---

**Last Updated**: 2026-12-15

## Refs

- P1 → https://github.com/qf-studio/pilot/issues/7105
- P2 → https://github.com/qf-studio/pilot/issues/7111
- A1 → https://github.com/qf-studio/pilot/issues/7112
- U1 → https://github.com/qf-studio/pilot/issues/7120
- A2 → https://github.com/qf-studio/pilot/issues/7125
