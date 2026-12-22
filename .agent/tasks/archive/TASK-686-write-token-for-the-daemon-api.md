# TASK-686: A write token for the daemon API — the routes that change state need their own token, so the read token cannot approve, change the billing mode, or write a learning

**Status**: ✅ **COMPLETE 12-22 08:20Z, archived: released in v2.343.0; the write token is on the founder box and the answer 403 `write_token_required` is proved (12-15). The console part is console #630.** Before: ✅ **12-15 14:10Z: released in v2.343.0. The console session dispatched its part (console #630): off by default behind a minimum version of the box; with it on, the console makes a second secret for each organisation and its two POST clients try again with the write token on `write_token_required`. Fact for an operator, tested with real binaries: a daemon older than 2.343.0 ignores the key with a plain value, but FAILS to load its config when the value is `${NAME}` and NAME is unset (the env check of the loader); 2.343.0 loads it with the write token off. The founder box gets its write token with the token change of TASK-683.** Before: ✅ **12-15 12:02Z: the ticket is merged (#7083). On main and in no release yet. Open: the release and its version number for the console session; then the console part.** Before: 🚀 **12-14 23:09Z: one ticket dispatched (`pilot` + `no-decompose`): the write token of the daemon API ([#7083](https://github.com/qf-studio/pilot/issues/7083)); it runs after #7082 of TASK-683.** Before: 📝 **12-14 23:08Z: the plan and one leg text are written after a research of the code and a read of the console code by the console session. The founder asked for it ("Nav research it, finish it", 12-14).**
**Created**: 2026-12-14
**Assignee**: Pilot (leg), the session (plan, review), the console session (the console part)

---

## Context

**Problem**:
The daemon API has one bearer token for each daemon (`auth.token`, with `auth.type: api-token`). Four routes that CHANGE state need only that token:

| Route | What it changes | Caller |
|---|---|---|
| POST /api/v1/approvals/{requestId}/decision | Approves, rejects or sends back an approval request; an approve can merge a pull request | The console; a hand relay on a box |
| POST /api/v1/billing-mode | The billing mode of the daemon (it can switch to pay-by-token billing) | The `pilot` CLI |
| POST /api/v1/learnings | A learning of a project, which goes into the prompt of each later run | The console |
| POST /api/v1/chat/messages | A chat turn, which can start a task | The console |

Each holder of the read token (an MCP client with read tools, a dashboard, a metrics reader with the wrong token) can call them. The control routes of TASK-683 have their own token, but the old decision route stays open to the read token, so the control token does not guard approvals.

A read of the console code (2026-12-14, by the console session): the console sends ONE bearer for each organisation, the value of `auth.token`, on each call. It calls exactly three routes that are not GET: the decision, the learnings and the chat messages. It does not call the billing mode. It reaches a box over the private network, with plain HTTP.

**Goal**:
A new optional config key `auth.write_token`. When it is set, each route of the API that changes state accepts only that token and answers 403 to the read token. When it is unset or empty, each route works as today. So a box changes only after its console can send the new token.

**Not in this task**: a daemon with the auth type `claude-code` (the founder box today). There each loopback caller passes with no token, and a TCP socket on loopback cannot tell callers apart. With `run_as_user` the firewall keeps the agent user out. When the founder box moves to `api-token` for the control tools, it gets a write token too.

---

## Known Pitfalls & Patterns

- **PITFALL** (unwired-config-field-validated-but-dead): a config field with a Validate check can be wired to nothing. The leg proves the wiring through the real constructor that both start sites use (`Config.NewGatewayServer`), not only through a Validate test.
- **LEARNING** (slack-approval-click-not-received-relay-via-local-decision-api): an operator relays an approval through the decision route from loopback on a box. With a write token set, the relay needs the write token; the docs of the leg say so.

---

## Acceptance Criteria

- [ ] With no write token (the key is absent or its value is empty), each route answers as today for the read token.
- [ ] With a write token: the four routes accept the write token; the read token gets 403 with a body that names the cause; no token gets 401.
- [ ] With a write token, the GET routes still accept the read token, and they also accept the write token.
- [ ] The command of the CLI for the billing mode sends the write token when the config has one.
- [ ] A new route that is not GET cannot be added to the read group by mistake: a test fails for a route with a method that is not GET and no write gate.

---

## Route

### Phase 1: The engine
- [ ] 1. The daemon gets the config key `auth.write_token`; with it, each route that changes state needs it, and the CLI sends it (#7083, needs the review follow-ups of TASK-683)

### Phase 2: The console and the boxes (the console session)
- [ ] 2. The console makes a write token for each organisation, writes it into the config of the box and sends it on its three POST calls (the console, needs 1 and its release)
- [ ] 3. Each hosted box gets the config push and a restart (operator, needs 2)

### Phase 3: The founder box
- [ ] 4. The founder box moves to `api-token` with a read token, a write token and a control token (operator, with the token change of TASK-683)

### Side tracks
- [ ] The routes /api/v1/tasks, /api/v1/autopilot and /api/v1/budget are registered with no method filter; the leg checks if a method that is not GET changes state there

### Waits for you
- [ ] The founder box step (4) with the token change of TASK-683

---

## Implementation

### Phase 1: The engine
**Goal**: one gate for each state-changing route of the read group, inert until the key is set.

**Files**:
- `internal/gateway/auth.go`, `internal/config/config.go` - the key, the Validate rules, the wiring through NewGatewayServer
- `internal/gateway/server.go` - the gate on the routes
- `cmd/pilot/billing_mode.go` - the CLI sends the write token

---

## Legs

### LEG W1 — repo: qf-studio/pilot — title: feat(gateway): a write token for the daemon API — with auth.write_token set, each route that changes state accepts only that token and answers 403 to the read token; with no value nothing changes

probe: present qf-studio/pilot func[[:space:]]\(a[[:space:]]\*Authenticator\)[[:space:]]Middleware\(
probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Config\)[[:space:]]NewGatewayServer\(
probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleBillingMode\(
probe: absent  qf-studio/pilot func[[:space:]]TestWriteTokenGateCoversEachStateRout[e]

Depends on: #7082

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #7082 merged first: that issue changes the same functions of the config and of the gateway auth.

Navigator TASK-686. The daemon API (`internal/gateway/server.go`) puts its routes under /api/v1/ behind one middleware (Middleware of the Authenticator in `internal/gateway/auth.go`). With the auth type api-token, the middleware accepts the one bearer token of the config (the key token of the auth block). Four routes of that group change state: POST /api/v1/approvals/{requestId}/decision (`internal/gateway/approvals.go`), the POST of /api/v1/billing-mode (`internal/gateway/billing_mode.go`, one handler with a method switch), POST /api/v1/learnings (`internal/gateway/learnings.go`) and POST /api/v1/chat/messages (`internal/gateway/chat.go`, registered only with a chat API). Each holder of the read token can call them.

The control routes under /api/v1/control/ have their own token and their own gate (`internal/gateway/control.go`); they are not a part of this issue.

The hosted console sends the read token on each call today, and it reaches a box over a private network. So the new rule must be INERT until an operator sets the new key: a release of this issue must change nothing on a box that has no write token. The config loader expands `${NAME}` from the environment; on a hosted box a config with the new key can meet an environment file that does not have the value yet, so the key expands to an empty text. An EMPTY value must mean "not set".

The command of the CLI for the billing mode (`cmd/pilot/billing_mode.go`) sends the token of GatewayAuthConfig to the gateway of the config.

## Scope

1. `internal/gateway/auth.go`: the type AuthConfig gets the field WriteToken with the YAML key write_token.
2. `internal/config/config.go`, Validate: a write token (after a trim of spaces) with a type that is not api-token is an error; a write token equal to the token is an error; a write token equal to the control token is an error; a write token with a space at its start or its end is an error. Each error names the key and holds no token value. An empty value is valid and means "not set".
3. A method of the config in the style of GatewayControlToken returns the write token only when GatewayAuthConfig is not nil and the value is not empty after a trim; else an empty text. The function NewGatewayServer gives it to the server before the routes are registered. Check equality with the read token and with the control token in this method too, not only in Validate: when they are equal, return an empty text and write one Warn line (no token value).
4. `internal/gateway/server.go`: one wrapper for a route that changes state. With no write token of the server, it calls the handler (the behaviour of today). With a write token: the bearer of the request is compared with the write token in constant time; a match calls the handler; the read token, or each other value that the middleware accepted, gets status 403 with the JSON body {"error":"this route needs the write token","code":"write_token_required"}; no header gets the 401 of the middleware as today.
5. The middleware of the group accepts the read token AND the write token when a write token is set (constant time for each compare), so a caller with only the write token can also call each GET route.
6. Wrap the four routes of the Context. For the billing mode handler, the gate applies only to a method that is not GET (the GET of that route stays readable with the read token).
7. Check the routes /api/v1/tasks, /api/v1/autopilot and /api/v1/budget, which are registered with no method filter: when a method that is not GET changes state there, wrap that method too; when it changes nothing, say so in the pull request and add the method filter GET where that is safe for the callers that exist.
8. The loopback rule of the auth type claude-code does not change, and the write token has no effect there (Validate refuses the key with that type).
9. One Info line at the start of the daemon: "write token: on" or "write token: off".
10. `cmd/pilot/billing_mode.go`: the POST of the CLI sends the write token of the config when it is set, else the token as today. The GET keeps the read token.
11. `configs/pilot.example.yaml`: the key write_token as a comment below the key token, with two sentences: it guards the routes that change state; empty or absent means off. Write the sample with NO live `${...}` reference in the comment line (the env check of the loader reads comment lines too). `docs/content/features/approval-workflows.mdx`: the decision route needs the write token when the daemon has one. `.agent/system/FEATURE-MATRIX.md`: a new row "Write token" with the four routes, the 403 body and the rule of the empty value.
12. Tests, table-driven. Names begin with TestWriteToken:
    - Validate: each error case; an empty value and a value of spaces only are valid and mean off; no error text holds a token value.
    - Through NewGatewayServer (the real constructor): with no write token each of the four routes answers for the read token as today (compare the status with a server built before this change is active, or assert the status of today for a valid body).
    - With a write token: for each of the four routes: the write token passes the gate; the read token gets 403 with the code write_token_required; no header gets 401; the control token gets 403.
    - The GET of the billing mode with the read token: 200. A GET route (the status) with the write token: 200.
    - A config whose write token is "${NAME}" with NAME unset loads, and the routes work as today.
    - TestWriteTokenGateCoversEachStateRoute: a test walks each route that the server registers on the API group and fails for a route with a method that is not GET (or with no method filter and a handler that accepts POST) that is not wrapped by the gate. Use a list of the registered patterns that the registration code fills, so a new route cannot be forgotten.
    - The CLI: with a write token in the config the POST of the billing mode carries it; the GET carries the read token.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ ./internal/config/ ./cmd/pilot/ -run 'WriteToken|Validate|BillingMode|Approval|Learnings|Chat'` passes; paste the output into the PR body.
- [ ] Accept the read token on the decision route with a write token set -> its case fails
- [ ] Treat an empty value as "on" -> the case of the unset environment value fails
- [ ] Add a POST route to the API group with no gate -> TestWriteTokenGateCoversEachStateRoute fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The control routes and the control token. Scopes for a token, users, OAuth. A write rule for the auth type claude-code. A change of the body, of the caller name or of the answers of the four routes. The console. The MCP tools (no read tool calls these routes). The webhook routes.

## Refs

- Navigator TASK-686 in this repo
- Navigator TASK-683 (the control routes)

---

## Out of Scope

- An identity for each person (OAuth, users, scopes for a token): the later security and identity study.
- A write rule on a daemon with the auth type `claude-code`.
- The console change: the console session writes its own ticket after the release of the leg.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| How to close the gap | Leave it and document it; a console-only token for the decision route; token scopes; one write token for each state-changing route | One write token for each state-changing route | One key, one gate; the scope type has no wiring; the console has three POST calls that all move together |
| The default | The gate is on when the control routes are on; the gate is on only with its own key | Its own key | A release must not break a box; the console sets the key when it can send it |
| An empty value | An error; "not set" | "Not set" | A config push can arrive before the environment value on a hosted box |
| The read token on a write route | 401; 403 with a code | 403 with a code | The console must tell a wrong credential class from a dead box or a wrong token |
| The name | console_token; write_token | write_token | The CLI also sends it (billing mode); the name says what it guards |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/gateway/ ./internal/config/ ./cmd/pilot/ -run 'WriteToken|Validate|BillingMode'
```

---

## Done

- [ ] The leg W1 is merged and reviewed
- [ ] A release holds it; the console session has the version number
- [ ] The console sends the write token, and one hosted box is proved: the read token gets 403 on the decision route

---

## Refs

- Research of 2026-12-14 (session report): the callers of the decision route, the four state-changing routes, five design options
- The console session, 2026-12-14: the credential of the console, its three POST calls, the caller name, the network path, the size of the console change
- TASK-683 (MCP control tools): the review of the approval decision pull request raised the point

---

**Last Updated**: 2026-12-14

## Refs

- W1 → https://github.com/qf-studio/pilot/issues/7083
