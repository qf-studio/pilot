# TASK-683: MCP control tools — an operator's agent pauses admission, starts the upgrade, retries a ticket and decides an approval, with a separate control token and an audit line

**Status**: 📝 **12-13 14:50Z: the plan is written after a research of the code. Three leg texts are ready (the control token and the control routes base, the pause and resume of admission, the control tools of `pilot mcp`). The leg texts of the upgrade start, the approval decision and the ticket retry wait for the founder's design answers (section "Waits for you"). Nothing is dispatched: the founder decided "plan now, dispatch later" on 12-13.**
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
- [ ] 1. The daemon gets a control token in its config, a control route group that exists only with that token and with `run_as_user`, and one audit line for each call
- [ ] 2. A route pauses and a route resumes the admission of new tickets, with the fixed owner `operator` (needs 1)
- [ ] 3. `pilot mcp` gets control tools: a second token from the environment, tools that are not read-only, and the two tools for admission (needs 2)

### Phase 2: The other actions (leg texts after the founder's answers)
- [ ] 4. A route and a tool start the self-upgrade; the answer says accepted, busy, or no new version (needs 1, and the upgrade state of TASK-680 #7035)
- [ ] 5. A control route and a tool decide an approval request; the caller name is fixed by the tool (needs 1, 3)
- [ ] 6. A route and a tool retry a ticket through the label gesture that the re-arm sweeps read; GitHub tickets only (needs 1, 3)

### Phase 3: Proof
- [ ] 7. The founder box gets a gateway token and a control token (operator, needs 1)
- [ ] 8. The box proof: each action from a laptop session, the audit lines, and the refusal for the agent user (operator and session, needs 2 to 7)

### Side tracks
- [ ] The existing POST routes (billing mode, approval decision, learnings) stay open to loopback callers on a daemon with the type `claude-code`; a separate decision can move them later

### Waits for you
- [ ] The control routes exist only with `auth.type: api-token`, a control token and `run_as_user`. The founder box then needs a gateway token: each API caller of the box (the board script, the relay of an approval, `pilot mcp` through the tunnel) must send it. Recommended: yes.
- [ ] The approval tool can approve, reject and ask for changes; an approve can lead to a merge. Recommended: all three, because the route is behind the control token and each call has an audit line. The alternative: reject and ask for changes only.
- [ ] The retry covers GitHub tickets in the states failed, needs_human, stalled and canceled; it applies the label gesture and reports "gesture applied", not "queued". Recommended: yes.
- [ ] HTTP `/mcp` (TASK-680) never serves a control tool; control tools are in the stdio command only. Recommended: yes.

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

Three tickets, in order: K1, then K2, then K3.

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

## Out of Scope

- An auth system in the daemon: users, logins, OAuth, scopes for each token. The founder decided against it on 2026-12-10 (TASK-680).
- A stop of a run in progress. The daemon has no handle of a run.
- Control tools over HTTP `/mcp`.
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
- [ ] The leg texts of the upgrade start, the approval decision and the retry are written after the founder's answers, then merged and reviewed
- [ ] A release holds them and the box runs it with a gateway token and a control token
- [ ] The box proof of route step 8 is recorded here

---

## Refs

- TASK-680 (MCP server for Pilot): phase 4 of its route is this task
- Research of 2026-12-13 (session report): the admission pause, the upgrade channel, the re-arm sweeps, the approval route, the auth types, the agent isolation, the tool table
- TASK-650 (secret exposure hardening): the isolation of the agent user

---

**Last Updated**: 2026-12-13
