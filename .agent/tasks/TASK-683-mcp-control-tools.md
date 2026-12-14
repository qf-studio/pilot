# TASK-683: MCP control tools — an operator's agent pauses admission, starts the upgrade, retries a ticket and decides an approval, with a separate control token and an audit line

**Status**: 🚀 **12-14 15:06Z: three tickets dispatched with the founder's go ("go dispatch it all"), labels `pilot` + `no-decompose`, one after the other: the control token and the control route base ([#7052](https://github.com/qf-studio/pilot/issues/7052)), the pause and resume of admission ([#7053](https://github.com/qf-studio/pilot/issues/7053), after #7052), the control tools of `pilot mcp` ([#7054](https://github.com/qf-studio/pilot/issues/7054), after #7053). TASK-680 #7049 (HTTP `/mcp`) merged before the dispatch, so #7052 has no wait. Held: K4, K5, K6 until #7054 merges (their checks name code of the first three); a research of the retry gesture runs before K6.** Before: 📝 **12-14 14:52Z: the founder gave the four design answers (section "Decided by the founder"). The leg texts K4 (upgrade start), K5 (approval decision) and K6 (ticket retry) are written; K1 to K3 pass the dry run; the probes of K4 to K6 name code that K1 and K3 add, so their dry run passes only after those merge (the check stops an early dispatch). Not dispatched: the go for the dispatch and the go for the token change on the box are open.** Before: 📝 **12-13 13:40Z: the plan is written after a research of the code. Three leg texts are ready (the control token and the control routes base, the pause and resume of admission, the control tools of `pilot mcp`). The leg texts of the upgrade start, the approval decision and the ticket retry wait for the founder's design answers (section "Waits for you"). Nothing is dispatched: the founder decided "plan now, dispatch later" on 12-13.**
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
- [ ] 1. The daemon gets a control token in its config, a control route group that exists only with that token and with `run_as_user`, and one audit line for each call (#7052)
- [ ] 2. A route pauses and a route resumes the admission of new tickets, with the fixed owner `operator` (#7053, needs 1)
- [ ] 3. `pilot mcp` gets control tools: a second token from the environment, tools that are not read-only, and the two tools for admission (#7054, needs 2)

### Phase 2: The other actions
- [ ] 4. A route and a tool start the self-upgrade; the answer says accepted, busy, or no new version (needs 1, and the upgrade state of TASK-680 #7035)
- [ ] 5. A control route and a tool decide an approval request; the caller name is fixed by the tool (needs 1, 3)
- [ ] 6. A route and a tool retry a ticket through the label gesture that the re-arm sweeps read; GitHub tickets only (needs 1, 3)

### Phase 3: Proof
- [ ] 7. The founder box gets a gateway token and a control token (operator, needs 1)
- [ ] 8. The box proof: each action from a laptop session, the audit lines, and the refusal for the agent user (operator and session, needs 2 to 7)

### Side tracks
- [ ] The existing POST routes (billing mode, approval decision, learnings) stay open to loopback callers on a daemon with the type `claude-code`; a separate decision can move them later

### Waits for you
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
2. `cmd/pilot/main.go`, the polling mode: an implementation of the interface beside the self-upgrade goroutine. It reads GetLatestInfo: no answer of the version check yet, or no new version, gives no_update. A state of the upgrade that is not idle (read the state holder that the status source uses) gives busy. Else it sends to upgradeRequestCh with no block: a full channel gives busy, a sent value gives accepted. The gateway mode sets no source.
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

### LEG K6 — repo: qf-studio/pilot — title: feat(gateway): a control route and a tool retry a GitHub ticket — the daemon applies the label gesture that its re-arm sweeps read and writes no execution row

probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]terminalCompletionChecker\)[[:space:]]tryRearmStalled\(
probe: present qf-studio/pilot func[[:space:]]latestRearmEvent\(events
probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Config\)[[:space:]]GatewayControlToken\(
probe: absent  qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleControlTaskRetr[y]\(

Depends on: #{{K5}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{K5}} merged first (it changes the same tool list and the same docs table).

Navigator TASK-683. The daemon has no retry command. A ticket whose last execution row is failed, needs_human, stalled or canceled runs again only after a gesture on its GitHub issue. The poller has one probe for each state: tryRearmCanceled (`cmd/pilot/rearm_canceled.go`), tryRearmStalled (`cmd/pilot/rearm_stalled.go`), tryRearmNeedsHuman (`cmd/pilot/rearm_needs_human.go`) and tryRearmSuperseded (`cmd/pilot/rearm_superseded.go`). Read each doc comment before you write code. The common rule: the issue is open, it has the trigger label, the hold label of the state is gone, and the issue has a labeled or reopened event that is newer than the end time of the row (latestRearmEvent). The probe then calls a store method (Reclassify...ForRearm), and the ordinary retry path gives the next generation of the execution claim.

A retry must NOT write an execution row or a claim by hand. Two notes of this repository say why: `.agent/knowledge/memories/pitfalls/pilot-stalled-status-is-retry-not-cancel.md` and `.agent/knowledge/memories/pitfalls/hard-cap-rearm-in-memory-gate.md`. Read both.

The founder decided on 2026-12-14: the retry of this issue applies the gesture on the GitHub issue and lets the probes do the rest. It covers GitHub tickets only. Its answer says that the gesture is applied, not that the ticket is queued: the probe runs at the next poll.

The label names are constants in `internal/adapters/github/types.go` (LabelPilot, LabelFailed, LabelBlocked, LabelRetryReady and others); the label for a hold of a person is pilot-needs-human. The trigger label of a project comes from its config.

## Scope

1. A new function in cmd/pilot (a new file) that applies the retry gesture for one task id of one project. Its steps:
   - Read the last execution row of the task (the store methods that the probes use). A row that is running or queued gives the result "in progress". A row that is completed gives "already done". No row gives "unknown task". A status that is not failed, needs_human, stalled or canceled gives "not retriable" with the status.
   - Read the issue. A closed issue gives "issue closed". A pull request that is open for the task gives "open pull request" with its number.
   - Remove each hold label that the issue has and that the probe of that status needs gone (derive the list from the probes and from the skip reasons of the poller in `cmd/pilot/handlers.go`; write the list as one table in the code with a comment for each entry).
   - Remove the trigger label when it is on the issue and add it again, so the issue gets a labeled event that is newer than the row. When the status is stalled, the label pilot-retry-ready is NOT necessary: the fresh event of the trigger label is evidence for tryRearmStalled.
   - Return the list of the label changes that it made.
   A ticket whose retry budget is used up (the labels of the family pilot-retry-exhausted or pilot-failed-retry-exhausted) gives "retry budget used up" and NO label change; the tool does not lift a hard cap.
2. Prove the gesture against the REAL probes: for each of the four states, a test builds the row, applies the gesture to a fake GitHub client that records label changes and returns the events that those changes make, and then calls the real probe function; the probe must answer that the task is re-armed. If a state cannot pass its probe by a label gesture, do not invent a store write: return "not retriable" for that state, and say so in the pull request.
3. `internal/gateway`: a new interface with one method (task id, project path) that returns the result word and the label changes, a field of the server and a setter. The start code of the polling mode sets it; the gateway mode sets it when it has a GitHub client and a store, else not.
4. One route in the control group: POST /api/v1/control/tasks/{taskId}/retry, the handler handleControlTaskRetry, with the optional body field project (the project path, needed when the daemon serves more than one project and the task id alone is not unique; the same rule as the route /api/v1/tasks/{taskId}). A task id that does not begin with "GH-" gives status 400 with the text "retry covers GitHub tickets only".
5. Answers as JSON with the fields result and changes: "gesture applied" gives 202; "in progress", "already done", "issue closed", "open pull request", "not retriable" and "retry budget used up" give 409; "unknown task" gives 404; no source gives 501; an error of GitHub gives 502 with a short text and no token.
6. The call writes the audit line of the group with the action task_retry, the target (the task id) and the outcome (the result word).
7. `internal/mcpserver`: one control tool with the name pilot_task_retry, with the arguments task_id (needed) and project (optional). The task id goes into the path with url.PathEscape; an empty value or a value with a slash gives "invalid id" and no HTTP call. The marks: read-only false, destructive false, idempotent false. The description says: for a GitHub ticket whose last run failed, was held for a person, stalled or was canceled; it changes labels on the issue so that the daemon starts the ticket again at its next poll; the answer says what it changed; read the result later with pilot_task.
8. `docs/content/features/mcp-server.mdx`: a row for the tool in the table of the control tools. `.agent/system/FEATURE-MATRIX.md`: the row of the control routes names the route and the rule that the retry writes no row.
9. Tests, table-driven:
   - The tests of point 2, names begin with TestRetryGesture.
   - Each refusal of point 1 makes no label change (the fake client records none).
   - Package internal/gateway, names begin with TestControlTaskRetry: each result word gives its status; a task id without "GH-" gives 400; no source gives 501; an error of the source gives 502 and the answer holds no token; the audit line has the task id and the result.
   - Package internal/mcpserver, names begin with TestMCPServerControl: the tool exists only with a control token; a good call sends POST with the project in the body only when it is given; a task id with a slash gives "invalid id" and no call.
   - A test reads the new file of point 1 and fails when it calls a store method whose name begins with Reclassify, Claim, Update or Set (the gesture writes no row).

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ ./internal/gateway/ ./internal/mcpserver/ -run 'RetryGesture|ControlTaskRetry|MCPServer|Rearm'` passes; paste the output into the PR body.
- [ ] Do not add the trigger label again after its removal -> a case of point 2 fails
- [ ] Change labels for a ticket with a used-up retry budget -> the case of the refusal fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A retry of a ticket of a tracker that is not GitHub. A write of an execution row or of a claim. A lift of a retry hard cap. A reopen of a closed issue. A change of a re-arm probe or of the poller. A retry of a superseded row. A retry of many tickets in one call.

## Refs

- Navigator TASK-683 in this repo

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

- [ ] The legs K1, K2 and K3 are merged and reviewed
- [ ] The legs K4, K5 and K6 are merged and reviewed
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
