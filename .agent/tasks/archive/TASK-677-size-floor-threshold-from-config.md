# TASK-677: The limit of the size floor gate comes from config — a key with the default 500, and the value 1000 on the founder box

**Status**: ✅ **COMPLETE 12-22 08:20Z, archived: the box proof is done on 12-10.** Before: ✅ **12-10 12:31Z: the box proof is done. The box runs v2.337.0 since 12-09 17:40Z. The daemon log shows the limit at the gate decision: `handleCIPassed: CI passed, determining next stage` with `size_floor_threshold=1000` for PR 631 of the console UI (12-10 11:41Z) and for PR 6999 of this repository (12:29Z). PR 6999 has about 655 added production lines (above the old limit 500) and merged alone at 12:30Z.** Before: ⏳ **12-09 16:07Z: the release v2.337.0 (15:03Z) holds the key. The box config has `size_floor_threshold: 1000` since 09:14Z. The box still runs v2.336.0: its self-upgrade waits for a running ticket of a different project (log: "drain timed out — admission reopened, waiting for the running task to end", max_wait 6h). The value is active at the daemon start of v2.337.0. Open: the proof line `size_floor_threshold=1000` in the daemon log.** Before: ✅ **12-09 09:13Z: the ticket is merged and reviewed, no defect (PR 6982). Open: the release of 12-09 15:00Z, then the value 1000 in the box config.** Before: 🚀 **12-09 08:41Z: one ticket dispatched on the founder's decision (`pilot` + `no-decompose`): [#6980](https://github.com/qf-studio/pilot/issues/6980).** Open after it: the box config value 1000, after the release that holds the key.
**Created**: 2026-12-09
**Assignee**: Navigator session (research, box step), then Pilot

---

## Context

**Problem**: a green pull request with more than 500 added production lines waits for a person (the size floor gate: `SizeFloorReason` in `internal/autopilot/scope_guard.go`). The number 500 is the constant `SizeFloorThreshold`; no config value changes it. During the console redesign of 12-08 and 12-09 many green pull requests of UI tickets waited for the founder.

**Founder decision (2026-12-09 08:40Z, asked directly)**: the limit is 1000 added production lines. Test files stay out of the count (the change of TASK-676, ticket 6975, stays). The value applies to all projects of the founder box. The number comes from config.

The founder had this evidence at the decision: three held pull requests of the night (1239, 834 and 1176 added lines, tests included) each had a fault that a review found before the merge. With the new count each of them merges alone. The pre-PR review and the post-merge review stay as they are.

**Goal**: a key `size_floor_threshold` in the autopilot config sets the limit. With no key the limit is 500, so no other install changes. The founder box gets the value 1000 after the release that holds the key.

**Facts from the code (2026-12-09, origin/main)**:

- `SizeFloorReason` has one caller that is not a test: `handleCIPassed` in `internal/autopilot/controller.go`. The reason text prints the limit.
- The autopilot config type is `Config` in `internal/autopilot/types.go`. It has a value of the same family, `MaxCIFixPRSize` (the YAML key `max_ci_fix_pr_size`, default 200 in `DefaultConfig`).
- The config file holds the block at `orchestrator.autopilot`. A top-level `autopilot` block is moved there with a warning (GH-5251).
- The gate is a rail for a person also with approvals off (founder decision 2026-07-20). So a value of 0 or below must not turn it off.

---

## Known Pitfalls & Patterns

- **PITFALL** (98%, mem-160): a top-level `autopilot` block of the config did not bind in the past. The ticket names the place `orchestrator.autopilot`, and its test loads a YAML text through the real loader, so the key is proved to bind.
- **DECISION** (90%, approvals-off-stage-auto-merge): the size floor gate is one of the rails for a person. The key changes the number only; no value turns the gate off.

---

## Acceptance Criteria

- [ ] With no key in the config, a pull request with 501 added production lines waits for a person and one with 500 does not (the behaviour of today).
- [ ] With `size_floor_threshold: 1000`, a pull request with 1000 added production lines merges alone and one with 1001 waits; the reason text says "> 1000 threshold".
- [ ] A value of 0 or below works as 500.
- [x] On the box after the config step: the daemon log shows the limit 1000 at the first gate decision.

---

## Route

### Phase 1: The key
- [x] 1. The size floor gate reads its limit from the autopilot config; with no key the limit is 500 (#6980)

### Phase 2: The box
- [x] 2. The founder box gets the value 1000 in its config, after the release that holds the key (operator, needs 1)

### Side tracks
- (none)

### Waits for you
- (nothing; the decision of 12-09 covers the box value)

---

## Legs

### LEG C1 — repo: qf-studio/pilot — title: feat(autopilot): the limit of the size floor gate comes from config — the key size_floor_threshold, with the default 500

probe: present qf-studio/pilot const[[:space:]]SizeFloorThreshold[[:space:]]=[[:space:]]500
probe: present qf-studio/pilot func[[:space:]]SizeFloorReason\(files
probe: present qf-studio/pilot MaxCIFixPRSize[[:space:]]+int
probe: absent  qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Config\)[[:space:]]EffectiveSizeFloorThreshol[d]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-677. A green pull request with more than 500 added production lines waits for a person: the function SizeFloorReason in `internal/autopilot/scope_guard.go` compares the production lines with the constant SizeFloorThreshold (500), and handleCIPassed in `internal/autopilot/controller.go` is its one caller outside tests. No config value changes the number. An operator wants a different number for an install (a founder decision of 2026-12-09: 1000 for one host).

The autopilot config is the type Config in `internal/autopilot/types.go`; its defaults are in the function DefaultConfig of the same file. The value MaxCIFixPRSize (YAML key max_ci_fix_pr_size) is the model for a size value in this type. In the config file the block is below orchestrator, then autopilot.

The gate is a rail for a person also when approvals are off. No value of the new key may turn it off.

## Scope

1. `internal/autopilot/types.go`: a new field of Config with the Go name SizeFloorThreshold, the type int and the YAML key size_floor_threshold, with a comment: the number of added production lines above which a green pull request waits for a person; default 500; a value of 0 or below works as the default, the gate cannot be turned off here. DefaultConfig sets 500.
2. A method on the pointer type of Config with the name EffectiveSizeFloorThreshold that returns the field when it is above 0, else the default. It also returns the default for a nil receiver.
3. `internal/autopilot/scope_guard.go`: the constant gets the name DefaultSizeFloorThreshold (value 500, the comment keeps its history and says that it is the default of the config key). SizeFloorReason gets a second argument, the limit, and uses it in the compare and in both reason texts. The texts keep their exact shape ("PR adds N code additions (> L threshold; ...)" and "PR adds N net lines (> L threshold)").
4. `internal/autopilot/controller.go`, handleCIPassed: the call gives c.config.EffectiveSizeFloorThreshold(). The Info line "handleCIPassed: CI passed, determining next stage" gets one more attribute, size_floor_threshold, with the limit in effect.
5. Search the repository for each other use of the old constant name (tests, comments, documents below docs) and change it. No other caller gets a new behaviour.
6. `configs/pilot.example.yaml`: when the file has a block orchestrator, then autopilot, with size or limit values, add the key as a comment line with one sentence. When it has no such block, change nothing there.
7. `.agent/system/FEATURE-MATRIX.md`: where a row describes the size floor gate, name the key and its default in a few words. When no row describes it, change nothing there.
8. Tests, table-driven:
   - `internal/autopilot/scope_guard_test.go`: the existing cases of SizeFloorReason pass the default and keep their results. A new test with the name TestSizeFloorReason_LimitFromConfig: with the limit 1000, 1000 production lines give the empty text and 1001 give a text that holds "> 1000 threshold"; with the limit 500, 501 give a text that holds "> 500 threshold".
   - a new test with the name TestEffectiveSizeFloorThreshold: the values 0, a negative number, 500, 1000 and a nil receiver.
   - `internal/autopilot/controller_test.go`, beside TestHandleCIPassed_SizeFloorEscalation: a controller whose config has the value 1000 lets a pull request with 800 production lines go on with no approval stage, and holds one with 1001 with a reason that holds "1000".
   - a test in the package internal/config: a YAML text with orchestrator, autopilot, size_floor_threshold: 1000 goes through the real loader of the config and gives 1000 on the autopilot config; a YAML text with no key gives 500 from EffectiveSizeFloorThreshold.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ -run 'SizeFloor'` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/config/` passes; paste the last lines of the output into the PR body.
- [ ] Return the field with no check in EffectiveSizeFloorThreshold -> the case of the value 0 fails
- [ ] Give the default to SizeFloorReason in handleCIPassed -> the controller case with 800 lines fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A value for one project (a key below the projects list). A change of what counts as a test or as bookkeeping. The value MaxCIFixPRSize and the size guard of a CI fix. The scope drift gate and the test evidence gate. A change of a config file on a host.

## Refs

- Navigator TASK-677 in this repo

---

## Out of Scope

- A limit for one project. The founder chose one value for the box.
- A change of the CI-fix size guard (`max_ci_fix_pr_size`, 200). It is a different guard with its own key.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Count of test files | 1000 with tests counted (take TASK-676 back); 1000 with tests not counted; no change | 1000, tests not counted | Founder decision of 12-09, with the evidence of the night before him |
| Where the value applies | The console UI project only; all projects of the box | All projects of the box | Founder decision of 12-09 |
| Place of the key | The autopilot config; the projects list; both | The autopilot config | One value for an install is what was asked; a key for one project can come later with no break |
| A value of 0 or below | Turns the gate off (as `max_ci_fix_pr_size` does); works as the default | Works as the default | The gate is a rail for a person; a typing error must not remove it |
| Default | 500; 1000 | 500 | Other installs do not change with the release |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/autopilot/ -run 'SizeFloor'
go test -race -count=1 ./internal/config/
```

---

## Done

- [x] The ticket is merged and reviewed
- [x] A release holds it and the box runs it
- [x] The box config has `size_floor_threshold: 1000` below `orchestrator.autopilot`, and the daemon log shows the limit 1000 after the start

---

## Refs

- Founder decision of 2026-12-09 08:40Z (two questions of the session: the count and the scope)
- Request relayed by the console session of 2026-12-09
- TASK-676 (ticket 6975, PR 6978): test files of other languages are out of the count
- GH-3570 (the threshold 500), GH-4055 and GH-4284 (bookkeeping and test lines out of the count)

---

**Last Updated**: 2026-12-09

## Refs

- C1 → https://github.com/qf-studio/pilot/issues/6980
