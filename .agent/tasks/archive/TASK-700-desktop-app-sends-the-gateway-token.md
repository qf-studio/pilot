# TASK-700: The desktop app sends the token of the daemon — and says that it has no access in place of default values

**Status**: ✅ **COMPLETE, archived 12-26 15:12Z: released in v2.348.1 (12-26 15:05Z); the founder box runs it since 15:09Z. The app of the release was run against a stub that needs a token: it sends the token on both routes, also with the host 0.0.0.0 (to 127.0.0.1), none on /health, and the token is not in its log. Not seen: the texts of the panel in the window (the tool could not read the window that day); the tests cover them.** Before: ✅ **12-26 11:15Z: #7273 is merged ([PR 7278](https://github.com/qf-studio/pilot/pull/7278), 12-25 22:39Z) and reviewed; its mutation makes a test fail. All code is on main; open: the release of 12-26 and a look at its desktop app with a stub that needs a token.** KNOWN LIMIT: with a gateway.host that is a network address of this machine (10.0.0.5) and HTTP_PROXY with no NO_PROXY, the token still goes to the proxy. Before: 🚀 **12-25 21:04Z: #7266 is merged ([PR 7269](https://github.com/qf-studio/pilot/pull/7269), 20:51Z) and reviewed, no fault in the change. The review found the same fault in older code: `pilot billing-mode` and `pilot status` can send the token to an HTTP proxy when the host is 0.0.0.0; dispatched with the founder's word as [pilot#7273](https://github.com/qf-studio/pilot/issues/7273).** Before: 🚀 **12-25 20:09Z: #7260 is merged ([PR 7264](https://github.com/qf-studio/pilot/pull/7264), 19:10Z) and reviewed; its tests and the type check pass on macOS, and each mutation makes a test fail. One follow-up is dispatched: [pilot#7266](https://github.com/qf-studio/pilot/issues/7266) (the texts name the right command and keys, and the host 0.0.0.0 becomes 127.0.0.1).** Before: 🚀 **12-25 18:33Z: dispatched with the founder's word as [pilot#7260](https://github.com/qf-studio/pilot/issues/7260) (`pilot` + `no-decompose`), after a test of the desktop app of v2.348.0.**
**Created**: 2026-12-25
**Assignee**: Pilot

---

## Context

**Problem**:
On 12-25 the desktop app of v2.348.0 was started on macOS with a separate home folder, a copy of old data and a stub for the daemon. It works: metrics, queue, history, logs and git graph show data. One fault: the app sends no token. When the daemon needs one (`auth.type: api-token`), the app shows "daemon running" and, in the autopilot panel, default values (dev, disabled, 0 pull requests). A user can believe that autopilot is off.

**Goal**:
The app shows the true state of autopilot when the config holds the token. When it has no access, it says so and shows no invented values.

---

## Known Pitfalls & Patterns

- **PITFALL** (95%, unwired-config-field-validated-but-dead): `cfg.Auth` once had a check and a default and no reader. The test here starts from a config file and ends at the header of the request.

---

## Acceptance Criteria

- [ ] With a token in the config the autopilot panel shows the values of the daemon.
- [ ] With no token or a refused one the panel says that it has no access, and shows no values.
- [ ] A config that cannot be read is named in the panel.

---

## Route

### Phase 1: The repair
- [x] 1. The desktop app sends the token of the config and says when it has no access. (#7260)

- [x] 3. The texts of the panel name the right command and keys. (#7266, needs 1)

- [x] 4. The commands billing-mode and status do not send the token to a proxy. (#7273)

### Phase 2: After the release
- [x] 2. A look at the app of the release with a stub that needs a token. (operator, needs 1, 3)

### Waits for you
- [x] The go for the ticket.

---

## Out of Scope

- A view of a daemon on a different computer: the queue and the metrics come from the local database.
- The signature of the macOS app and the Windows installer (`makensis not found` in the release log).

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| What the panel shows with no access | the old numbers of the local database; a text | a text | The numbers have no environment and no release state, so the panel fills them with default values |

---

## Verify

The commands are in the Acceptance section of the leg.

---

## Done

- [x] The ticket is merged and reviewed, and a release holds it.

---

## Legs

### LEG D1 — repo: qf-studio/pilot — title: fix(desktop): the app sends the gateway token of the config, and the autopilot panel says "no access" in place of default values

probe: present qf-studio/pilot func[[:space:]]\(a[[:space:]]\*App\)[[:space:]]fetchAutopilotFromDaemon\(
probe: absent  qf-studio/pilot func[[:space:]]\(a[[:space:]]\*App\)[[:space:]]loadGateway\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. Navigator TASK-700.

The desktop app (`desktop/app.go`) asks the daemon for /api/v1/status and /api/v1/autopilot with no Authorization header. With `auth.type: api-token` in the config the daemon answers 401. GetAutopilotStatus then falls back to a row of the local database or to an empty value, and `desktop/frontend/src/components/AutopilotPanel.tsx` fills it with default values: dev, none, disabled, 0. The header still shows "daemon running", because /health needs no token.

A second path to the same picture: config.Load gives an error when the config names an environment variable that is not set, for example ${PILOT_GATEWAY_TOKEN}. An app that starts from the Finder has no variables of the shell. startup then uses http://127.0.0.1:9090 with no message.

## Scope

1. A new method loadGateway in `desktop/app.go`, called by startup, reads the config one time and sets gatewayURL as today, and two new unexported fields: the token (Auth.Token without spaces around it, only when Auth.Type is api-token) and a flag that the config could not be read. A config file that does not exist is no error, as today. startup calls it also when the database cannot be opened; today it returns before the config is read.
2. Each request of the app to the daemon under /api/v1/ sends "Authorization: Bearer TOKEN" when the token is not empty. /health gets no header. Use one helper for both routes. The token is never logged, is in no error text and in no value that a bound method returns.
3. AutopilotStatus in `desktop/types.go` gets a field Error (json "error", left out when empty). GetAutopilotStatus sets it, with no other value and an empty list of pull requests, and does not read the database, in these cases:
   - the daemon answers 401 or 403 and the app has no token: "no access: the daemon needs a token (auth.token in the config)". When the config could not be read, the text of the next point goes first.
   - the daemon answers 401 or 403 to a token: "no access: the daemon refused the token of the config".
   - the config could not be read, and the daemon gives no valid answer: "the config could not be read; run pilot doctor in a terminal to see the cause (an app that starts from the Finder does not see the variables of the shell)". The app cannot know the cause, and it does not show the error of config.Load, because that can quote a value of the file. The numbers of the local database stay out of this panel here too: with no config the app can ask the wrong address.
   In each other case the behaviour stays: a valid answer is shown, and with no daemon the local database is the fallback.
4. In the frontend: the field error in `desktop/frontend/src/types.ts`; the panel shows its text (it can wrap) and none of the rows when it is not empty. The bindings below desktop/frontend/wailsjs are generated and not in git: do not add them.
5. In `docs/content/deployment/desktop-app.mdx`: one sentence that the app sends the token of the config, and one that an app started from the Finder does not see the variables of the shell. Correct the path of the database there: it is ~/.pilot/data/pilot.db.

## Tests

In `desktop/app_test.go`, with HOME set to a temporary folder that holds a config file, and a server from httptest as the daemon (its host and port in the config). Use the fake tokens of `internal/testutil/tokens.go`. Start at loadGateway, not at the fields.

- api-token with a token: the server sees the right header on both routes under /api/v1/ and none on /health; the answer is in the status, and Error is empty.
- The default auth type with a token in the config: no header.
- 401 with no token, 401 with a token, 403 with a token: the text of point 3, no value, also when the local database has a row of autopilot metrics.
- A config that names a variable that is not set: its text when no daemon answers, and the text holds neither the name of a value nor a token.
- No daemon and a good config: the fallback to the database as today.
- No text of a status holds the token.

## Acceptance

- [ ] `go build ./desktop/` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./desktop/` passes; paste the output into the PR body.
- [ ] Send no header -> the test with the token fails
- [ ] Read the database after a 401 -> the test with a row of metrics fails
- [ ] Send the header for each auth type -> the test with the default type fails
- [ ] Do not re-run make build, make test or make lint as evidence.
- [ ] CI builds neither the desktop package nor its frontend. Run the type check of the frontend (npm ci, then npx tsc --noEmit, in desktop/frontend) and say the result in the PR body.

## Out of scope

The browser mode of the same frontend (`desktop/frontend/src/apijs.ts`). A look at a daemon on a different computer. A field in the app to type a token. A new read of the config while the app runs. The desktop package in CI.

### LEG D2 — repo: qf-studio/pilot — title: fix(desktop): the texts of the autopilot panel name the right command and keys, and a bind-all host becomes 127.0.0.1

probe: present qf-studio/pilot func[[:space:]]mcpConfigGatewayURL\(
probe: present qf-studio/pilot autopilotErrConfig[[:space:]]+=
probe: absent  qf-studio/pilot func[[:space:]]\(.*Config\)[[:space:]]GatewayURL\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It follows #7260 (PR 7264), which is in no release yet. The review after the merge found:

- The text for a config that cannot be read names pilot doctor. That command drops the load error and checks the default config, so it shows nothing. pilot config validate shows the error (`cmd/pilot/config_cmd.go`).
- The app reads the config only at its start, and no text says so.
- A config that has auth.token and a different auth.type gets the text "the daemon needs a token (auth.token in the config)", although the key is there.
- With gateway.host 0.0.0.0 the app asks http://0.0.0.0. When HTTP_PROXY is set, the Go client sends this request, now with the token, to the proxy, because only localhost and loopback addresses are left out. mcpConfigGatewayURL in `cmd/pilot/mcp.go` maps such a host to 127.0.0.1.

## Scope

1. The three texts in `desktop/app.go`:
   - "no access: the daemon needs a token (auth.type: api-token and auth.token in the config); start the app again after a change"
   - "no access: the daemon refused the token of the config; start the app again after a change"
   - "the config could not be read; run pilot config validate in a terminal to see the cause, and start the app again after a change (an app that starts from the Finder does not see the variables of the shell)"
2. Move the body of mcpConfigGatewayURL to a method GatewayURL of Config in `internal/config/config.go`, with the default address http://127.0.0.1:9090 when Gateway is nil. `cmd/pilot/mcp.go` and loadGateway in `desktop/app.go` both use it. The result for each present input of pilot mcp stays.
3. In `docs/content/deployment/desktop-app.mdx` one sentence: start the app again after a change of the config.

## Tests

- In `desktop/app_test.go`: the present tests with the new texts; the hosts 0.0.0.0, :: and an empty host give an address with 127.0.0.1; an IPv6 host such as ::1 gives an address with brackets.
- In a test file of `internal/config`: a table for GatewayURL with the hosts above, a normal host and a nil Gateway. The present tests of mcpConfigGatewayURL keep their cases.

## Acceptance

- [ ] `go build ./cmd/pilot ./desktop/` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./desktop/ ./internal/config/` passes; paste the output into the PR body.
- [ ] `go test -count=1 ./cmd/pilot/ -run 'Mcp|MCP'` passes; paste the output into the PR body.
- [ ] Build the address in loadGateway from host and port with no mapping -> the test with 0.0.0.0 fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A new read of the config while the app runs. The output of pilot doctor for a config that cannot be read. Spaces around auth.token, which the daemon does not remove. A proxy for a host that is not local.

### LEG D3 — repo: qf-studio/pilot — title: fix(cli): pilot billing-mode and pilot status call the gateway at 127.0.0.1 when its host is a bind-all address — the token does not go to an HTTP proxy

probe: present qf-studio/pilot func[[:space:]]gatewayBaseURL\(
probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Config\)[[:space:]]GatewayURL\(
probe: absent  qf-studio/pilot func[[:space:]]TestCallBillingMode_BindAllHost\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. The review of #7266 (PR 7269) found it; the fault is older than that change.

gatewayBaseURL in `cmd/pilot/billing_mode.go` builds the address from gateway.host as it is. callBillingMode sends the read token or the write token to it, and pilot status sends the read token (fetchStatusBody in `cmd/pilot/commands.go`). With gateway.host 0.0.0.0 and HTTP_PROXY set, the Go client sends the request with the token to the proxy, because it leaves out only localhost and loopback addresses. An IPv6 host such as ::1 gives an address that is not valid. Config.GatewayURL in `internal/config/config.go` has the right mapping since #7266.

## Scope

1. The two requests use Config.GatewayURL: callBillingMode, and fetchStatusBody in pilot status.
2. The line "Gateway:" of pilot status prints the address of the request too. The key "gateway" of its JSON output stays the address of the config: a script can read it.
3. gatewayBaseURL goes when nothing uses it. Its test use in `cmd/pilot/mcp_test.go` takes Config.GatewayURL.
4. The start banner, the first line of the dashboard log and the interactive menu only print the address of the daemon. They stay.

## Tests

In `cmd/pilot/billing_mode_test.go`, TestCallBillingMode_BindAllHost: a server from httptest on 127.0.0.1, a config with the host 0.0.0.0 and the port of that server, type api-token with a read and a write token from `internal/testutil/tokens.go`: the GET arrives with the read token and the POST with the write token at an address whose host is 127.0.0.1 (the Host header of the request). The same for the request of pilot status.

## Acceptance

- [ ] `go build ./cmd/pilot` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ -run 'BillingMode|Status|Mcp|MCP'` passes; paste the output into the PR body.
- [ ] Build the address in callBillingMode from the host of the config -> the test with the host 0.0.0.0 fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A daemon on a different computer behind a proxy. The texts of the banner, the dashboard log and the interactive menu.

## Refs

- Test of 12-25 with v2.348.0 (this document, Context).

---

**Last Updated**: 2026-12-25

## Refs

- D1 → https://github.com/qf-studio/pilot/issues/7260
- D2 → https://github.com/qf-studio/pilot/issues/7266
- D3 → https://github.com/qf-studio/pilot/issues/7273
