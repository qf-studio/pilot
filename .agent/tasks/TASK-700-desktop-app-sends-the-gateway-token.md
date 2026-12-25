# TASK-700: The desktop app sends the token of the daemon — and says that it has no access in place of default values

**Status**: 🚀 **12-25 18:33Z: dispatched with the founder's word as [pilot#7260](https://github.com/qf-studio/pilot/issues/7260) (`pilot` + `no-decompose`), after a test of the desktop app of v2.348.0.**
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
- [ ] 1. The desktop app sends the token of the config and says when it has no access. (#7260)

### Phase 2: After the release
- [ ] 2. A look at the app of the release with a stub that needs a token. (operator, needs 1)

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

- [ ] The ticket is merged and reviewed, and a release holds it.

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

## Refs

- Test of 12-25 with v2.348.0 (this document, Context).

---

**Last Updated**: 2026-12-25

## Refs

- D1 → https://github.com/qf-studio/pilot/issues/7260
