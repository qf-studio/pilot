# TASK-685: The upgrade state of the daemon is true from its start — the state answer does not say "off" and the upgrade route does not answer "not supported" in the first minute

**Status**: ✅ **COMPLETE 12-22 08:20Z, archived: released in v2.343.0 and proved on the box.** Before: ✅ **12-15 14:10Z: #7070 is released in v2.343.0 and proved on the box: seconds after the restart of 13:27Z the state answer showed the upgrade state `idle` with an empty latest version, not `off`. The second ticket (#7092, the key "starting") is merged (PR 7094) and waits for the next release.** Before: 📝 **12-15 12:02Z: the first ticket is merged (#7070). The founder asked for one more ticket for the other late sources; the leg text S2 adds the key "starting" to the state answer (the dispatcher is created after the server start, so the two sources cannot move). Dispatched (`pilot` + `no-decompose`): [#7092](https://github.com/qf-studio/pilot/issues/7092).** Before: 🚀 **12-14 20:53Z: one ticket dispatched with the founder's word (`pilot` + `no-decompose`): the two upgrade sources are set before the gateway server starts ([#7070](https://github.com/qf-studio/pilot/issues/7070)).** Before: 📝 **12-14 20:52Z: the plan and one leg text are written after a research of the code. The founder asked for the ticket ("ticket, nav task", 12-14).**
**Created**: 2026-12-14
**Assignee**: Pilot (leg), the session (plan, review)

---

## Context

**Problem**:
On 2026-12-14 the founder box installed a new version at 15:37Z. For about one minute after the restart, the state answer (GET /api/v1/status, the MCP tool `pilot_status`) showed `"upgrade":{"state":"off"}`. The docs say that `off` means "this daemon has no self-upgrade". At 15:41Z the answer showed `idle` with both version numbers. An agent that reads the state just after an upgrade gets a false statement, at the moment when it most wants to check the upgrade.

The cause is the start order in `cmd/pilot/main.go`: the gateway server starts to answer early, and the start code sets the upgrade source about 1100 lines later, after the adapter checks and the start-up recovery, which make network calls. The control route that starts an upgrade (TASK-683) reads a second source that is set at the same late place, so it answers status 501 "not supported" in the same window.

**Goal**:
The daemon sets the upgrade status source and the upgrade request source before its gateway server starts to answer. Before the first version check has an answer, the state is `idle` with an empty latest version, and a request for an upgrade answers "no new version".

---

## Acceptance Criteria

- [ ] In the polling mode, the first answer of GET /api/v1/status after a start has the upgrade state `idle` (or a later phase), never `off`.
- [ ] In the same window, POST /api/v1/control/upgrade answers 409 with the result `no_update`, not 501.
- [ ] The gateway mode still answers `off` and 501 (it has no self-upgrade).
- [ ] The race detector finds no race between the start code and a request that reads the version check.

---

## Route

### Phase 1: The start order
- [x] 1. The start code sets the two upgrade sources before the gateway server starts; they work with no version check yet (#7070)

### Phase 1b: The other late sources
- [ ] 1b. The state answer has the key "starting" until the start code has set the admission and billing sources (#7092, needs 1)

### Phase 2: Proof
- [ ] 2. A release holds it; at the next upgrade of the box, a read of the state in the first minute shows `idle` (session, needs 1)

### Side tracks
- [ ] The admission source and the billing source are also set after the server starts: in the first minute the state answer says `admission_paused: false` with no source, and has no billing keys. A separate decision: move them too, or add a mark "starting" to the state answer

### Waits for you
- (nothing; the founder said "one more ticket is fine" on 12-15)

---

## Implementation

### Phase 1: The start order
**Goal**: no window in which the daemon denies its own self-upgrade.

**Files**:
- `cmd/pilot/main.go` - the state holder and the two setters move before the start of the gateway server
- `cmd/pilot/upgrade.go` - the adapters read the version checker through a guarded reference
- `cmd/pilot/control_routes_wiring_test.go` and the upgrade tests - the order and the case of no version check

---

## Legs

### LEG S1 — repo: qf-studio/pilot — title: fix(start): the upgrade state of the daemon is true from its start — the two upgrade sources of the gateway are set before the server starts, and they work with no version check yet

probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]SetUpgradeStatusSource\(
probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]SetUpgradeRequestSource\(
probe: present qf-studio/pilot func[[:space:]]TestStatusUpgrade_NoSourceIsOff\(
probe: absent  qf-studio/pilot func[[:space:]]TestUpgradeSourcesSetBeforeGatewayStar[t]

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-685. The state answer of the daemon (GET /api/v1/status, handleStatus in `internal/gateway/server.go`) has the key upgrade. With no upgrade source it is {"state":"off"}, which means "this daemon has no self-upgrade" (the gateway mode). The control route POST /api/v1/control/upgrade (handleControlUpgrade in `internal/gateway/control.go`) answers status 501 with the result not_supported when it has no upgrade request source.

In the polling mode (runPollingMode in `cmd/pilot/main.go`) the gateway server is created early and started in a goroutine. The start code calls SetUpgradeStatusSource and SetUpgradeRequestSource much later, in the block that builds the self-upgrade goroutine, after the adapter checks and the start-up recovery (both make network calls). On the founder box this window was about one minute on 2026-12-14: the state answer said "off" just after an upgrade, and the control route would answer 501.

The two adapters are in `cmd/pilot/upgrade.go` (upgradeStatusAdapter and the requester of the control route). They need the state holder (upgrade.NewHotUpgradeStateHolder), the version text, the channel upgradeRequestCh (created before the server starts) and a function that returns the last version check. Both already treat "no version check yet" as: state idle with an empty latest version; request result no_update. The only reason for the late place is that the function is a method of the version checker, which is created late.

## Scope

1. `cmd/pilot/main.go`, runPollingMode: create the state holder and call SetUpgradeStatusSource and SetUpgradeRequestSource BEFORE the gateway server starts to listen. The self-upgrade goroutine later uses the SAME state holder.
2. The function that gives the last version check to the two adapters reads the version checker through a reference that is safe between goroutines (an atomic pointer, or a small holder with a mutex). Before the checker exists, the function returns nil. The start code stores the checker in the reference when it creates it. Do not move the creation of the version checker and do not change its callbacks.
3. The two adapters keep their rule for a nil answer: the state idle with an empty latest version; the request result no_update. Add a test for a nil FUNCTION too, when an adapter can get one.
4. When the self-upgrade is off by config (read how the start code decides it today), nothing changes: the sources that are set today under that condition are set under the same condition, only earlier. The gateway mode sets no upgrade source, as today.
5. No change of the package internal/gateway and no new state word.
6. Tests:
   - TestUpgradeSourcesSetBeforeGatewayStart in cmd/pilot: a test of the source text of `cmd/pilot/main.go` in the style of `cmd/pilot/control_routes_wiring_test.go`: inside runPollingMode the calls SetUpgradeStatusSource and SetUpgradeRequestSource come before the start of the gateway server.
   - The tests of the status adapter and of the requester (`cmd/pilot/upgrade_status_test.go`, `cmd/pilot/upgrade_request_test.go`): with a reference that holds no checker, the state is idle with an empty latest version and the request gives no_update; after the checker is stored, the same adapter returns its values. Run one case with two goroutines (one stores the checker, one reads) under the race detector.
   - The existing tests TestStatusUpgrade_NoSourceIsOff and TestControlUpgradeResults pass with no change.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `GOOS=windows go build ./cmd/pilot/` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ ./internal/gateway/ -run 'UpgradeSources|UpgradeStatusAdapter|UpgradeRequester|StatusUpgrade|ControlUpgrade'` passes; paste the output into the PR body.
- [ ] Move the two calls back after the start of the server -> the test TestUpgradeSourcesSetBeforeGatewayStart fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The admission source, the billing source and the adapter health of the state answer. A new state word such as "starting". A later start of the gateway server. A change of the version checker, of the drain or of the upgrade goroutine. The gateway mode.

## Refs

- Navigator TASK-685 in this repo
- GH-7035 (the upgrade state in the state answer), GH-7059 (the control route for the upgrade start)

---

### LEG S2 — repo: qf-studio/pilot — title: fix(gateway): the state answer says when the daemon still starts — a key "starting" is true until the start code has set each source, so a client does not trust "admission_paused: false" or absent billing keys of the first minute

probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleStatus\(
probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]SetAdmissionStatusSource\(
probe: present qf-studio/pilot func[[:space:]]TestUpgradeSourcesSetBeforeGatewayStart\(
probe: absent  qf-studio/pilot func[[:space:]]TestStatusStartin[g]

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-685. The state answer of the daemon (GET /api/v1/status, handleStatus in `internal/gateway/server.go`, the MCP tool pilot_status) reads its data through sources that the start code sets. In the polling mode (runPollingMode in `cmd/pilot/main.go`) the gateway server starts to answer early; the dispatcher is created some hundred lines later, and only then the start code calls SetAdmissionStatusSource and SetBillingOverrideSource. In that window (about one minute on the founder box, because the adapter checks and the start-up recovery make network calls) the answer says admission_paused false with an empty owner list, and it has no billing keys. A client cannot tell "the daemon does not know yet" from "admission is open". GH-7070 moved the upgrade sources before the server start; these two sources cannot move, because the dispatcher does not exist yet.

## Scope

1. `internal/gateway/server.go`: the server gets a mark "ready" (an atomic bool, false at the start) and a method MarkReady. handleStatus adds the key starting: true while the mark is false, and starting: false after it. No existing key changes its name, its type or its value.
2. `cmd/pilot/main.go`: in the polling mode, call MarkReady after the LAST source of the state answer is set (the admission source and the billing source; read the code for a later one). In the gateway mode, call it after its own sources are set. A start path that sets no dispatcher (read the code for the case where the dispatcher is nil) still calls MarkReady, so the mark never stays false for ever.
3. The mark is for the state answer only: no route refuses a call because of it, and the control routes do not read it.
4. `internal/mcpserver/tools.go`: the description of pilot_status says: while starting is true (the first minute after a start), the admission and billing values are not final; read again.
5. `docs/content/features/mcp-server.mdx` (the row of pilot_status) and the row of the state route in `.agent/system/FEATURE-MATRIX.md` name the key.
6. Tests:
   - Package internal/gateway, names begin with TestStatusStarting: a new server answers starting true; after MarkReady it answers starting false; each other key of the answer is the same before and after for the same sources.
   - Package cmd/pilot: a test of the source text of `cmd/pilot/main.go` in the style of TestUpgradeSourcesSetBeforeGatewayStart: inside runPollingMode the call MarkReady comes after SetAdmissionStatusSource and SetBillingOverrideSource, and the gateway mode has a call too.
   - The existing tests of the status endpoint pass; change only an assert that compares the whole answer, and name each such change in the pull request.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ ./cmd/pilot/ ./internal/mcpserver/ -run 'StatusStarting|Status|UpgradeSources|MCPServer'` passes; paste the output into the PR body.
- [ ] Remove the call MarkReady from the polling mode -> the source text test fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A later start of the gateway server. A move of the dispatcher. A change of the type of admission_paused. A refusal of a route while the daemon starts. The health route. The upgrade sources (GH-7070).

## Refs

- Navigator TASK-685 in this repo
- GH-7070 (the upgrade sources before the server start)

---

## Out of Scope

- The other late sources of the state answer (see the side track).
- A self-upgrade in the gateway mode.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| How to close the window | Start the gateway server later; set the sources earlier; a new state word "starting" | Set the sources earlier | The smallest change; the adapters already handle "no version check yet"; no change of the API |
| The version checker before it exists | Move its creation up; a guarded reference | A guarded reference | The creation needs objects that exist only later in the start code |
| Scope | The upgrade sources only; each late source | The upgrade sources only | The false statement "no self-upgrade" is the one seen; the others are a separate decision |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./cmd/pilot/ ./internal/gateway/ -run 'UpgradeSources|UpgradeStatusAdapter|UpgradeRequester|StatusUpgrade|ControlUpgrade'
```

---

## Done

- [ ] The leg S1 is merged and reviewed
- [ ] A release holds it, and a read of the box state in the first minute after an upgrade shows `idle`

---

## Refs

- Research of 2026-12-14 (session report): the start order of runPollingMode, the two adapters, the late sources of the state answer
- Evidence of 2026-12-14: `pilot_status` of the founder box at 15:38Z (`off`) and at 15:41Z (`idle`)

---

**Last Updated**: 2026-12-14

## Refs

- S1 → https://github.com/qf-studio/pilot/issues/7070
- S2 → https://github.com/qf-studio/pilot/issues/7092
