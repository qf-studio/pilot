# TASK-682: A web chat conversation keeps its context over a daemon restart — the session of each conversation is stored, and the console gets a signal when a context is new

**Status**: ✅ **COMPLETE 12-22 08:20Z, archived: released in v2.339.0. The proof on a box with web chat belongs to the console session.** Before: ✅ **12-12 15:24Z: released in v2.339.0 (12-12 15:18Z); the founder box runs it and has the table `chat_sessions` after the migration. The release also holds a follow-up of the daemon's own post-merge review of PR 7020 (#7021, PR 7023, six minor points: a race in SetActiveProject while the lock is released for the store read; a failed read no longer clears the row; the drafting turn reads no row). The session review of PR 7020 did not find these points. Open: the box proof needs a box with the web chat on; the founder box has none, so the console session runs it on the canary or a hosted box.** Before: ✅ **12-12 14:01Z: both tickets are merged and reviewed, no defect: the honest reset (#7013, PR 7018) and the stored session (#7014, PR 7020, merged 13:58Z). Open: the release that holds them (the train of 12-12 15:00Z), the box proof with the console session (a conversation, a restart, a follow-up question), the two points that are not verified.** Before: 🚀 **12-12 13:20Z: the first ticket is merged and reviewed, no defect (#7013, PR 7018, merged 13:18Z): a lost chat session runs again with the full chat prompt, and the context event has `sessionReset`. The run gave the same rule to the Qwen backend. The second ticket (#7014, the stored session) is next.** Before: 🚀 **12-12 12:36Z: two tickets dispatched with the founder's go of 12-12 (`pilot` + `no-decompose`): a lost chat session runs again with the full chat prompt and the context event gets `sessionReset` ([#7013](https://github.com/qf-studio/pilot/issues/7013)); the session of each web conversation is stored in SQLite ([#7014](https://github.com/qf-studio/pilot/issues/7014), after the first).** Before: 📝 12-12: plan written on the founder's request of 12-11.
**Created**: 2026-12-12
**Assignee**: Navigator session (research, plan), then Pilot

---

## Context

**Problem**: a conversation of the web chat (Ask Pilot) loses its context when the daemon restarts. The context of a conversation is one Claude session id, and the daemon holds it only in process memory. After a restart, a follow-up question in the same conversation starts a fresh session with no earlier turn. The console gets a normal answer; no error and no event tells the person that the context is gone. The self-upgrade of the daemon replaces the process, so each release cuts each open conversation, about one time a day.

The research found a second defect behind the first. When a resumed session is not found, the Claude Code backend tries again with no resume and with the bare text of the person, without the chat persona prompt. The chat code has a correct retry (with the persona prompt and a reset mark), but the backend retry runs first, so the correct retry never runs.

**Goal**: a follow-up question after a daemon restart has the earlier turns as context. When a context is new although the conversation had one, the turn runs with the full chat prompt, and the console gets one field that says so. The change is for the web chat only.

**Facts from the research (2026-12-12, origin/main)**:

- The map chatSessions (context id to session id) and the map activeProject (context id to project path) are fields of the Handler in `internal/comms/handler.go`. Both are in memory only.
- handleChatTurn in `internal/comms/chat_turn_handler.go` reads the session id as the resume value, runs the turn, and stores the session id of the result. Only a message of the platform web reaches it; Telegram and Slack do not use chatSessions.
- ExecuteChatTurn in `internal/executor/chat_turn.go`: with a resume value the prompt is the text of the person only; with none it is the full chat prompt (buildChatPromptWithLearnings). After an error "session not found" (isSessionNotFound) it runs again with no resume and sets SessionReset in the result.
- The Claude Code backend (`internal/executor/backend_claudecode.go`, the block with the comment GH-2377) catches the same error first: it clears the resume value of the options and calls Execute again with the SAME prompt. The chat retry thus never runs on this backend, SessionReset stays false, and the fresh session gets no persona prompt. The doc `.agent/system/side-chat-navigator.md` states that SessionReset never fires there.
- No code reads SessionReset outside the executor. The handler ignores it.
- SetActiveProject in `internal/comms/handler.go` deletes the chat session when activeProject has no entry for the context or holds a different path. The console sends its project with each message. After a restart activeProject is empty, so the first message would delete a stored session.
- The chat runs in the project checkout (the working directory is the project path), as the daemon user or as the agent user of `run_as_user`. Claude Code keeps the transcript below the home of that user, keyed by the working directory. No Pilot code deletes transcripts.
- The Handler holds the store (the concrete type of `internal/memory/store.go`). The store has an idiom for a small key table: a CREATE TABLE IF NOT EXISTS statement in the list of the function migrate, and Get, Set (an upsert) and Clear methods (example: the table repick_backoff with SetRepickBackoff).
- The table chat_turns holds tokens and cost of each turn, not the session id.
- The web messenger (`internal/adapters/web/messenger.go`) sends one event of the type context for each turn that ran the backend, with three counts as pointer fields with omitempty. The interface ContextSender and the type ContextCounts are in `internal/comms/types.go`.
- The event list of a conversation is in memory too (500 events, 1 hour). This task does not change it; the console stores what it shows.

**Not verified (the box proof of the route answers them)**:

- How long Claude Code keeps a transcript on a box, and whether a resume finds it after the self-upgrade of the daemon.
- Whether the chat of a hosted box runs as the agent user, and that a session of that user resumes after a restart.

---

## Known Pitfalls & Patterns

- **PITFALL** (95%, go-time-cutoff-vs-sqlite-current-timestamp-timezone): a cutoff from the Go clock compared with a SQLite CURRENT_TIMESTAMP column compares local time text with UTC text. → The new table gets its time from Go in UTC (RFC 3339), and the prune compares in the same form (leg S2).
- **PITFALL** (95%, base-presence-gate-false-positives-hold-then-silent-needs-human): each backticked token of the shape `x/y.ext` in a ticket text must be a file on main. → The leg texts put only existing files in backticks.
- **PITFALL** (research of 12-12): SetActiveProject deletes the session when the memory map has no entry. → Leg S2 compares with the stored project path before it deletes.
- **PITFALL** (research of 12-12): the backend retry of a lost session sends no persona prompt. → Leg S1 turns the backend retry off for chat turns, so the chat retry with the full prompt runs.
- **PATTERN** (research of 12-12): a small key table of the store: one statement in migrate, Get, Set as an upsert, Clear. → Leg S2 follows it.

---

## Acceptance Criteria

- [ ] After a daemon restart, a follow-up question in a conversation resumes the stored session, when the project of the conversation is the same.
- [ ] A resumed session that Claude Code does not find gives one new turn with the full chat prompt, and the result has the reset mark.
- [ ] The event of the type context of that turn has `sessionReset` with the value true. A normal turn has no such key.
- [ ] The first message after a restart, with the same project as before, does not delete the stored session.
- [ ] A change of the project of a conversation deletes its session in memory and in the store.
- [ ] Rows that are older than 30 days leave the table.
- [ ] Telegram and Slack behave as before.

---

## Route

### Phase 1: An honest reset
- [x] 1. A chat turn whose session is lost runs again with the full chat prompt, and the console gets the field `sessionReset` on the context event (#7013)

### Phase 2: The stored session
- [x] 2. The session id and the project of each web conversation are stored in SQLite and used again after a restart (#7014, needs 1)

### Phase 3: Proof
- [ ] 3. Box proof: a conversation, a daemon restart by the next self-upgrade, a follow-up question that uses the earlier turn; the log shows a resume and no reset (operator and session, with the console session, needs 2)

### Side tracks
- [ ] The console shows a short note when a context event has `sessionReset` (the console session; its repository)
- [ ] The console stores the events that it shows, because the event list of the daemon is in memory (the console session)

### Waits for you
- (nothing)

---

## Legs

Two tickets. Both change `internal/comms/chat_turn_handler.go`, and the stored session needs the honest reset first, so they run one after the other.

### LEG S1 — repo: qf-studio/pilot — title: fix(chat): a chat turn whose resumed session is lost runs again with the full chat prompt — and the context event tells the console with the field sessionReset

probe: present qf-studio/pilot func[[:space:]]isSessionNotFound\(err
probe: present qf-studio/pilot SessionReset[[:space:]]+bool
probe: present qf-studio/pilot type[[:space:]]ContextCounts[[:space:]]struct
probe: absent  qf-studio/pilot NoResumeFallbac[k][[:space:]]+bool

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-682. A web chat conversation keeps its context as a Claude session id. A follow-up turn passes that id as the resume value. ExecuteChatTurn in `internal/executor/chat_turn.go` builds the prompt in its inner function run: with a resume value the prompt is the text of the person only; with none it is the full chat prompt from buildChatPromptWithLearnings. When the run fails with "session not found" (the function isSessionNotFound), ExecuteChatTurn runs again with no resume, so the full chat prompt goes out, and it sets SessionReset in the result.

The defect: this path never runs on the Claude Code backend. The method Execute in `internal/executor/backend_claudecode.go` has its own fallback (the block with the comment GH-2377): on the error type ErrorTypeSessionNotFound it clears the resume value of the options and calls Execute again with the SAME prompt. For a chat turn that prompt is the bare text of the person. The fresh session thus has no chat persona and no learnings, the result has SessionReset false, and nobody knows that the context is gone. The fallback is correct for its first use (the self-review of a ticket run, GH-1265) and must stay for it.

No code outside the executor reads SessionReset. The handler handleChatTurn in `internal/comms/chat_turn_handler.go` sends one event of the type context for each turn that ran the backend, through the interface ContextSender with the type ContextCounts (`internal/comms/types.go`). The web messenger builds the event in SendContext (`internal/adapters/web/messenger.go`); its count fields are pointers with omitempty.

The JSON name of the new field is a contract with the console: `sessionReset`.

## Scope

1. `internal/executor/backend.go`: the type ExecuteOptions gets the field NoResumeFallback (bool) with a comment: the backend returns the error "session not found" of a resume to the caller and does not run again by itself.
2. `internal/executor/backend_claudecode.go`: the fallback block of GH-2377 does not run when NoResumeFallback is true; the error goes back to the caller as it is. With the value false the behaviour does not change.
3. `internal/executor/chat_turn.go`: the options of a chat turn set NoResumeFallback to true. Check that isSessionNotFound accepts the error that the Claude Code backend returns in this case (the error type ErrorTypeSessionNotFound); extend it when it does not. The second run and the reset of the counts stay as they are.
4. Read each other backend in the package internal/executor that has a resume fallback of its own. Give it the same rule for NoResumeFallback, or state in the PR body that it has none.
5. `internal/comms/types.go`: ContextCounts gets the field SessionReset (bool).
6. `internal/comms/chat_turn_handler.go`, handleChatTurn: the call of SendContext passes the SessionReset of the result. One Info log line with the component of the handler and the text "chat session reset" names the context id when the value is true (no text of the person in the line).
7. `internal/adapters/web/messenger.go`: the type Event gets the field SessionReset, a pointer to bool, with the JSON name sessionReset and omitempty. SendContext sets it only when the value is true. An event of a normal turn has no such key.
8. Docs: `.agent/system/side-chat-navigator.md` (the sentence that says SessionReset never fires on this backend, and the list of event fields) and the row of the web chat API in `.agent/system/FEATURE-MATRIX.md` state the new behaviour and the field.
9. Tests, table-driven where the cases share a shape:
   - Package internal/executor: a test of the Claude Code backend with the name TestClaudeCodeResumeFallbackOff: with NoResumeFallback true, a run whose process reports "session not found" returns that error and starts the process ONE time; with the value false it starts the process two times as today. Use the fake command helper that the tests of this backend already use.
   - Package internal/executor, test name TestChatTurn_LostSessionRunsWithFullPrompt: a backend double that fails the first call with the error of a lost session and records each prompt. The first prompt is the text of the person; the second prompt holds the persona text of the chat prompt; the result has SessionReset true and the session id of the second run. Assert on the options too: each call has NoResumeFallback true.
   - Package internal/comms, test name TestWebChat_SessionResetReachesTheContextEvent: a runner double returns SessionReset true; the context sender double gets SessionReset true; the new session id is stored for the conversation. A second case with SessionReset false gives false.
   - Package internal/adapters/web: the JSON of a context event with SessionReset true holds "sessionReset":true; the JSON of a context event of a normal turn does not hold the text sessionReset.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ ./internal/comms/ ./internal/adapters/web/ -run 'ResumeFallback|ChatTurn|WebChat|Messenger|Context'` passes; paste the output into the PR body.
- [ ] Set NoResumeFallback to false in the options of the chat turn -> the test TestChatTurn_LostSessionRunsWithFullPrompt fails on its assert of the options
- [ ] Remove omitempty from the field sessionReset -> the JSON test of the normal turn fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A store of the session id (a second issue adds it). A change of the fallback for ticket runs and the self-review. A new event type. A change of the drafting turn (create_tickets), which never resumes. The event list of a conversation and its time limit. Telegram and Slack. The console repository.

## Refs

- Navigator TASK-682 in this repo

---

### LEG S2 — repo: qf-studio/pilot — title: feat(chat): the session of a web chat conversation is stored in SQLite — a follow-up question after a daemon restart resumes the earlier context

probe: present qf-studio/pilot func[[:space:]]\(h[[:space:]]\*Handler\)[[:space:]]SetActiveProject\(contextID
probe: present qf-studio/pilot func[[:space:]]\(h[[:space:]]\*Handler\)[[:space:]]handleChatTurn\(ctx
probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]SetRepickBackoff\(
probe: absent  qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]SetChatSessio[n]\(

Depends on: #{{S1}}

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{S1}} merged first (a lost session then runs again with the full chat prompt and a reset mark).

Navigator TASK-682. The Handler in `internal/comms/handler.go` keeps two maps in memory: chatSessions (context id to Claude session id) and activeProject (context id to project path). handleChatTurn in `internal/comms/chat_turn_handler.go` reads the session id as the resume value and stores the session id of the result. A daemon restart, and each self-upgrade, clears both maps: a follow-up question then starts with no earlier turn.

Only a message of the platform web reaches handleChatTurn; a web context id starts with "web:". The chat runs in the project checkout, and Claude Code finds a session by its id below the working directory of the run. A stored session is thus valid only for the project path that it was made in.

SetActiveProject in `internal/comms/handler.go` deletes the session of a context when activeProject has no entry for it or holds a different path. The console sends its project with each message, so after a restart the first message finds no entry and would delete a stored session.

The Handler holds the store (the field store, nil in some tests; recordChatTurn in `internal/comms/chat_turn_handler.go` shows the nil guard). The store (`internal/memory/store.go`) has an idiom for a small key table: one CREATE TABLE IF NOT EXISTS statement in the list of the function migrate, and Get, Set (an upsert through withRetry) and Clear methods; the table repick_backoff with GetRepickBackoff, SetRepickBackoff and ClearRepickBackoff is the model.

A Go time that is compared with a SQLite CURRENT_TIMESTAMP column compares local time text with UTC text. Write the time of the new table from Go in UTC.

## Scope

1. `internal/memory/store.go`, the function migrate: a new table chat_sessions with the columns context_id (TEXT, primary key), session_id (TEXT, not null), project_path (TEXT, not null) and updated_at (TEXT, not null, a time in the RFC 3339 form in UTC that the Go code writes).
2. A new file in the package internal/memory with the methods of the store:
   - GetChatSession(contextID) returns the session id, the project path and whether a row exists.
   - SetChatSession(contextID, sessionID, projectPath) is an upsert that sets updated_at to now in UTC. In the same call it deletes each row whose updated_at is before now minus 30 days (a constant with a comment; the compare is on the RFC 3339 text in UTC).
   - ClearChatSession(contextID) deletes the row.
   Each write goes through withRetry, as the model does.
3. `internal/comms/chat_turn_handler.go`, handleChatTurn:
   - When chatSessions has no entry for the context and the store is not nil, read the row. When its project path is equal to the project path of this turn, use its session id as the resume value and put it into chatSessions. When the path is different, do not use it and clear the row.
   - After the turn, when the result has a session id, write it to chatSessions (as today) and to the store with the project path of the turn. A store error is one Warn log line and does not fail the turn.
   - A failed turn with an empty session id changes no row.
4. `internal/comms/handler.go`:
   - SetActiveProject: when activeProject has no entry for the context, the earlier path is the project path of the stored row, when a row exists. The session is deleted (in memory and in the store) only when an earlier path exists and is different from the new path, or when no earlier path exists and no row exists. A stored row with the same path stays.
   - getActiveProjectPath: when activeProject has no entry for a context id that starts with "web:" and a stored row exists, return its project path and put it into activeProject. A context of a different platform behaves as before.
   - Do the store read outside the lock of the handler, or keep the lock time short; do not hold the lock over a query when the code of today does not.
5. With a nil store each new step is skipped and the behaviour is the one of today.
6. The drafting turn (handleCreateTickets) reads and writes no row.
7. Docs: `.agent/system/side-chat-navigator.md` and the row of the web chat API in `.agent/system/FEATURE-MATRIX.md` say that the session of a web conversation is stored and for how long.
8. Tests, table-driven where the cases share a shape, with a real SQLite store in a temporary directory:
   - Package internal/memory, test names that begin with TestChatSession: set then get gives the values; a second set changes the session id and the time; clear removes the row; get of an unknown id reports no row; a row with a time of 31 days ago (written by the test with a direct statement) is gone after the next set of a different context, and a row of 29 days ago stays; the migration runs two times with no error (the style of the existing migration tests).
   - Package internal/comms, with a runner double that records the resume value of each turn:
     - TestWebChat_SessionSurvivesRestart: a turn with a first handler stores a session; a NEW handler on the same store, with the same project, passes that session id as the resume value on its first turn.
     - TestWebChat_FirstMessageAfterRestartKeepsSession: a new handler on the same store; SetActiveProject with the same project and then a turn; the resume value is the stored id and the row still exists.
     - TestWebChat_ProjectChangeClearsStoredSession: a new handler on the same store; SetActiveProject with a different project; the next turn has an empty resume value and the row of the old session is gone.
     - TestWebChat_StoredSessionOfOtherProjectIsNotUsed: a row with a project path that is different from the project of the turn; the resume value is empty and the row is replaced after the turn.
     - TestWebChat_NilStoreBehavesAsBefore: a handler with no store resumes inside one process and reads no row.
     - TestWebChat_FailedTurnKeepsStoredSession: a turn that fails with an empty session id leaves the row as it was.
     - The existing tests TestWebChat_SecondTurnResumes and TestWebChat_SessionIdChangeIsStored pass.
     - A test that a Telegram context id (no "web:" start) gets no project path from the table.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/memory/ ./internal/comms/ -run 'ChatSession|WebChat'` passes; paste the output into the PR body.
- [ ] Delete the session in SetActiveProject each time activeProject has no entry -> the test TestWebChat_FirstMessageAfterRestartKeepsSession fails
- [ ] Use a stored session with no compare of the project path -> the test TestWebChat_StoredSessionOfOtherProjectIsNotUsed fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A store of the turns or of the transcript. A store of the event list of a conversation. A change of the time that Claude Code keeps a transcript. The active project of Telegram and Slack contexts. A new route or a new event field. The drafting turn. The console repository.

## Refs

- Navigator TASK-682 in this repo

---

## Out of Scope

- The event list of a conversation (in memory, 500 events, 1 hour). The console stores what it shows.
- A copy of the turns in SQLite and a rebuild of the context from them. The Claude session on the disk is the context; a second copy is a second source of truth.
- The active project of Telegram and Slack over a restart (a known pitfall of its own).
- The console side: a note for `sessionReset`.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| How the context survives | Store the session id; store each turn and build the prompt again; signal only | Store the session id, plus the signal | The transcript is on the disk already; one small row brings it back; the signal covers each case where the transcript is gone |
| The reset path | A check of a changed session id in the handler; the retry of the chat code made live | The retry made live | A changed id is seen after the turn ran with no persona prompt; the retry of the chat code sends the full prompt |
| The backend fallback | Remove it; an option that turns it off for one caller | An option | The self-review of a ticket run needs the fallback |
| Where the signal goes | A new event type; a text event; a field of the context event | A field of the context event | The event exists for each turn; an optional field breaks no older console; a text would show as words of the assistant |
| Where the session id is stored | A column of chat_turns; a table of its own | A table of its own | chat_turns is a meter table with no index on the conversation; state and meter stay apart |
| A stored session of a different project | Use it; refuse it | Refuse it and clear the row | Claude Code finds a session below the working directory of its first run |
| Row lifetime | No limit; 30 days | 30 days | The map of today has no limit; the table must not grow for ever |
| Order of the tickets | Store first; honest reset first | Honest reset first | With stored ids a lost transcript is more frequent; the turn must then be correct and visible |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/executor/ ./internal/memory/ ./internal/comms/ ./internal/adapters/web/ -run 'ResumeFallback|ChatTurn|ChatSession|WebChat|Messenger|Context'
```

---

## Done

- [x] The legs S1 and S2 are merged and reviewed
- [x] A release holds them and a box runs it
- [ ] The box proof of route step 3 is recorded here, with the answers to the two points that are not verified
- [ ] The console session has the field name and the release number

---

## Refs

- Research of 2026-12-11 and 2026-12-12 (session reports): the session map, the backend fallback, the active project, the store idiom, the event fields
- `.agent/system/side-chat-navigator.md`: the web chat, its events and the note on SessionReset
- Request of the console session of 2026-12-11 (conversation context over a restart)

---

**Last Updated**: 2026-12-12

## Refs

- S1 → https://github.com/qf-studio/pilot/issues/7013
- S2 → https://github.com/qf-studio/pilot/issues/7014
