# TASK-668: Task sessions refuse messages from other Claude Code sessions

**Status**: ✅ **12-03 16:07Z: PROVEN ON THE BOX AND ARCHIVED.** During the live run of ticket #6905 (v2.332.0) the Claude Code process of the agent user (`pilot-agent`) ran with `--settings /tmp/pilot-runguard-696203231/settings.json`; the file (owner `ec2-user:pilot`, mode 640) holds `"crossSessionInbound":"refuse"` (read as root through SSM, 16:07:41Z). Nothing is open. Before: ✅ **12-02 15:15Z: RELEASED in v2.332.0** (the daily release train of 15:00Z; the box runs it, build metric 15:11Z). The reporter has the answer and #6777 is closed (https://github.com/qf-studio/pilot/issues/6777). **Open: the look at the settings file of a live task session on the box** (no run was live at 15:11Z); then archive. Before: ✅ **12-02 13:16Z: the ticket merged (#6888 → PR#6892, 13:12Z, `59ae1c18c`) and is reviewed after the merge (https://github.com/qf-studio/pilot/pull/6892#issuecomment-7346564717): five mutations each fail the intended test, no defect.** Open: a release, the look at the settings file of a live task session on the box, the answer to the reporter on #6777. Before: 🚀 **The ticket is DISPATCHED 2026-12-02 11:54Z → [pilot#6888](https://github.com/qf-studio/pilot/issues/6888) (`pilot` + `no-decompose`).** Nothing is held. Planned 2026-12-02. Founder go: 12-02 ("1. go" on "plan and dispatch #6777"). One ticket.
**Created**: 2026-12-02
**Assignee**: Pilot

---

## Context

**Problem**: an outside user reported in [#6777](https://github.com/qf-studio/pilot/issues/6777) that a Claude Code session which Pilot starts for a task accepts messages from other Claude Code sessions of the same Unix user. The session reads such a message between tool calls as text from a different session.

**Facts from the Claude Code documentation (checked 12-02)**:

- From Claude Code 2.1.224, each session that is not started with the bare option opens an inbox socket in a folder for the user (`/tmp/cc-socks-UID`). Other sessions of the same user can list it and send it messages.
- The settings key `crossSessionInbound` has the values `accept`, `hold` and `refuse`. It has no CLI flag and no environment variable. A settings file given with `--settings` can hold it.
- With the key unset, a receiver in bypass mode holds a message, but it accepts a message from a sender that is also in bypass mode.
- The bare option also turns off hooks and MCP servers, so it is not fit for Pilot.

**Facts from the box and the code (12-02)**:

- The founder box runs Claude Code 2.1.299, and the inbox folder exists there.
- Each Pilot session runs in bypass mode. With `run_as_user`, each agent session of the box has the same Unix user. The parallel runs window (TASK-664) puts two task sessions side by side.
- Each Claude Code start of the daemon goes through agentCommand. The settings file comes from one builder, setupRunGuards in `internal/executor/read_guard.go`. It writes a temp folder for each start, with the right owner and mode for `run_as_user`.
- The task backend (`internal/executor/backend_claudecode.go`) and the epic plan session (`internal/executor/epic.go`) call the builder directly. Each helper session (classifiers, judges, summary, research) gets the file through withReadGuard.
- A start gets no settings file today when the read guard is off and it has no write boundary.

**Goal**: each Claude Code session that the daemon starts carries `crossSessionInbound` with the value `refuse`, by default. A config key turns it off.

---

## Known Pitfalls & Patterns

- **PITFALL** (allowedtools-inert-under-dangerously-skip-permissions): under bypass mode the settings file of the run is the working guard mechanism. The new key goes into the same file.
- **PITFALL** (mem-352, mem-357): find the production caller and write the ticket against that path. The three call paths of the builder are named in the ticket.
- **PITFALL** (rule 20 of the session marker, studio-sdk 173): for a security ticket, write what a caller must NOT be able to do.
- **PITFALL** (mem-363): say what the agent does when a test fails that its change cannot cause.
- **LEARNING** (12-02): the evidence runner refuses a pipe inside a quoted -run pattern until #6887 ships. The acceptance commands of this ticket have no pipe.

---

## Acceptance Criteria

- [ ] The settings file of a task session holds `"crossSessionInbound": "refuse"` with the default config.
- [ ] The same holds for the epic plan session and for each helper session.
- [ ] The same holds when the read guard is off and the session has no write boundary.
- [ ] With the config key set to false, the file has no such key, and a start with no guard gets no settings file, as today.
- [ ] The hooks of the read guard and of the write boundary are unchanged.

---

## Route

### Phase 1: The setting
- [x] 1. Each session that the daemon starts refuses messages from other sessions; a config key turns it off (#6888)

### Phase 2: Close the user issue
- [x] 2. Review the pull request after the merge and post the review comment (needs 1)
- [x] 3. Check on the box that a task session has the key in its settings file (operator, needs a release with 1)
- [x] 4. Answer the reporter on issue 6777 with the release that holds the change (needs 1)

### Waits for you
- [ ] Nothing.

---

## Implementation

### LEG S1 — repo: qf-studio/pilot — title: feat(executor): each Claude Code session of the daemon refuses messages from other sessions — the run settings file carries crossSessionInbound refuse, on by default

probe: present qf-studio/pilot func[[:space:]]setupRunGuards\(
probe: present qf-studio/pilot func[[:space:]]withReadGuard\(
probe: present qf-studio/pilot ClaudeCodeConfig\)[[:space:]]ReadGuardEnabled\(
probe: absent  qf-studio/pilot ClaudeCodeConfig\)[[:space:]]RefusePeerMessagesEnabled\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-668, user issue 6777. From Claude Code 2.1.224 a session opens an inbox socket, and other Claude Code sessions of the same Unix user can send it messages. The settings key crossSessionInbound with the value refuse makes a session drop such messages. The key has no CLI flag and no environment variable; a settings file given with the option --settings can hold it.

The daemon builds one settings file for each Claude Code start in setupRunGuards in `internal/executor/read_guard.go`. The function makes a temp folder, writes the hook scripts, and writes settings.json with the hooks under the key hooks, then PreToolUse. It sets owner and mode through applyGuardPerm, so the file works with run_as_user. Three paths call it:

- the task backend in `internal/executor/backend_claudecode.go` (only when the session has a write boundary or the read guard is on);
- the epic plan session in `internal/executor/epic.go` (only when the read guard is on);
- withReadGuard in `internal/executor/read_guard.go` for each helper session (it returns the arguments with no change when the read guard is off).

So a start with the read guard off and no write boundary gets no settings file today. The config of these sessions is ClaudeCodeConfig in `internal/executor/backend.go`; the key read_guard and its accessor ReadGuardEnabled are the model for a new key.

Keep the change small: only the items below.

## Scope

1. ClaudeCodeConfig gets a key with the YAML name refuse_peer_messages (a pointer to a bool, omitempty) and an accessor RefusePeerMessagesEnabled with the default true; a nil config means true. Follow ReadGuardEnabled.
2. setupRunGuards gets one more parameter that says whether the file refuses peer messages. When it is true, the JSON has the top-level key crossSessionInbound with the value refuse. The key hooks stays as today when the function has one or more hook entries. When the function has no hook entry, the JSON has no hooks key. Owner and mode of the folder and of the file stay as today.
3. The task backend calls setupRunGuards when the session has a write boundary, or the read guard is on, or the new key is on. The epic plan session calls it when the read guard is on or the new key is on.
4. withReadGuard returns the arguments with no change only when the read guard is off AND the new key is off. With the read guard on and no Pilot home to protect, it fails closed as today. With the read guard off and the new key on, it writes a settings file with the key and no hook.
5. A failure of setupRunGuards stays an error at each call site: a session does not start without its settings file.
6. `configs/pilot.example.yaml` gets a comment line for the new key beside read_guard: the default, what the key does, and that it needs Claude Code 2.1.224 or later (an older version ignores the key).
7. Tests. In `internal/executor/read_guard_test.go`: a unit test of setupRunGuards with no read spec, no write boundary and the new parameter true reads the file as JSON: crossSessionInbound is refuse and there is no hooks key; with a read spec and the parameter true, both are there; with the parameter false, the key is absent. Update the tests that expect no --settings argument with read_guard false: with the default config they now expect a settings file with the key and no hook, and with refuse_peer_messages false they expect no --settings argument. In `internal/executor/read_guard_spawns_test.go`: the spawn table test asserts for each row that the captured settings file holds crossSessionInbound refuse, with the read guard on and with it off. A test of the accessor for nil config, unset, true and false.

A session must NOT be able to do these things after the change with the default config: start with no crossSessionInbound key in its settings file; start with no settings file because the read guard is off; lose the read guard hook or the write boundary hook because the new key was added.

When a test fails for a reason that this change cannot cause, do not change that test and do not change code outside the scope. Name the test and its output in the PR body.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run ReadGuard` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run RefusePeer` passes; paste the output into the PR body.
- [ ] Remove the key from the JSON of setupRunGuards -> the unit test of setupRunGuards fails.
- [ ] Call setupRunGuards in the task backend only when the read guard is on or a write boundary is set -> the test for read_guard false with the default config fails.
- [ ] Return early in withReadGuard when the read guard is off -> the spawn table test with the read guard off fails.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The option --name for a session (issue 6776). The bare option. A change of the hook scripts. A change of agentCommand. The gh guard. Backends other than Claude Code. Any file other than `internal/executor/read_guard.go`, `internal/executor/backend.go`, `internal/executor/backend_claudecode.go`, `internal/executor/epic.go`, `configs/pilot.example.yaml` and test files of the executor package.

## Refs

- Navigator TASK-668 in this repo · user issue 6777 · GH-6252 and GH-6258 (the read guard on each start) · GH-5688 (the write boundary)

---

## Out of Scope

- A name for each task session (#6776). It changes only how a session shows in lists.
- A check of the Claude Code version at the daemon start. An older version ignores the key.
- Messages that a task session sends. The key stops inbound messages only; a session that refuses still shows in the list of other sessions.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| How to stop inbound messages | The bare option; the settings key | The settings key with the value refuse | The bare option also turns off hooks, and the hooks are the guards of a run |
| Where the key goes | A second settings file; the settings file of the run guards | The file of the run guards | One builder serves each start and already handles owner and mode for `run_as_user` |
| Default | Off; on | On, with a config key to turn it off | The reporter asks for a safe default; no Pilot flow uses messages between sessions |
| Sessions with no guard today | Leave them with no file; write a file with the key only | A file with the key only | A start with the read guard off must also refuse |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/executor/ -run ReadGuard
go test -race -count=1 ./internal/executor/ -run RefusePeer
```

On the box after the release (read-only): the settings file of a live task session (`/tmp/pilot-runguard-*/settings.json`) holds the key.

---

## Done

- [x] The ticket is merged and reviewed after the merge.
- [x] A release holds the change and runs on the box; a live task session has the key in its settings file.
- [x] The reporter has an answer on issue 6777 with the release number.

---

## Refs

- User issue [#6777](https://github.com/qf-studio/pilot/issues/6777) · related [#6776](https://github.com/qf-studio/pilot/issues/6776)
- Claude Code documentation: cross-session messaging (the key `crossSessionInbound`), headless mode (the bare option)

---

**Last Updated**: 2026-12-02

## Refs

- S1 → https://github.com/qf-studio/pilot/issues/6888
