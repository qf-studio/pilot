# TASK-683: MCP control tools — an operator's agent pauses admission, starts the upgrade, retries a ticket and decides an approval, with a separate control token and an audit line

**Status**: 🔎 **12-15 19:42Z: the two pull requests with no session review (PR 7057 admission, PR 7063 upgrade start) are reviewed (level high): 8 live faults on main, 1 important: a self-upgrade ends an operator pause of admission. Repairs: [TASK-688](archive/TASK-688-control-tools-review-repairs.md); its first ticket #7105 is dispatched. Safe habit until its release: after a pause, read the status after each release and pause again when the owner `operator` is gone; call the upgrade tool one time and then read the status.** Before: ✅ **12-15 19:20Z: the token change on the founder box is done and proved, with the founder's word for each step. The environment source of the daemon is the start wrapper of the box (inline `export` lines, mode 0700); it now has `PILOT_GATEWAY_TOKEN`, `PILOT_WRITE_TOKEN` and `PILOT_CONTROL_TOKEN`, each made on the box. The config has `auth.type: api-token` with the three keys as `${NAME}`; the old files are kept beside the new ones (suffix `bak-20261215-before-api-token`). One full restart at 19:18Z on v2.343.1 with an idle queue (down about 4 seconds); start lines "write token: on" and "control routes are on". Proof on the box: `/metrics` with no token 200; a read route with no token or a wrong token 401, with the read token 200; the decision route with the read token 403 `write_token_required`, with the write token past the gate; the control ping with no token, the read token or the write token 401, with the control token 200; a pause and a resume of admission 200 each, and the state answer followed; six audit lines `component=gateway.control`. Proof from the laptop: the MCP entry `pilot` (read token, 18 tools) reads the state; a second entry `pilot-control` (read and control token, 23 tools) did a pause and a resume. The two values went to the laptop encrypted with a one-time key; no value is in a chat, a log or a record. Facts for the next operator: (a) the config edit and the full restart go together: a config with `${PILOT_CONTROL_TOKEN}` does not load in a process that has the old environment, and the self-upgrade keeps the environment; (b) `pilot config validate` under `umask 077` prints a false `run_as_user preflight failed` line; (c) the control token is refused on a read route (401), so a control client needs both tokens.** Before: ✅ **12-15 14:10Z: released in v2.343.0 (12-15 13:16Z, a hand tag with the founder's word); the founder box runs it since 13:27Z. The control routes are OFF on the box: its config has `auth.type: claude-code` and no token. NEXT, with the founder's word ("then we change the token"): the token change on the founder box. Plan: (1) make three secrets on the box (a read token, a write token of TASK-686, a control token), each in the environment of the daemon, never in a chat or a log; (2) the config of the box: `auth.type: api-token`, `token`, `write_token`, `control_token`, each as `${NAME}`; `run_as_user` is set already; (3) restart the daemon when it is idle; (4) the callers: the MCP entry of the laptop gets `PILOT_MCP_TOKEN` (and `PILOT_MCP_CONTROL_TOKEN` only for a client that may change state), a hand relay of an approval needs the write token; the board script and the metrics tunnel read `/metrics`, which needs no token; (5) proof: the read tools with the read token, 403 `write_token_required` for the read token on the decision route, a pause and a resume of admission with the control token, the audit lines in the daemon log; (6) a way back: the old auth block. Open before the start: where the start script of the box takes its environment values from.** Before: ✅ **12-15 12:02Z: each follow-up of the four session reviews is merged: the retry repair (#7072, PR 7086, with the minors of PR 7091), the approval repair (#7078), the two-review repair (#7082). On main and in no release yet (the newest release is v2.342.0). Open: the release, then the token change on the founder box (a read token, a write token of TASK-686, a control token) and the box proof.** Before: 🔎 **12-14 23:08Z: session reviews of the control route base (PR 7056: 2 important points, 6 small, 1 older) and of the control tools of `pilot mcp` (PR 7058: 2 important, 5 small). The worst: a call with a good token that ends in 404 or 405 has no audit line; a caller with no token can flood the daemon log; a tool blames the control token when the routes are off; `pilot mcp` does not start with a control token and a bind-all config host. One ticket covers the points, dispatched 23:09Z (`pilot` + `no-decompose`): [#7082](https://github.com/qf-studio/pilot/issues/7082); it runs after #7078. The retry repair (#7072) was held by the pre-PR review for two small points (an error text, a feature matrix row); the session repaired them on the branch by the SOP and removes the hold label after the push. The old decision route is now TASK-686 (a write token).** Before: 🔎 **12-14 21:37Z: session review of the approval decision pull request (PR 7064, level high, a read of the code): 2 important points, 2 older points, 3 small points. The worst: a reject reason that an agent writes is stored as reviewer feedback and goes into the prompt of each later run of the project (a prompt injection path). One ticket covers the points, dispatched 21:37Z (`pilot` + `no-decompose`): [#7078](https://github.com/qf-studio/pilot/issues/7078); it runs after #7072. One point is a founder decision: the old decision route stays open to the read token.** Before: 🔎 **12-14 20:58Z: session review of the retry pull request (PR 7065, level high, a read of the code, nothing run): 8 important points, 1 older defect of the GitHub client, 1 small point. The worst: a retry can act on the wrong project or the wrong repository; the id GH-150-1 acts on the issue 150; each retry resets the counts of the repick hard cap; "gesture applied" for a ticket that a hold label still stops. Four points checked by the session on main (the 30-second limit, Sscanf, recordSuccess, the registry by path). No live risk: the control routes are in no release and exist on no box. One ticket covers each point, dispatched 20:59Z (`pilot` + `no-decompose`): [#7072](https://github.com/qf-studio/pilot/issues/7072). The token change on the box waits for its merge and release.** Before: ✅ **12-14 19:50Z: each of the six code tickets is merged: the control token and route base (#7052, PR 7056), admission (#7053, PR 7057), the control tools of `pilot mcp` (#7054, PR 7058), the upgrade start (#7059, PR 7063), the approval decision (#7060, PR 7064), the ticket retry (#7061, PR 7065, at 19:48Z). Session read of the security core on main (`internal/gateway/control.go`, `GatewayControlToken`): the group is on the main mux behind its own gate with a constant-time compare of the control token; the read token and the loopback rule do not open it; the three conditions (api-token, control token, `run_as_user` of the claude_code executor) are checked in one function that both start sites use. Not reviewed by the session: the five other pull requests in full. Open: a release with the control routes, the founder's go for the token change on the box, the box proof.** Before: 🚀 **12-14 17:22Z: the first three tickets are merged (#7052, #7053, #7054; the last one at 17:21Z). Their code has the names that the texts K4 to K6 use, and the dry run of the three passes. Dispatched, one after the other (`pilot` + `no-decompose`): the upgrade start ([#7059](https://github.com/qf-studio/pilot/issues/7059)), the approval decision ([#7060](https://github.com/qf-studio/pilot/issues/7060), after #7059), the ticket retry ([#7061](https://github.com/qf-studio/pilot/issues/7061), after #7060). Open: a release with the control routes, the founder's go for the token change on the box, the box proof.** Before: 📝 **12-14 15:10Z: a second research of the code (the retry path of each state on main) corrected the leg K6: the gesture differs for each state (a stalled ticket keeps `pilot-blocked`, because the sweep looks only at such issues; a failed ticket has no probe and needs only the hold labels gone), the function opens the repick wait after a gesture, and the retry ladder labels are a rule of the tool. K4 names the state holder of the upgrade.** Before: 🚀 **12-14 15:06Z: three tickets dispatched with the founder's go ("go dispatch it all"), labels `pilot` + `no-decompose`, one after the other: the control token and the control route base ([#7052](https://github.com/qf-studio/pilot/issues/7052)), the pause and resume of admission ([#7053](https://github.com/qf-studio/pilot/issues/7053), after #7052), the control tools of `pilot mcp` ([#7054](https://github.com/qf-studio/pilot/issues/7054), after #7053). TASK-680 #7049 (HTTP `/mcp`) merged before the dispatch, so #7052 has no wait. Held: K4, K5, K6 until #7054 merges (their checks name code of the first three); a research of the retry gesture runs before K6.** Before: 📝 **12-14 14:52Z: the founder gave the four design answers (section "Decided by the founder"). The leg texts K4 (upgrade start), K5 (approval decision) and K6 (ticket retry) are written; K1 to K3 pass the dry run; the probes of K4 to K6 name code that K1 and K3 add, so their dry run passes only after those merge (the check stops an early dispatch). Not dispatched: the go for the dispatch and the go for the token change on the box are open.** Before: 📝 **12-13 13:40Z: the plan is written after a research of the code. Three leg texts are ready (the control token and the control routes base, the pause and resume of admission, the control tools of `pilot mcp`). The leg texts of the upgrade start, the approval decision and the ticket retry wait for the founder's design answers (section "Waits for you"). Nothing is dispatched: the founder decided "plan now, dispatch later" on 12-13.**
**Created**: 2026-12-13
**Assignee**: Pilot (legs), the session (plan, reviews)

---

## Context

**Problem**:
The MCP server of Pilot (TASK-680) has read tools only. An operator's agent can see that the daemon needs an action (a pause before maintenance, an upgrade that waits, a ticket that failed, a pull request that waits for a decision), but it cannot do the action. The operator goes back to a shell on the host, to the dashboard key or to a chat button.

**Goal**:
An MCP client with a separate control token can do four actions on a running daemon: pause and resume the admission of new tickets, start the self-upgrade, retry a ticket, and decide an approval request. Each action is one new or existing POST route of the daemon API. Each call writes one audit line that the tool `pilot_daemon_log` can read.

**What the code has today** (research of 2026-12-13):

- The daemon API has no control route for admission, upgrade or retry. The dispatcher has `PauseAdmissionFor(owner)` and `ResumeAdmissionFor(owner)` (`internal/executor/dispatcher.go`); a pause is a set of owners in memory, and admission opens when the last owner resumes. A restart or an upgrade drops each pause. A pause does not stop a run in progress.
- The self-upgrade starts from a channel in `runPollingMode` (`cmd/pilot/main.go`). Its writers are the version checker (auto) and the dashboard key `u`. The gateway has no link to it. The gateway mode has no self-upgrade.
- No retry command or route exists. A retry today is a GitHub gesture: the poller has re-arm sweeps that read labels and issue events (`cmd/pilot/rearm_*.go`) and call the store methods `Reclassify...ForRearm`. The generation rule of `execution_claims` stays inside `nextRetryGeneration`.
- The approval decision route exists: `POST /api/v1/approvals/{requestId}/decision` (`internal/gateway/approvals.go`). It is atomic; a second decision gets status 409.
- Auth: the type `claude-code` accepts each loopback caller with no token. The type `api-token` compares one bearer token. No route checks a scope. The existing POST routes (billing mode, approval decision, learnings) are open to each loopback caller on a daemon with the type `claude-code`. The founder box is such a daemon.
- Agent isolation: with `run_as_user`, a firewall rule closes the gateway port for the agent user, and each run proves it first. Without `run_as_user`, an agent run has the uid of the daemon: it can call the loopback port and read the config file, so a token in the config is no barrier.
- The package `internal/mcpserver` builds each tool from one table, with one GET caller and the read-only mark on each tool.

---

## Known Pitfalls & Patterns

- **PITFALL** (unwired-config-field-validated-but-dead): a config field with a Validate check and a default looks wired, but nothing reads it. The control token leg proves the wiring with a test through the real constructor of the gateway at both start sites, not only with a Validate test.
- **LEARNING** (slack-approval-click-not-received-relay-via-local-decision-api): operators relay an approval through the existing decision route from loopback on the box. The existing route keeps its rules; this task does not move it under the control token.
- **PITFALL** (pilot-stalled-status-is-retry-not-cancel, hard-cap-rearm-in-memory-gate): a retry that writes an executions row by hand breaks the generation rule. The retry route applies the gesture that the re-arm sweeps already honour and writes no row.
- **PITFALL** (mem-300): an agent with the uid of the daemon reads each secret of the daemon. The control routes exist only with `run_as_user`.

---

## Acceptance Criteria

- [ ] A daemon with no control token has no control route: each control path answers as an unknown path, also for a loopback caller.
- [ ] A daemon without `run_as_user` has no control route, with or without a control token, and says why in one log line at its start.
- [ ] The read token does not open a control route. The control token does not open through the loopback rule.
- [ ] With the control token, an MCP client pauses admission, sees the owner `operator` in the state answer, and resumes it. The resume does not end a pause of a different owner.
- [ ] Each control call writes one audit line with the action, the target, the caller name, the remote address and the outcome. The token is in no line.
- [ ] `pilot mcp` lists control tools only when its control token is set. Each control tool has no read-only mark.
- [ ] An agent run of Pilot cannot call a control route (proved on the box with the agent user).

---

## Route

### Phase 1: The base and the first action
- [x] 1. The daemon gets a control token in its config, a control route group that exists only with that token and with `run_as_user`, and one audit line for each call (#7052)
- [x] 2. A route pauses and a route resumes the admission of new tickets, with the fixed owner `operator` (#7053, needs 1)
- [x] 3. `pilot mcp` gets control tools: a second token from the environment, tools that are not read-only, and the two tools for admission (#7054, needs 2)

### Phase 2: The other actions
- [x] 4. A route and a tool start the self-upgrade; the answer says accepted, busy, or no new version (#7059, needs 3)
- [x] 5. A control route and a tool decide an approval request; the caller name is fixed by the tool (#7060, needs 4)
- [x] 6. A route and a tool retry a ticket through the label gesture that the re-arm sweeps read; GitHub tickets only (#7061, needs 5)

### Phase 2b: Review follow-up
- [ ] 6a. Nine review points of the ticket retry: the right project and repository, a strict task id, no reset of the retry counts, each hold label handled, a time limit below the write timeout, true error texts (#7072, needs 6)

- [ ] 6b. Review points of the approval decision: a reject reason of an agent is not stored as reviewer feedback, the old route refuses the caller name of MCP, an approve reason is kept, a time-out says that the decision may be stored (#7078, needs 6a)

- [ ] 6c. Review points of the control route base and of the control tools of `pilot mcp`: an audit line for each call, no log flood by a refused call, true error texts when the routes are off, no token in the tunnel process (#7082, needs 6b)

### Phase 3: Proof
- [ ] 7. The founder box gets a gateway token and a control token (operator, needs 1)
- [ ] 8. The box proof: each action from a laptop session, the audit lines, and the refusal for the agent user (operator and session, needs 2 to 7)

### Side tracks
- [ ] The existing POST routes (billing mode, approval decision, learnings) stay open to loopback callers on a daemon with the type `claude-code`; a separate decision can move them later

### Waits for you
- [ ] The old decision route (`POST /api/v1/approvals/{requestId}/decision`) is open to the READ token, and on a daemon with the type `claude-code` to each loopback caller. With the control routes on, a holder of the read token can still approve. Choices: leave it (the console uses that route with the read token); or a second credential for the console. Recommended: decide it in the security and identity study, and keep the box on the control token only for an agent.
- [ ] The go for the token change on the founder box (route step 7): each API caller of the box must then send the gateway token

### Decided by the founder (2026-12-14)
- [x] The go for the dispatch of the six tickets ("go dispatch it all").
- [x] The control routes exist only with `auth.type: api-token`, a control token and `run_as_user`.
- [x] The approval tool can approve, reject and ask for changes.
- [x] The retry covers GitHub tickets in the states failed, needs_human, stalled and canceled; it applies the label gesture and reports "gesture applied".
- [x] No control tool over HTTP `/mcp`, "not now": a deep study of security and identity comes first (a later, separate task).

---

## Implementation

### Phase 1
**Goal**: the security base and one low-risk action, end to end.

- `internal/gateway/auth.go`, `internal/config/config.go`: the field `control_token` of the auth config; Validate rules; a function of the config that returns the control token only when each condition holds.
- `internal/gateway`: a control mux under `/api/v1/control/`, registered only when the control token exists; its own bearer check in constant time; the audit line.
- `internal/gateway`: an interface for the admission control with a setter; the dispatcher satisfies it as it is.
- `internal/mcpserver`: a method field and a body in the tool table, a POST in the caller, the marks of each tool, a second token.
- `cmd/pilot/mcp.go`: the environment value `PILOT_MCP_CONTROL_TOKEN`.

### Phase 2
**Goal**: the three actions with open design points. See "Waits for you" and "Technical Decisions".

- Upgrade start: an interface that the start code of the polling mode implements; it reads the version check, sends to the channel with no block, and returns accepted, busy or no new version. The gateway mode answers 501.
- Approval decision: a control route that calls the code of the existing handler with a fixed caller name.
- Ticket retry: a control route that removes the hold label and adds the trigger label on the GitHub issue; it writes no executions row.

---

## Legs

Six tickets, one after the other: K1, K2, K3, K4, K5, K6. Each one changes the gateway server or the tool list of the one before it. K1 is dispatched after TASK-680 #7049 (HTTP `/mcp`) merges.

### LEG K1 — repo: qf-studio/pilot — title: feat(gateway): the daemon gets a control token and a control route group — the group exists only with the token and with run_as_user, checks the token itself and writes one audit line for each call

probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Config\)[[:space:]]GatewayAuthConfig\(
probe: present qf-studio/pilot func[[:space:]]\(a[[:space:]]\*Authenticator\)[[:space:]]Middleware\(
probe: present qf-studio/pilot RunAsUser[[:space:]]+string
probe: absent  qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Config\)[[:space:]]GatewayControlToke[n]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-683. The daemon API (`internal/gateway/server.go`) gets routes that change the state of the daemon (later issues add them: a pause of admission, a start of the upgrade, a retry, an approval decision). This issue adds only the base: a second token, a route group that exists only when it is safe, and the audit line. It adds one route with no effect, so the base can be tested.

The auth of the gateway is in `internal/gateway/auth.go`. The type claude-code accepts each caller from a loopback address with no token. The type api-token compares one bearer token in constant time. The config type is AuthConfig with the YAML keys type and token; the config loader expands `${NAME}` from the environment. The method GatewayAuthConfig in `internal/config/config.go` returns nil unless the type is api-token and the token is not empty. Read its comment: a config field with a Validate check was once wired to nothing. The same mistake must not happen here.

An agent run of Pilot must never reach a control route. With the config value run_as_user of the executor (the field RunAsUser in `internal/executor/backend.go`), the agent runs as a second OS user and a firewall rule closes the gateway port for that user. Without it, the agent has the uid of the daemon and can read the config file with each token. For this reason the control group exists only with run_as_user.

The gateway server is built at two places: the gateway mode (`internal/pilot/pilot.go`) and the polling mode (`cmd/pilot/main.go`).

## Scope

1. `internal/gateway/auth.go`: AuthConfig gets the field ControlToken with the YAML key control_token.
2. `internal/config/config.go`, Validate: a control token with a type that is not api-token is an error; a control token with an empty token is an error; a control token equal to the token is an error. Each error text names the key and holds no token value.
3. `internal/config/config.go`: a new method GatewayControlToken. It returns the control token only when GatewayAuthConfig is not nil, the control token is not empty AND the run_as_user value of the executor config is not empty. In each other case it returns an empty text. A second method or return value gives the reason as a short text for the log (no control token; no run_as_user; auth type is not api-token).
4. `internal/gateway`: the server gets the control token from each of the two start sites, through the constructor or a setter that the start code calls BEFORE the routes are registered. With an empty control token the server registers NO path under /api/v1/control/: such a path answers as each unknown path of the API.
5. With a control token: a new mux for the prefix /api/v1/control/ on the MAIN mux, NOT behind the middleware of the read token. Its own wrapper checks the header Authorization: the bearer value is compared with the control token in constant time. No header or a wrong value gives status 401. The read token gives 401. The loopback rule is never used on this prefix.
6. Each route of the group accepts only POST; another method gives 405. The request body has a limit of 64 KB.
7. The audit line: one helper that each control handler calls one time at its end. It writes one Info line with the component gateway.control and the pairs action, target, by, remote_addr and outcome (the status number and a short word). The value by comes from the request header X-Pilot-Actor, cut to 80 characters, and is "unknown" when the header is absent. The token is in no line. A refused call (401) also writes one line, with the action "refused" and no value by.
8. One route with no effect, for tests and for a client check: POST /api/v1/control/ping answers status 200 with {"ok":true} and writes the audit line with the action ping.
9. The start of the daemon writes one Info line: "control routes are on" or "control routes are off" with the reason of point 3.
10. `configs/pilot.example.yaml`: the key control_token as a comment below the key token, with one sentence: it opens the routes that change the state of the daemon, it needs the type api-token and run_as_user, and it must differ from the token. `.agent/system/FEATURE-MATRIX.md`: a new row "Control routes (base)".
11. Tests, table-driven. Test names begin with TestControlRoutes or TestGatewayControlToken:
    - GatewayControlToken: each condition that is absent gives an empty text and its reason; all conditions give the token.
    - Validate: the three error cases; no error text holds a token value.
    - Through the REAL construction path of each start site (or the one function that both use): with no control token, POST /api/v1/control/ping from a loopback address gets the same status as POST /api/v1/no-such-path; with a control token it gets 200.
    - With a control token: no header gives 401; the read token gives 401; the control token gives 200; a loopback caller with no header gives 401; GET gives 405; a body of 100 KB is refused.
    - The audit line: a good call writes exactly one line with each pair; a refused call writes one line with the action refused; no line holds the control token or the read token (capture the log in the test).
    - With the type claude-code and a control token in the config, Validate fails; with Validate skipped, the routes are still absent.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ ./internal/config/ ./cmd/pilot/ ./internal/pilot/ -run 'ControlRoutes|GatewayControlToken|Validate'` passes; paste the output into the PR body.
- [ ] Accept the read token on the control prefix -> the case of the read token fails
- [ ] Register the group with an empty run_as_user -> the case of the absent condition fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A control route with an effect (later issues). A scope check on the existing routes. A move of the existing POST routes (billing mode, approval decision, learnings). A change of the loopback rule for the read routes. A token store, a token rotation command, OAuth or users. The package internal/mcpserver and the command `pilot mcp`.

## Refs

- Navigator TASK-683 in this repo

---

### LEG K2 — repo: qf-studio/pilot — title: feat(gateway): two control routes pause and resume the admission of new tickets — with the fixed owner operator, so a resume never ends a pause of a different owner

probe: present qf-studio/pilot func[[:space:]]\(d[[:space:]]\*Dispatcher\)[[:space:]]PauseAdmissionFor\(owner
probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]SetAdmissionStatusSource\(
probe: absent  qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleControlAdmissio[n]\(

Depends on: #{{K1}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{K1}} merged first (the control route group, its token check and its audit helper).

Navigator TASK-683. The dispatcher (`internal/executor/dispatcher.go`) has the methods PauseAdmissionFor and ResumeAdmissionFor. A pause is a set of owner names in memory. Admission is closed while the set is not empty. A pause does not stop a run in progress: queued tickets stay queued and the pollers still add tickets. Owners that exist: the self-upgrade, the usage limit, the billing key and the platform breaker of the autopilot. A restart or an upgrade of the daemon drops each pause.

The state answer (handleStatus in `internal/gateway/server.go`) already shows admission_paused and admission_pause_owners; the gateway gets them through the interface AdmissionStatusSource, which the start code sets at two places in `cmd/pilot/main.go`.

An operator has no way to pause admission today (before maintenance of the host, for example).

## Scope

1. `internal/executor`: a new constant for the owner name "operator", beside the other owner constants.
2. `internal/gateway`: a new interface for the admission control with the two methods of the dispatcher, a field of the server and a setter. The start code sets it at each place where it sets the admission status source, with the same dispatcher.
3. Two routes in the control group: POST /api/v1/control/admission/pause and POST /api/v1/control/admission/resume. Each one calls the method of the source with the owner constant and NEVER with an owner from the request.
4. The answer of each route, as JSON with status 200: paused (the state after the call) and owners (the list after the call, an empty list and not null), read from the admission status source. A resume while a different owner holds a pause answers 200 with paused true and that owner in the list; it is not an error.
5. With no admission source (a daemon with no dispatcher), each route answers 503 with the text "admission control not available".
6. Each call writes the audit line of the group, with the action admission_pause or admission_resume and the target "operator".
7. The start of a pause writes one Warn line: the pause of the operator stays until a resume call or the next start of the daemon.
8. `.agent/system/FEATURE-MATRIX.md`: the row of the control routes names the two routes and the rule of the owner.
9. Tests, table-driven, test names begin with TestControlAdmission, with a real dispatcher where that is cheap and a fake source in the other cases:
   - A pause gives paused true with the owner operator; a second pause changes nothing; a resume gives paused false and an empty list (`[]` in the JSON text).
   - With a pause of the usage-limit owner in place: an operator pause adds a second owner; the operator resume leaves paused true with the usage-limit owner; the usage-limit owner is never removed by a route.
   - A request body that holds a field owner with a different name does not change the owner that the route uses.
   - No source gives 503.
   - Each call writes one audit line with its action.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ ./internal/executor/ -run 'ControlAdmission|ControlRoutes|Admission'` passes; paste the output into the PR body.
- [ ] Take the owner from the request body -> the case of the owner field fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A pause that survives a restart. A time limit of the pause. A stop of a run in progress. A route that resumes a pause of a different owner. A change of the dispatcher methods. The MCP tools (the next issue).

## Refs

- Navigator TASK-683 in this repo

---

### LEG K3 — repo: qf-studio/pilot — title: feat(cli): pilot mcp gets control tools — a second token from the environment, tools without the read-only mark, and the two tools that pause and resume admission

probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*caller\)[[:space:]]get\(ctx
probe: present qf-studio/pilot func[[:space:]]resolveMcpTarget\(flagURL
probe: present qf-studio/pilot func[[:space:]]TestMCPServerListsReadOnlyTools\(
probe: absent  qf-studio/pilot func[[:space:]]\(c[[:space:]]\*caller\)[[:space:]]pos[t]\(ctx

Depends on: #{{K2}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{K2}} merged first (the routes /api/v1/control/admission/pause and /api/v1/control/admission/resume).

Navigator TASK-683. The package internal/mcpserver builds the MCP server of the command `pilot mcp`. The tool table (`internal/mcpserver/tools.go`) has a name, a description, a route and arguments for each tool. The caller (`internal/mcpserver/caller.go`) has only a GET call. The function New (`internal/mcpserver/server.go`) gives EACH tool the read-only mark and the idempotent mark, and the instructions text of the server says that no tool changes state.

The daemon has a control route group now. It needs its own bearer token (the control token), not the read token. A control route answers 401 for the read token.

The command (`cmd/pilot/mcp.go`) takes the read token from the environment value PILOT_MCP_TOKEN or from the config, and it has no flag for a token, because a flag value shows in the process list. The same rule applies to the control token. The control token is NEVER read from the config file: a control tool exists only when the operator sets the environment value on purpose.

Read the annotations type of the module github.com/modelcontextprotocol/go-sdk (v1.9.1): a tool that is not read-only has a destructive mark whose default is true.

## Scope

1. `internal/mcpserver`: the tool table gets a second list for the control tools (or a kind field on each entry). A control entry has a method (POST) and can have a JSON body that the tool builds from its arguments.
2. The type Options gets the field ControlToken. The function New adds the control tools ONLY when it is not empty. With an empty value the tool list and each mark are exactly as today.
3. The caller gets a POST call. It sends the control token as the bearer value, NEVER the read token, and the header X-Pilot-Actor with the fixed text "pilot-mcp". The timeout, the rule of no redirect and the answer limit of the GET call apply. Status 200 and 202 give the body as the answer. Status 409 gives a tool error with the body. Status 401 or 403 gives the tool error "the daemon refused the control token". Status 404 gives the tool error "the daemon has no control routes (they need a control token and run_as_user in its config)". The token is in no error text.
4. The marks of a control tool: the read-only mark false; the destructive mark false and the idempotent mark true for the two admission tools (set both, do not use a default); the open-world mark false.
5. Two control tools:
   - pilot_admission_pause, the route /api/v1/control/admission/pause, no argument. The description says: the daemon starts no new ticket until a resume or its next start; runs in progress go on; a pause of a different owner is not changed.
   - pilot_admission_resume, the route /api/v1/control/admission/resume, no argument. The description says: it ends only the pause of the operator; the answer lists each owner that still holds a pause.
6. The instructions text of the server: with no control token it stays as today; with a control token it says that the tools with the word admission in their name change state and each other tool only reads.
7. `cmd/pilot/mcp.go`: the environment value PILOT_MCP_CONTROL_TOKEN gives the control token. No flag, no config key. With a target address that is not a loopback address and not https, the command refuses to start with a control token and says why (a control token must not go over a plain connection to a remote host). One line on stderr at the start says "control tools: on" or "control tools: off".
8. `docs/content/features/mcp-server.mdx`: a new section "Control tools" with a second table of the two tools, the three conditions on the daemon side, the environment value, and the sentence that an agent with these tools can stop the intake of the daemon. Extend the docs test so that it also reads the second table: each control tool needs a row, and the page names no control tool that the table does not have. `docs/content/cli/commands.mdx`: the environment value in the section of the command. `.agent/system/FEATURE-MATRIX.md`: the row of the MCP server names the control tools.
9. Tests, table-driven:
   - Package internal/mcpserver, names begin with TestMCPServerControl: with no control token the tool list is the same as before and TestMCPServerListsReadOnlyTools passes with no change of its asserts; with a control token the list has the two more tools, each read tool keeps its read-only mark and each control tool has read-only false, destructive false and idempotent true; pilot_admission_pause sends POST to the right path with the control token and the actor header, and the read token is in no header of that call; status 401 gives the text of the control token; status 404 gives the text of the absent routes; status 409 gives a tool error with the body; no error text holds a token.
   - Package cmd/pilot, names begin with TestMcpCmdControl: the environment value sets the control token; the config file never does; a plain http address of a remote host with a control token is refused; a loopback address and an https address are accepted.
   - The docs test fails when the row of a control tool is absent.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/mcpserver/ ./cmd/pilot/ -run 'MCPServer|McpCmd'` passes; paste the output into the PR body.
- [ ] Send the read token on a control call -> the case of the headers fails
- [ ] Add the control tools with an empty control token -> the case of the same tool list fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A control tool for the upgrade, the approval decision or the retry (later issues). A control tool over HTTP `/mcp`. A control token in the config file of the command or in a flag. A change of a read tool. A change of the gateway.

## Refs

- Navigator TASK-683 in this repo

---

### LEG K4 — repo: qf-studio/pilot — title: feat(gateway): a control route and a tool start the self-upgrade — the answer says accepted, busy, no new version or not supported

probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Config\)[[:space:]]GatewayControlToken\(
probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]SetUpgradeStatusSource\(
probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*caller\)[[:space:]]post\(ctx
probe: absent  qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleControlUpgrad[e]\(

Depends on: #{{K3}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{K3}} merged first (the control route group, its audit helper, and the control tools of the package internal/mcpserver).

Navigator TASK-683. The self-upgrade of the daemon runs in a goroutine of runPollingMode in `cmd/pilot/main.go`. It starts when a value arrives on the channel upgradeRequestCh. Two writers exist: the version checker (when the config has the automatic upgrade on) and the key u of the dashboard. The consumer reads the last version check (GetLatestInfo of upgrade.VersionChecker): with no new version it only writes a notice and goes on. A second request while one waits is dropped (the channel has room for one value). The gateway mode has no self-upgrade.

The state answer (GET /api/v1/status) has the key upgrade with the state of the upgrade (off, idle, available, draining, waiting, installing, awaiting_restart); the gateway reads it through UpgradeStatusSource.

An operator's agent cannot start the upgrade today. It must also learn at once what the daemon did with the request; the channel gives no answer.

## Scope

1. `internal/gateway`: a new interface with one method that asks for an upgrade and returns a result word, a field of the server and a setter in the style of the other setters. The result words: accepted, busy, no_update, not_supported.
2. `cmd/pilot/main.go`, the polling mode: an implementation of the interface beside the self-upgrade goroutine. It reads GetLatestInfo: no answer of the version check yet, no new version, or an answer with no release (the same three conditions as the consumer of the channel) gives no_update. The state holder is the type HotUpgradeStateHolder of `internal/upgrade/hotstate.go` (its method Snapshot); the start code creates it after the callback of the version checker, so the implementation sits after that point. A state of the upgrade that is not idle (read the state holder that the status source uses) gives busy. Else it sends to upgradeRequestCh with no block: a full channel gives busy, a sent value gives accepted. The gateway mode sets no source.
3. One route in the control group: POST /api/v1/control/upgrade, the handler handleControlUpgrade. It takes no body value. Answers, each as JSON with the fields result, current_version and latest_version: accepted gives status 202; busy gives 409; no_update gives 409; no source gives 501 with the result not_supported.
4. The call writes the audit line of the group with the action upgrade_start, the target (the latest version, or an empty text) and the outcome.
5. `internal/mcpserver`: one control tool with the name pilot_upgrade_start, the route /api/v1/control/upgrade, no argument. The marks: read-only false, destructive false, idempotent true (a second call while one runs changes nothing). The description says: the daemon installs the newest release after its active runs end; it does not stop a run; the answer says accepted, busy or no new version; read the progress with pilot_status. Status 501 gives the tool error "this daemon has no self-upgrade".
6. The instructions text of the MCP server with a control token names this tool as one that changes state (replace the rule of the word admission with a rule that covers each control tool).
7. `docs/content/features/mcp-server.mdx`: a row for the tool in the table of the control tools. `.agent/system/FEATURE-MATRIX.md`: the row of the control routes names the route.
8. Tests, table-driven:
   - Package internal/gateway, names begin with TestControlUpgrade: each result word gives its status and its fields; no source gives 501; the audit line has the action; GET gives 405.
   - Package cmd/pilot: the implementation with a fake version check and a fake state: no check answer and no new version give no_update; a state draining gives busy; a full channel gives busy; a free channel gives accepted and the channel holds one value.
   - Package internal/mcpserver, names begin with TestMCPServerControl: the tool exists only with a control token; it sends POST with the control token; status 202 gives the body; 409 gives a tool error with the body; 501 gives the text of point 5.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ ./internal/mcpserver/ ./cmd/pilot/ -run 'ControlUpgrade|MCPServer|McpCmd|UpgradeRequest'` passes; paste the output into the PR body.
- [ ] Send to the channel with a block -> the case of the full channel fails (the test has a time limit)
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A stop or a cancel of an upgrade. A self-upgrade in the gateway mode. A choice of the version. A change of the drain, of the automatic upgrade or of the dashboard key. A read tool (pilot_status already shows the state).

## Refs

- Navigator TASK-683 in this repo

---

### LEG K5 — repo: qf-studio/pilot — title: feat(gateway): a control route and a tool decide an approval request — approve, reject or ask for changes, with the caller name fixed by the tool and the rules of the existing decision route

probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleApprovalDecision\(
probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Config\)[[:space:]]GatewayControlToken\(
probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*caller\)[[:space:]]post\(ctx
probe: absent  qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleControlApprovalDecisio[n]\(

Depends on: #{{K4}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{K4}} merged first (it changes the same tool list and the same docs table).

Navigator TASK-683. The daemon has a route for the decision of an approval request: POST /api/v1/approvals/{requestId}/decision, the handler handleApprovalDecision in `internal/gateway/approvals.go`. Its body is the type decisionRequestBody: decision (approve, reject or request_changes), by (needed) and reason (needed for request_changes, at most 8 KB; else optional, at most 2 KB). The write is atomic: a second decision on the same request gets status 409. A request_changes is valid only for an approval of a pull request, and it has two more 409 answers with a code. The console and an operator's relay call this route today, behind the read rules of the API. That route does NOT change in this issue.

The MCP tool pilot_approvals lists the requests that wait (requestId, taskId, project, prNumber, kind, title).

The founder decided on 2026-12-14: an operator's agent can approve, reject and ask for changes through MCP. An approve can lead to a merge, so the tool calls a route of the control group (the control token, the audit line), and the caller name is fixed by the tool, not chosen by the model.

## Scope

1. `internal/gateway/approvals.go`: move the decision logic of handleApprovalDecision into one function that both routes call, with no change of its behaviour, its status codes or its answers. The existing route and its tests stay as they are.
2. One route in the control group: POST /api/v1/control/approvals/{requestId}/decision, the handler handleControlApprovalDecision. Its body has decision and reason only. A field by in the body is ignored. The caller name that goes into the decision is the text "mcp:" and the value of the header X-Pilot-Actor (the value that the audit helper reads, "unknown" when it is absent).
3. The answers are the answers of the shared function, with the same status codes and the same JSON bodies.
4. The call writes the audit line of the group with the action approval_decision, the target (the request id and the decision, for example "REQUESTID approve") and the outcome. The reason text is NOT in the audit line.
5. `internal/mcpserver`: one control tool with the name pilot_approval_decide, with the arguments request_id (needed), decision (needed, one of approve, reject, request_changes) and reason (optional text). The request id goes into the path with url.PathEscape; an empty value or a value with a slash gives the tool error "invalid id" and no HTTP call. A decision that is not one of the three words gives a tool error and no HTTP call. A request_changes with no reason gives a tool error and no HTTP call.
6. The marks of the tool: read-only false, destructive TRUE (an approve can merge a pull request and a decision cannot be changed), idempotent false. The description says: get the request id from pilot_approvals first; an approve of a pull request can merge it; a decision is final; ask the person before an approve unless the person already said which request to approve.
7. `docs/content/features/mcp-server.mdx`: a row for the tool in the table of the control tools, and one sentence that an approve can merge a pull request. `.agent/system/FEATURE-MATRIX.md`: the row of the control routes names the route.
8. Tests, table-driven:
   - Package internal/gateway, names begin with TestControlApprovalDecision, with the fake recorder and store of the existing approval tests: approve, reject and request_changes each give the status and the body of the existing route for the same input; the recorded caller name is "mcp:" plus the header value; a field by in the body does not change it; a second decision gives 409; an unknown request gives 404; the audit line has the request id and the decision and does NOT hold the reason text.
   - The existing tests of handleApprovalDecision pass with no change of their asserts.
   - Package internal/mcpserver, names begin with TestMCPServerControl: the tool exists only with a control token; the destructive mark is true; a good call sends POST to the right path with the JSON body; a request id with a slash, an unknown decision word and a request_changes with no reason give a tool error and the fake daemon gets no call; status 409 gives a tool error with the body.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ ./internal/mcpserver/ -run 'Approval|ControlRoutes|MCPServer'` passes; paste the output into the PR body.
- [ ] Take the caller name from the body -> the case of the field by fails
- [ ] Write the reason into the audit line -> the case of the audit line fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A change of the existing decision route, of its auth or of its callers. A new decision word. A tool that lists approvals (it exists). A merge call. A change of the approval rules of the autopilot.

## Refs

- Navigator TASK-683 in this repo

---

### LEG K6 — repo: qf-studio/pilot — title: feat(gateway): a control route and a tool retry a GitHub ticket — the daemon applies the label gesture that its poller and its re-arm probes read, opens the repick wait, and writes no execution row

probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]terminalCompletionChecker\)[[:space:]]tryRearmStalled\(
probe: present qf-studio/pilot func[[:space:]]latestRearmEvent\(events
probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Config\)[[:space:]]GatewayControlToken\(
probe: absent  qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleControlTaskRetr[y]\(

Depends on: #{{K5}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{K5}} merged first (it changes the same tool list and the same docs table).

Navigator TASK-683. The daemon has no retry command. A ticket whose last execution row is failed, needs_human, stalled or canceled runs again only after a gesture on its GitHub issue. The founder decided on 2026-12-14: the retry of this issue applies that gesture and lets the code that exists do the rest. It covers GitHub tickets only. Its answer says that the gesture is applied, not that the ticket is queued: the poller acts at its next tick.

A retry must NOT write an execution row or a claim by hand. Two notes of this repository say why: `.agent/knowledge/memories/pitfalls/pilot-stalled-status-is-retry-not-cancel.md` and `.agent/knowledge/memories/pitfalls/hard-cap-rearm-in-memory-gate.md`. Read both.

The rule is DIFFERENT for each state. A research of the code on 2026-12-14 found this; check each line against the code before you rely on it:

- canceled: the probe tryRearmCanceled (`cmd/pilot/rearm_canceled.go`). The issue is open and has the trigger label, and it has an event that is newer than the end time of the row: a labeled event of the trigger label, a reopened event or a renamed event (latestRearmEvent). It checks no hold label.
- needs_human: the probe tryRearmNeedsHuman (`cmd/pilot/rearm_needs_human.go`). The issue is open, has the trigger label, and does NOT have the label pilot-needs-human (the constant LabelNeedsHuman in `internal/ghissue/admission.go`). Evidence: a labeled event of the trigger label, or an unlabeled event of pilot-needs-human, newer than the hold.
- stalled: the probe tryRearmStalled, called only by sweepStalledRearm (`cmd/pilot/rearm_stalled.go`). The sweep looks ONLY at issues that have the label pilot-blocked or a label of the family pilot-retry-ready. So the gesture must NOT remove pilot-blocked: the probe removes it itself after its evidence check. The sweep skips an issue with pilot-needs-human. Evidence: a labeled event of the trigger label or of the retry-ready family, newer than the stall.
- failed: NO probe exists. A failed row is not a terminal row, so the poller of the module studio-sdk takes the issue again when its candidate filter lets it through. The filter skips the labels pilot-in-progress, pilot-blocked, pilot-needs-clarification and pilot-done, and it has its own rule for pilot-failed (an in-memory count of 3 tries for each process). The gesture for this state removes pilot-failed, pilot-blocked and pilot-needs-clarification; the trigger label stays.

One more gate applies to each state: the repick wait (the variable repickBackoff in cmd/pilot, `cmd/pilot/repick_backoff.go`). While its window is open for a task, no probe runs for it, and the window can last several minutes. Only a success of a probe calls repickBackoff.recordSuccess today. A stalled row that hit the repick hard cap of the dispatcher (5 drops in a row) starts again only through tryRearmStalled, which calls recordSuccess.

The label names are constants in `internal/adapters/github/types.go` and `internal/ghissue/admission.go`. The trigger label of a project comes from its config. The GitHub client is the concrete type Client of `internal/adapters/github/client.go` (GetIssue, ListIssueEvents, AddLabels, RemoveLabel, ListPullRequests, FindOpenPRByBranch); the tests of the probes use a test HTTP server with NewClientWithBaseURL (see `cmd/pilot/rearm_canceled_test.go`).

## Scope

1. A new file in cmd/pilot with one function that applies the retry gesture for one task id of one project. It reads the last row with the store method GetLatestExecutionByExactTaskID (NOT the method with the substring match). Its refusals, each with NO label change:
   - No row: "unknown task".
   - The last row is queued or running: "in progress".
   - The last row is completed: "already done".
   - A status that is not failed, needs_human, stalled or canceled (superseded, for example): "not retriable", with the status.
   - The issue is closed: "issue closed".
   - The issue does not have the trigger label and the status is canceled, needs_human or stalled: the gesture adds it (see point 2); this is not a refusal.
   - A pull request is open for the branch of the task (FindOpenPRByBranch with "pilot/" and the task id): "open pull request".
   - The issue has the label pilot-retry-exhausted or pilot-failed-retry-exhausted: "retry budget used up". This is a rule of this tool (the retry does not go past the retry ladder of the daemon), not a rule of the poller; say so in a comment.
2. The gesture for each status, as ONE table in the code with a comment for each entry that names the function that reads it:
   - canceled: remove the trigger label when it is on the issue, then add it.
   - needs_human: remove pilot-needs-human, then remove the trigger label when it is on the issue and add it.
   - stalled: remove pilot-needs-human when it is on the issue; do NOT remove pilot-blocked; add pilot-blocked when the issue has neither pilot-blocked nor a label of the retry-ready family (so the sweep sees the issue); then remove the trigger label when it is on the issue and add it.
   - failed: remove pilot-failed, pilot-blocked and pilot-needs-clarification when they are on the issue. No change of the trigger label when it is on the issue; add it when it is absent.
   The function returns the list of the label changes that it made, in order.
3. After a gesture with no error the function opens the repick wait of the task: it calls repickBackoff.recordSuccess with the key of repickBackoffKey for the project and the task. This is the only state that the function writes outside GitHub. Check in the code that this call does not write an execution row or a claim; when it does more than the wait state, stop and say so in the pull request.
4. An error of GitHub in the middle of a gesture: the function stops, returns the changes that it made and the error. It does not try to undo them.
5. Prove each gesture against the REAL code, with a test HTTP server as the GitHub API that keeps the labels and the events of one issue (a label change adds an event with the time of the test clock, one second or more after the end time of the row):
   - canceled, needs_human: after the gesture, the real probe function answers that the task is re-armed.
   - stalled: after the gesture, the real sweep (sweepStalledRearm, or the function that builds its candidate list plus tryRearmStalled) re-arms the task. One more case: a gesture that removed pilot-blocked would NOT be seen by the sweep (this case guards the rule of point 2).
   - failed: after the gesture, the issue has none of the labels that the candidate filter of the poller skips. Use the label constants; when the filter of the module can be called from a test, call it.
   If a state cannot pass its real code path by this gesture, do not invent a store write: return "not retriable" for that state and say so in the pull request.
6. `internal/gateway`: a new interface with one method (task id, project path) that returns the result word, the label changes and an error, a field of the server and a setter. Only the start code of the polling mode sets it (the re-arm probes run only there). In the gateway mode the source stays nil.
7. One route in the control group: POST /api/v1/control/tasks/{taskId}/retry, the handler handleControlTaskRetry, with the optional body field project (the project path; the same rule as the route /api/v1/tasks/{taskId} for a daemon that serves more than one project). A task id that does not begin with "GH-" gives status 400 with the text "retry covers GitHub tickets only".
8. Answers as JSON with the fields result and changes: "gesture applied" gives 202; each refusal of point 1 except "unknown task" gives 409; "unknown task" gives 404; no source gives 501; an error of GitHub gives 502 with a short text, the changes that were made, and no token.
9. The call writes the audit line of the group with the action task_retry, the target (the task id) and the outcome (the result word).
10. `internal/mcpserver`: one control tool with the name pilot_task_retry, with the arguments task_id (needed) and project (optional). The task id goes into the path with url.PathEscape; an empty value or a value with a slash gives "invalid id" and no HTTP call. The marks: read-only false, destructive false, idempotent false. The description says: for a GitHub ticket whose last run failed, was held for a person, stalled or was canceled; it changes labels on the issue so that the daemon starts the ticket again at one of its next polls; the answer lists the label changes; read the result later with pilot_task.
11. `docs/content/features/mcp-server.mdx`: a row for the tool in the table of the control tools. `.agent/system/FEATURE-MATRIX.md`: the row of the control routes names the route, the gesture of each state and the rule that the retry writes no execution row.
12. More tests, table-driven:
    - Names begin with TestRetryGesture: each refusal of point 1 makes no label change (the test server records none); a newer queued row after an older failed row gives "in progress"; an error of the test server at the second label call returns the first change and the error.
    - The wait: after a good gesture the repick wait of the task is open (the same check that the tests of repick_backoff use); after a refusal it is not changed.
    - Package internal/gateway, names begin with TestControlTaskRetry: each result word gives its status; a task id without "GH-" gives 400; no source gives 501; an error of the source gives 502 and the answer holds no token; the audit line has the task id and the result.
    - Package internal/mcpserver, names begin with TestMCPServerControl: the tool exists only with a control token; a good call sends POST with the project in the body only when it is given; a task id with a slash gives "invalid id" and no call.
    - A test reads the new file of point 1 (go/parser) and fails when it calls a store method whose name begins with Reclassify, Claim, Update, Set, Insert or Delete.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ ./internal/gateway/ ./internal/mcpserver/ -run 'RetryGesture|ControlTaskRetry|MCPServer|Rearm'` passes; paste the output into the PR body.
- [ ] Remove pilot-blocked in the gesture of the stalled state -> the stalled case of point 5 fails
- [ ] Keep pilot-needs-human in the gesture of the needs_human state -> the needs_human case of point 5 fails
- [ ] Change labels for a ticket with a used-up retry budget -> the case of the refusal fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A retry of a ticket of a tracker that is not GitHub. A write of an execution row or of a claim. A lift of the retry ladder (the exhausted labels). A reopen of a closed issue. A change of a re-arm probe, of the sweep, of the dispatcher caps or of the poller. A retry of a superseded row. A retry of many tickets in one call. The gateway mode.

## Refs

- Navigator TASK-683 in this repo

---

### LEG K7 — repo: qf-studio/pilot — title: fix(gateway): nine review points of the ticket retry — the right project and repository, a strict task id, no reset of the repick counters, each hold label handled, a time limit below the write timeout, and true error texts

probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleControlTaskRetry\(
probe: present qf-studio/pilot func[[:space:]]\(r[[:space:]]\*taskRetryRegistry\)[[:space:]]add\(projectPath
probe: present qf-studio/pilot const[[:space:]]taskRetryTimeout
probe: absent  qf-studio/pilot func[[:space:]]TestRetryGesture_KeepsTheRepickCount[s]

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-683. The ticket retry of GH-7061 (the route POST /api/v1/control/tasks/{taskId}/retry, the files `cmd/pilot/task_retry.go` and `cmd/pilot/task_retry_source.go`, the handler handleControlTaskRetry in `internal/gateway/control.go`, the tool pilot_task_retry in `internal/mcpserver/tools.go`) is merged and not released. A review of its pull request on 2026-12-14 found the points below. A follow-up of the daemon's own review (GH-7068) is on main already: read the code of main FIRST, and for each point write in the pull request "fixed here" or "already on main" with the place. The retry changes labels on real issues and starts paid runs, so each point has a test.

The points:

1. Wrong error for an unknown task. The route answers 404 with the JSON result "unknown task". The POST of the caller (`internal/mcpserver/caller.go`) maps EACH 404 to the text "the daemon has no control routes", so the agent gets a false cause.
2. The project of the request is dropped. With the dashboard scope of one project the handler uses the scope path and ignores the body field project, a rule copied from a read route. A ticket of a second project of the daemon cannot be retried, or the gesture hits the same number in the wrong project.
3. A guess between projects. With no project, the source takes the newest row with that task id over all projects. Issue numbers repeat between repositories.
4. Two repositories under one project path. The registry of the retry is keyed by the project path and a second entry replaces the first (the default repository and each project with no path share the default path). The gesture can change labels in the wrong repository.
5. A loose task id. The route checks only the prefix "GH-", and the number is read with Sscanf, which ignores text after the number. The id "GH-150-1" acts on the issue 150.
6. "Gesture applied" for a ticket that still cannot start. The gesture of a state leaves hold labels that it does not own: for a failed row the label pilot-needs-human; for a canceled or needs_human row the labels pilot-blocked and pilot-needs-clarification. The admission check of the host (`internal/ghissue/admission.go`) and the candidate filter of the poller still refuse the issue. The label pilot-in-progress on the issue also stops the poller.
7. The retry resets the counters of the repick hard cap. After a gesture the code calls repickBackoff.recordSuccess, which deletes the whole wait state of the task (the count of drops in a row and the other counts). An agent that calls the retry after each failure keeps a ticket below the hard cap of the dispatcher for ever, and each loop pays for a run.
8. The answer can be lost. The gesture can take 30 seconds (taskRetryTimeout); the write timeout of the gateway server and the call timeout of the MCP caller are 15 seconds. The client sees an error, the daemon finishes the label changes, and a second call can start a second run. The trigger label can also stay removed when the time ends between its removal and its add.
9. RemoveLabel of the GitHub client (`internal/adapters/github/client.go`) treats a 404 as "the label is gone" only when the error body is empty. GitHub answers 404 with a JSON body, so a label that a second actor removed a moment before makes the gesture fail with 502.

## Scope

1. Point 1: the tool pilot_task_retry (and each control tool whose route answers 404 for a missing object, check pilot_approval_decide) tells the two cases apart: a 404 whose body is JSON with a field result (or the documented error body of the route) comes back as a tool error with that body; each other 404 keeps the text of the absent control routes. Do it with the per-tool status table that the caller has, or with one body check in the POST; no token in a text.
2. Point 2: for this route the body field project, when it is given, decides the project. With the dashboard scope of one project and a body project that is a DIFFERENT configured project: use the body project when the daemon polls that project; a project that the daemon does not know gives 404 "unknown project". Keep the scope rule of the READ routes as it is.
3. Point 3: with no project and rows of that task id in more than one project, answer 409 with the result "project needed" and the list of the project names; no label change.
4. Point 4: the registry keeps each checker of a project path. When a path has more than one repository, the retry needs the repository to be clear: take the checker whose repository holds an OPEN issue of that number with the trigger label or a hold label of Pilot; when zero or more than one match, answer 409 "repository not clear" and change nothing.
5. Point 5: a valid task id is "GH-" and digits only (parse with strconv.Atoi, a number above 0). Each other id gives 400 with the text "retry covers GitHub tickets only (GH- and a number)". Check in the store code if a decomposed sub-ticket has rows with an id such as GH-150-1; if it does, say so in the pull request; this issue refuses such an id.
6. Point 6: before a gesture, read the labels of the issue. The label pilot-in-progress gives the refusal "in progress" (409, no change). The gesture of EACH state then removes each hold label of the admission set that is on the issue (pilot-needs-human, pilot-needs-clarification, pilot-failed, and pilot-blocked) with ONE exception that stays: for a stalled row pilot-blocked is NOT removed (the sweep needs it). Update the gesture table and its comments. After the gesture, a check function with the admission label list of `internal/ghissue/admission.go` must find no label of that list on the issue, except pilot-blocked for the stalled state.
7. Point 7: the retry opens only the WAIT of the task and keeps its counts. Add a method to the repick wait (`cmd/pilot/repick_backoff.go`) that clears the time of the next try in memory and in the stored row and does not change a count; the retry calls it in place of recordSuccess. When the count of drops in a row is at the hard cap of the dispatcher (read the constant) and the status is failed, answer the refusal "retry budget used up" (409, no change). The probe of a stalled row still calls recordSuccess itself; do not change the probe.
8. Point 8: the time limit of the whole gesture is 10 seconds (the constant, with a comment that names the write timeout of the gateway). The pair "remove the trigger label, add the trigger label" is safe against the limit: when the removal is done, the add runs with its own short time limit (3 seconds) also when the limit of the gesture has passed; when the add fails, the answer is 502, the changes list holds the removal, and the error text says "the trigger label is OFF the issue; add it by hand". The audit line has the same outcome word.
9. Point 9: RemoveLabel returns nil for each 404 of the API (use the typed API error or the helper that the client has for "not found"), with or without a body. Check each caller of RemoveLabel: none may rely on the error of a 404. The fake GitHub of the retry tests answers a 404 with a JSON body.
10. An error of the store read before a GitHub call gives 500 with the text "the execution store did not answer; no label was changed" (keep it when main has it already).
11. `docs/content/features/mcp-server.mdx` and `.agent/system/FEATURE-MATRIX.md`: the row of the retry names the new refusals (project needed, repository not clear, in progress by label) and the rule that the retry does not reset the retry counts.
12. Tests, table-driven; each point has a case that fails on the code of today:
    - Point 1: the tool with a fake daemon that answers 404 {"result":"unknown task"} gives a tool error with "unknown task"; a plain 404 gives the text of the absent routes.
    - Point 2: scope of one project A, body project B that the daemon polls: the source gets B. A project that is not configured: 404.
    - Point 3: rows of GH-12 in two projects and no project: 409 "project needed", and the test GitHub server gets no label call.
    - Point 4: two repositories under one path; only one has the open issue with a Pilot label: that repository gets the gesture; both have it: 409 "repository not clear", no label call.
    - Point 5: the ids "GH-150-1", "GH-", "GH-0", "GH-12abc" give 400 and no store read; "GH-12" passes.
    - Point 6: a failed row with the label pilot-needs-human: the label is removed and the admission check finds no hold label; a canceled row with pilot-blocked: removed; a stalled row keeps pilot-blocked; each state with pilot-in-progress: 409 "in progress", no change.
    - TestRetryGesture_KeepsTheRepickCounts: a task with 3 drops in a row and an open wait; after the retry the wait is open for a new try and the count is still 3 (in memory and in the stored row). At the hard cap with a failed row: "retry budget used up", no label call.
    - Point 8: a test GitHub server that answers each call after 4 seconds: the gesture ends inside 11 seconds with 502; when the removal of the trigger label was done, the add was still sent. A server that fails the add: the error text names the trigger label.
    - Point 9: RemoveLabel with a 404 and a JSON body returns nil; with a 500 returns an error.
    - The existing tests of the retry pass; change only the asserts that the points above make wrong, and name each such change in the pull request.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ ./internal/gateway/ ./internal/mcpserver/ ./internal/adapters/github/ -run 'RetryGesture|TaskRetry|ControlTaskRetry|MCPServer|RemoveLabel|RepickBackoff|Rearm'` passes; paste the output into the PR body.
- [ ] Call recordSuccess again in the retry -> TestRetryGesture_KeepsTheRepickCounts fails
- [ ] Take the newest row over all projects again -> the case of point 3 fails
- [ ] Read the issue number with Sscanf again -> the case of "GH-150-1" fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A change of a re-arm probe, of the sweep, of the dispatcher caps or of the poller. A retry of a sub-ticket id. A retry for a tracker that is not GitHub. A change of the other control routes, except the 404 text of point 1. A change of the write timeout of the gateway. The scope rule of the read routes.

## Refs

- Navigator TASK-683 in this repo
- GH-7061 (the ticket retry), GH-7068 (the follow-up of the daemon's review)

---

### LEG K8 — repo: qf-studio/pilot — title: fix(gateway): five review points of the approval decision through MCP — a reject reason of an agent is not stored as reviewer feedback, the old route refuses the caller name of MCP, an approve reason is kept, a time-out says that the decision may be stored, and the audit line and the docs are exact

probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleControlApprovalDecision\(
probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleApprovalDecision\(
probe: present qf-studio/pilot func[[:space:]]controlAudit\(r
probe: absent  qf-studio/pilot func[[:space:]]TestControlApprovalDecision_RejectWritesNoReviewerLearnin[g]

Depends on: #7072

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #7072 merged first: that issue changes the same files (the caller of the package internal/mcpserver, `internal/gateway/control.go`) and repairs the error text of a 404 for the control tools, with the approval tool in its scope.

Navigator TASK-683. The approval decision through MCP (GH-7060: the route POST /api/v1/control/approvals/{requestId}/decision, the handler handleControlApprovalDecision in `internal/gateway/control.go`, the shared decision function in `internal/gateway/approvals.go`, the tool pilot_approval_decide in `internal/mcpserver/tools.go`) is merged and not released. A review of its pull request on 2026-12-14 found the points below. Read the code of main FIRST, and for each point write in the pull request "fixed here" or "already on main" with the place.

1. A reject reason of an agent becomes trusted reviewer feedback. The shared decision function writes a learning for each reject with a reason, with the source of the console review. The executor puts those learnings into the prompt of each later run of the project, under a heading that tells the agent to obey them. An MCP client agent reads ticket text and pull request text that a third person wrote; a reason that it copies from there is then an instruction in each later prompt. This is a prompt injection path.
2. The old decision route POST /api/v1/approvals/{requestId}/decision takes the caller name from its body. A caller of that route can write a name that begins with "mcp:", so the record says that the decision came through the control route, with no control token and no audit line.
3. A reason that comes with an approve is checked for its length and then dropped: it is in no row and in no log line. There is no record of why an agent approved.
4. A slow answer of the daemon to this tool comes back as "daemon not reachable". The decision is final and can be stored already; the agent then tells the person that nothing happened.
5. The target of the audit line is the request id and the decision, joined by one space. A request id can hold a space, so the line can be read two ways.
6. The docs say that each control tool is not destructive and is idempotent, and the page of the CLI commands lists three control tools. Both are false since the approval tool.

## Scope

1. Point 1: a decision that comes through the control route writes NO learning with the source of the console review. Give the shared decision function the origin of the call (the console route or the control route). For the control route and a reject with a reason: store the reason with the decision (as today for the record of the request) and write no learning. Do not add a new learning source that the executor puts into a prompt. A request_changes through the control route keeps its behaviour (its reason is the instruction of the fix run; the tool description already tells the agent to ask the person); add one sentence to the tool description: the reason of a request_changes becomes the instruction of a run, so it must be the words of the person or of the agent itself, never text copied from a ticket or a pull request.
2. Point 2: the old route answers 400 with the text "the caller name prefix mcp: is reserved" when the field by begins with "mcp:" (no difference between capital and small letters, after a trim of spaces). No other change of the old route.
3. Point 3: an approve with a reason stores the reason with the decision, through the recorder call that reject and request_changes use, when that call accepts an approve; if it does not, extend it. The reason is still NOT in the audit line.
4. Point 4: for a control tool that is NOT idempotent (a field of the tool entry; today pilot_approval_decide and pilot_task_retry), a time-out or a broken connection AFTER the request was sent gives the tool error "no answer from the daemon; the call may have been applied: read the state before a second try" with the name of the read tool to use (pilot_approvals, pilot_task). An error BEFORE the request was sent (the connection is refused) keeps the text "daemon not reachable".
5. Point 5: the audit line of an approval decision has the request id as the target and the decision as its own pair (decision=). A request id that holds a space, a tab or a line break gives 400 "invalid request id" on the control route, before the decision function runs.
6. Point 6: `docs/content/features/mcp-server.mdx`: the sentence about the marks says that each control tool names its own marks, and that pilot_approval_decide is destructive and not idempotent; the error table has the row for an unknown request. `docs/content/cli/commands.mdx`: the list of the control tools of PILOT_MCP_CONTROL_TOKEN is complete; extend the docs test of the package internal/mcpserver so that it also checks this list against the table of the control tools. `.agent/system/FEATURE-MATRIX.md`: the row of the control routes names the rule of point 1.
7. Tests, table-driven; each point has a case that fails on the code of today:
   - TestControlApprovalDecision_RejectWritesNoReviewerLearning: a reject with a reason through the control route: the decision is recorded with its reason, and the fake learning store gets NO write. The same reject through the old route still writes the learning (the existing test passes with no change).
   - The old route with by "mcp:pilot-mcp" and with " MCP:x": 400 and no decision. A normal name: as today.
   - An approve with a reason through the control route: the recorder gets the reason; the audit line does not hold it.
   - The tool with a fake daemon that accepts the request and then does not answer inside the limit (set the limit small through a variable of the package): the text of point 4 with pilot_approvals. A closed fake daemon: "daemon not reachable at". An idempotent control tool with a time-out keeps the text of today.
   - The audit line of a decision has target and decision as two pairs; a request id "req-9 approve" (escaped in the path) gives 400 and no decision.
   - The docs test fails when the CLI page does not name a control tool.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ ./internal/mcpserver/ -run 'Approval|ControlRoutes|MCPServer'` passes; paste the output into the PR body.
- [ ] Write the learning for a reject of the control route again -> TestControlApprovalDecision_RejectWritesNoReviewerLearning fails
- [ ] Accept the name "mcp:x" on the old route -> its case fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A change of the auth of the old decision route (which token it needs is a decision of the founder, TASK-683). A change of the approval rules of the autopilot or of the feedback setting of the reviews. A new decision word. The 404 text of the control tools (GH-7072). The other control routes, except the shared text of point 4.

## Refs

- Navigator TASK-683 in this repo
- GH-7060 (the approval decision through MCP), GH-7072 (the review points of the retry)

---

### LEG K9 — repo: qf-studio/pilot — title: fix(gateway): review points of the control route base and of the pilot mcp control tools — each control call has its audit line, a refused call cannot flood the log, true error texts when the routes are off, and the control token stays out of the tunnel process

probe: present qf-studio/pilot func[[:space:]]controlAuthGate\(token
probe: present qf-studio/pilot func[[:space:]]readControlBody\(w
probe: present qf-studio/pilot func[[:space:]]mcpControlSafeURL\(baseURL
probe: present qf-studio/pilot func[[:space:]]checkEnvVarReferences\(raw
probe: absent  qf-studio/pilot func[[:space:]]TestControlRoutes_EachCallWithATokenHasAnAuditLin[e]

Depends on: #7078

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #7078 merged first: that issue changes the same files (`internal/gateway/control.go`, the caller and the tool table of the package internal/mcpserver, the docs page of the MCP server).

Navigator TASK-683. Two reviews of 2026-12-14 (the control route base of GH-7052 and the control tools of `pilot mcp` of GH-7054) found the points below. The code is merged; the control routes exist on no daemon yet. Read the code of main FIRST, and for each point write in the pull request "fixed here" or "already on main" with the place.

Part A, the gateway (`internal/gateway/control.go`, `internal/config/config.go`):

A1. A call with a good control token that ends in 404 (an unknown path) or 405 (a wrong method) writes NO audit line: the gate writes a line only for a 401, and each handler writes its own line; the mux answers 404 and 405 itself. The contract says one line for each call.
A2. A caller with no token can write lines of any length into the daemon log: the refused branch of the gate logs the path of the request as the target with no cut and no limit of the rate. Real lines then leave the range that the route of the daemon log reads.
A3. With the log level warn or error, each audit line is lost (they are Info lines), the refused ones too.
A4. readControlBody answers 413 "too large" for EACH read error, also for a client that stopped.
A5. The rule "the control token differs from the read token" is only in Validate. The functions that turn the routes on (GatewayControlToken, the check of the server) do not check it.
A6. A control token with a space at its start or end is accepted, the start line says "on", and no client can pass.
A7. The path /api/v1/control (no slash at its end) and a path with a double slash get a redirect of the mux before the gate: no token check and no audit line, and a caller with no token learns that the routes are on.
A8. The reason "auth type is not api-token" is also given when the type IS api-token and the read token is empty.
A9. An older defect: the env check of the config loader (checkEnvVarReferences) reads COMMENT lines. A config copied from `configs/pilot.example.yaml` with the comment lines of token and control_token fails to load when the environment value is unset.

Part B, the command and the tools (`cmd/pilot/mcp.go`, `cmd/pilot/mcp_tunnel.go`, `internal/mcpserver`):

B1. With the control routes OFF on a daemon with the type api-token, a path under /api/v1/control/ falls to the API group behind the read token, which answers 401 to the control token. The tool then says "the daemon refused the control token", and the operator replaces a correct token. The 404 text of the absent routes shows only on a daemon with no api-token auth.
B2. With a control token set and a config whose gateway host is a bind-all address (0.0.0.0 or [::]), `pilot mcp` refuses to start (the check mcpControlSafeURL sees a "remote plain connection"), and the read tools are lost too.
B3. With a tunnel command, the tunnel process (the shell and its children) gets PILOT_MCP_CONTROL_TOKEN and PILOT_MCP_TOKEN in its environment.
B4. The test TestMcpCmdControlStartLine fails on a machine that has PILOT_MCP_TUNNEL_COMMAND set.
B5. The field method of a control tool entry is never sent (each control call is a POST), and a control entry with arguments and no body function drops them with no error.
B6. The docs test lets a control tool stand in the table of the read tools, and it finds the section of the control tools by a part of a line.

## Scope

1. A1 and A7: the gate is the ONE place for the audit of a call that no handler audits. Wrap the response writer in the gate to learn the status; when the handler wrote no audit line for the request (a mark in the request context that the audit helper sets), the gate writes one with the action "unknown" and the status. Register the exact path /api/v1/control behind the same gate, and make the control mux answer a path that is not clean with 404 and not with a redirect. With the routes off, nothing of this applies.
2. A2: the target of an audit line is cut to 200 characters (runes). A refused call logs only the fixed prefix and the cut path. A limit of the rate for the refused line: at most 10 lines for each second for the whole gate, and one more line "refused calls dropped from the log" with the count when the limit was passed (a small counter with a mutex; a test sets the clock).
3. A3: each audit line of a REFUSED call is a Warn line. The line of an accepted call stays Info. `docs/content/features/mcp-server.mdx` and the row of the control routes in `.agent/system/FEATURE-MATRIX.md` say: the audit lines of accepted calls need the log level info.
4. A4: answer 413 only for the error of the size limit of the body (http.MaxBytesError); each other read error answers 400 with the audit word bad_body.
5. A5 and A6: GatewayControlToken returns an empty text with the reason "control token equals the read token" when they are equal, and with "control token has a space at its start or end" in that case; Validate refuses such a token too. The server check does the same compare.
6. A8: with the type api-token and an empty read token the reason is "no read token".
7. A9: checkEnvVarReferences skips a line whose first character that is not a space is "#". A test loads a config with the comment lines of the example file and no environment value.
8. B1: with the control routes OFF, the gateway answers each request under /api/v1/control/ (and the exact path) with 404 and the JSON body {"error":"control routes are off"} BEFORE the middleware of the read token, for each auth type; no audit line (the routes do not exist). The tool text for a 404 with that body stays "the daemon has no control routes (they need a control token and run_as_user in its config)". Update the error table of the docs page.
9. B2: for the address that comes from the CONFIG (not from --url, the environment or a tunnel), a host that is an unspecified address (0.0.0.0, [::]) is replaced by 127.0.0.1 before the check and before the calls. Check that the read path of the command does the same today; if it does not, apply the same replacement there.
10. B3: the tunnel command starts with an environment that has NO PILOT_MCP_CONTROL_TOKEN and NO PILOT_MCP_TOKEN. Each other value stays (the tunnel can need the AWS values).
11. B4: the test clears PILOT_MCP_TUNNEL_COMMAND, as the tunnel tests do.
12. B5: replace the method field of a tool entry by a mark "control" (a bool), since each control call is a POST; a table test fails for a control entry that has an argument which is not a path value and no body function.
13. B6: the docs test also fails for a control tool in a table outside the section of the control tools, and it matches the heading of the section as a whole line.
14. Tests, table-driven; each point has a case that fails on the code of today:
    - TestControlRoutes_EachCallWithATokenHasAnAuditLine: with a good token, GET on a known path (405), POST on an unknown path (404) and POST on the exact path with no slash each write exactly one audit line; a known route still writes exactly one (not two).
    - A refused call with a path of 1 MB writes a line of at most 400 characters. 100 refused calls inside one second write at most 11 lines.
    - With the log level warn, a refused call still writes its line.
    - A body read that ends with a broken connection: 400 and bad_body; a body over the limit: 413.
    - A control token equal to the read token, and one with a space at its end: the routes are off with the reason; a client with the trimmed value gets 404.
    - The type api-token with an empty read token: the reason "no read token".
    - With the routes off and the type api-token: POST /api/v1/control/ping with the control token gets 404 and the body of point 8, and the tool gives the text of the absent routes.
    - The config host 0.0.0.0 with a control token: the command starts and calls 127.0.0.1. An address from --url with a remote plain host and a control token is still refused.
    - The tunnel process: a test tunnel command that prints its environment has neither token value.
    - The table test and the docs test of points 12 and 13.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ ./internal/config/ ./internal/mcpserver/ ./cmd/pilot/ -run 'ControlRoutes|GatewayControlToken|Validate|EnvVarReferences|MCPServer|McpCmd|McpTunnel'` passes; paste the output into the PR body.
- [ ] Remove the audit of the gate for a call that no handler audits -> TestControlRoutes_EachCallWithATokenHasAnAuditLine fails
- [ ] Log the full path of a refused call -> the case of the long path fails
- [ ] Pass the full environment to the tunnel command -> the case of the tunnel environment fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A new control route or tool. The retry and the approval decision (GH-7072, GH-7078). A change of the three conditions of the control routes. An audit store that is not the log. A limit of the rate for accepted calls. The write token of TASK-686.

## Refs

- Navigator TASK-683 in this repo
- GH-7052 (the control route base), GH-7054 (the control tools of pilot mcp)

---

## Out of Scope

- An auth system in the daemon: users, logins, OAuth, scopes for each token. The founder decided against it on 2026-12-10 (TASK-680).
- A stop of a run in progress. The daemon has no handle of a run.
- Control tools over HTTP `/mcp`. The founder: "not now, we need to investigate deep security and identity" (2026-12-14).
- A move of the existing POST routes under the control token.
- A retry of a ticket of a tracker that is not GitHub.
- A pause of admission that survives a restart.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Where the control token comes from | One token with scopes; a second static token in the config | A second static token (`auth.control_token`) | The scope type has no caller and the daemon has no token store; a second value is the smallest change that separates read from control |
| When the control routes exist | Always, refused at call time; only with each condition | Only with the type api-token, a control token and `run_as_user` | A path that does not exist cannot be opened by a later mistake in a check; the same rule as HTTP `/mcp` |
| Agent isolation | A warning without `run_as_user`; no routes without it | No routes without it | With the uid of the daemon an agent reads the config and could approve its own pull request |
| Owner of an operator pause | An owner from the request; one fixed owner | One fixed owner `operator` | A route can never end the pause of the usage limit, the billing key, the breaker or the upgrade |
| Audit | A new table; one structured log line | One log line with the component `gateway.control` | `pilot_daemon_log` reads it today; no schema change |
| Control token of `pilot mcp` | The config file; the environment only | The environment only | A control tool exists only when the operator sets the value on purpose for one client |
| Retry seam | A store write from the route; the label gesture of the re-arm sweeps | The label gesture | The generation rule stays in one place; a hand-written row is a known pitfall |
| Upgrade start seam | The channel given to the gateway; an interface with a synchronous answer | The interface | The caller must learn "busy" and "no new version"; the channel says neither |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/gateway/ ./internal/config/ ./internal/mcpserver/ ./cmd/pilot/ -run 'ControlRoutes|GatewayControlToken|ControlAdmission|MCPServer|McpCmd'
```

---

## Done

- [x] The legs K1, K2 and K3 are merged (the session read the security core of K1; no full review)
- [x] The legs K4, K5 and K6 are merged (no session review yet)
- [ ] A release holds them and the box runs it with a gateway token and a control token
- [ ] The box proof of route step 8 is recorded here

---

## Refs

- TASK-680 (MCP server for Pilot): phase 4 of its route is this task
- Research of 2026-12-13 (session report): the admission pause, the upgrade channel, the re-arm sweeps, the approval route, the auth types, the agent isolation, the tool table
- TASK-650 (secret exposure hardening): the isolation of the agent user

---

**Last Updated**: 2026-12-13

## Refs

- K1 → https://github.com/qf-studio/pilot/issues/7052
- K2 → https://github.com/qf-studio/pilot/issues/7053
- K3 → https://github.com/qf-studio/pilot/issues/7054
- K4 → https://github.com/qf-studio/pilot/issues/7059
- K5 → https://github.com/qf-studio/pilot/issues/7060
- K6 → https://github.com/qf-studio/pilot/issues/7061
- K7 → https://github.com/qf-studio/pilot/issues/7072
- K8 → https://github.com/qf-studio/pilot/issues/7078
- K9 → https://github.com/qf-studio/pilot/issues/7082
