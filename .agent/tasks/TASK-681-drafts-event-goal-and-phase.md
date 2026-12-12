# TASK-681: The ticket drafts of the chat carry a goal and a named phase — two optional fields of the drafts event for the roadmap of the console

**Status**: ✅ **12-12 20:03Z: the follow-up ticket is merged and reviewed, no defect (#7027, PR 7030): phases with the same name are one phase, numbered from 1 with no gap. Open: the next release, the release number for the console session, a second live look.** Before: 🚀 **12-12 19:22Z: one follow-up ticket dispatched with the founder's go (`pilot` + `no-decompose`): phases with the same name become one phase, and the prompt asks for named groups ([#7027](https://github.com/qf-studio/pilot/issues/7027)).** Before: ✅ **12-12 15:24Z: released in v2.339.0 (12-12 15:18Z); the founder box runs it. The console session has the release number and runs its live look. The founder box has no web chat, so the look at the log for a drafts block that is not valid is on the console side.** Before: ✅ **12-12 09:37Z: the ticket is merged and reviewed, no defect (#7010, PR 7012). Open: the release that holds it, the release number for the console session, a look at the box log for "the drafts block was not valid" after the release.** Before: 🚀 **12-12 08:52Z: one ticket dispatched with the founder's go of 12-11 (`pilot` + `no-decompose`): the goal and the named phase in the drafts event ([#7010](https://github.com/qf-studio/pilot/issues/7010)).** The console session has the field names.
**Created**: 2026-12-12
**Assignee**: Navigator session (research, plan), then Pilot

---

## Context

**Problem**: the console builds a roadmap from the ticket drafts of a chat session. The turn of the chat action create_tickets gives a list of drafts with an id, a title, labels, a body and deps. It gives no goal for the full set and no phase for a draft. The console thus derives the phases from the deps and names them "Phase N", and a person types the goal.

**Goal**: the drafting turn also gives one goal sentence for the full set and a named phase for each draft. Both are optional fields of the `drafts` event. An older console that does not know the fields works as before. The new fields never change the shippable verdict of a draft.

**The contract (the names are fixed; the console session writes its side against them)**:

- On the event of the type `drafts`, beside the list `drafts`: `goal`, a text of one sentence. The field is absent when the model gives no goal.
- On each draft: `phase`, an object with `number` (a whole number, 1 or above) and `name` (a short text). **Either each draft of the event has a phase or no draft has one.**
- The event already has a field `phase` (a text, for events of the type `subagent`). The new phase is on the DRAFT. The two do not collide.

**Facts from the research (2026-12-11, origin/main)**:

- The handler handleCreateTickets in `internal/comms/chat_turn_handler.go` runs one drafting turn, reads the reply with extractPilotDraftsBlock, runs checkDrafts and calls SendDrafts of the messenger.
- The prompt is the constant ticketDraftingPrompt in the same file. The model writes one fenced block with the name pilot-drafts that holds a YAML list.
- The parser extractPilotDraftsBlock in `internal/comms/pilot_drafts_block.go` reads the YAML without a check of unknown keys. It already accepts a mapping with the top-level key drafts in place of a plain list.
- The type TicketDraft in the same file has the JSON names id, title, labels, body, deps, kind and shippable.
- checkDrafts in `internal/comms/draft_check.go` fills the shippable verdict; a draft with a reason gets the kind "epic", and the console files an epic without the label no-decompose. A reason thus changes what the console does with the draft.
- The interface DraftsSender is in `internal/comms/types.go`. The web messenger implements it in `internal/adapters/web/messenger.go` and appends one event with the list. The type Event is in the same file.
- No daemon code reads a draft after the event. The console owns approval and filing.
- The event payload has no version and no check. Events are served as JSON from a memory buffer.

---

## Known Pitfalls & Patterns

- **PITFALL** (95%, base-presence-gate-false-positives-hold-then-silent-needs-human): the daemon reads each backticked token of the shape `x/y.ext` in a ticket text as a file that must exist on main. → The leg text puts only existing files in backticks.
- **RISK** (this plan): a phase check that adds a reason to the shippable verdict turns a good draft into an epic, because of advisory data. → A bad phase set is dropped as a whole; it adds no reason and changes no kind.
- **RISK** (this plan): the model changes its output format with the new keys and the parse fails more often. → The plain list stays valid; the goal and the phases are optional in the prompt and in the parser; a test pins the old format.

---

## Acceptance Criteria

- [ ] A drafting reply with a goal and a phase on each draft gives a `drafts` event with `goal` and with `phase` on each draft.
- [ ] A drafting reply in the old format (a plain list, no goal, no phase) gives the same event as today, with no `goal` key and no `phase` key.
- [ ] A phase set that is not complete or not consistent is dropped as a whole; the drafts, their kind and their shippable verdict do not change.
- [ ] The goal is one line of at most 200 characters.

---

## Route

### Phase 1: The fields
- [x] 1. The drafting turn gives a goal for the full set and a named phase for each draft, as optional fields of the drafts event (#7010)

- [x] 2. Drafts with the same phase name become one phase, and the prompt asks for named groups (#7027; found in the live look of the console session on 12-12)

### Side tracks
- [ ] The console reads the two fields for its roadmap and keeps its own derivation as the fallback (the console session; its repository)

### Waits for you
- (nothing)

---

## Legs

One ticket.

### LEG G1 — repo: qf-studio/pilot — title: feat(chat): the drafts event of create_tickets carries a goal and a named phase for each draft — two optional fields, the old reply format stays valid

probe: present qf-studio/pilot func[[:space:]]extractPilotDraftsBlock\(reply
probe: present qf-studio/pilot type[[:space:]]TicketDraft[[:space:]]struct
probe: present qf-studio/pilot func[[:space:]]checkDrafts\(drafts
probe: absent  qf-studio/pilot type[[:space:]]DraftPhas[e][[:space:]]struct

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-681. The web chat has the action create_tickets. The handler handleCreateTickets in `internal/comms/chat_turn_handler.go` runs one drafting turn with the prompt ticketDraftingPrompt, reads the reply with extractPilotDraftsBlock (`internal/comms/pilot_drafts_block.go`), runs checkDrafts (`internal/comms/draft_check.go`) and gives the drafts to the messenger through the interface DraftsSender (`internal/comms/types.go`). The web messenger (`internal/adapters/web/messenger.go`) appends one event of the type drafts. A web console reads that event and builds a roadmap from it.

The console needs two more facts from the model: one goal sentence for the full set of drafts, and a named phase for each draft. Both are advisory. They must never change the kind or the shippable verdict of a draft, and a reply in the old format must give the same event as today.

The JSON names are a contract with the console. Use them exactly as written here: `goal` on the event, `phase` with `number` and `name` on a draft.

## Scope

1. `internal/comms/pilot_drafts_block.go`:
   - A new type DraftPhase with the fields Number (int, JSON name number) and Name (string, JSON name name).
   - TicketDraft gets the field Phase, a pointer to DraftPhase, with the JSON name phase and omitempty. A nil pointer gives no key in the JSON.
   - The YAML type of a draft gets an optional key phase with the keys number and name.
   - The mapping form of the block (a top-level key drafts) gets an optional top-level key goal.
   - extractPilotDraftsBlock also returns the goal. The plain list form has no goal and returns an empty text.
   - The goal is cleaned: space at both ends removed, each line break changed to one space, cut to 200 characters (runes).
   - A new function with the name normalizeDraftPhases runs after the parse, on the full list. It keeps the phases only when ALL of these hold, else it sets the phase of EACH draft to nil:
     - each draft has a phase with a number of 1 or above and a name that is not empty after a trim;
     - two drafts with the same number have the same name (after a trim);
     - for each dep of a draft that names a draft of the list, the phase number of the draft is equal to or above the phase number of that dep.
     A name is trimmed and cut to 80 characters (runes). The function never returns an error and never changes another field of a draft.
2. `internal/comms/chat_turn_handler.go`:
   - The prompt ticketDraftingPrompt: the block becomes a YAML mapping with the keys goal and drafts; the example shows it. New rule lines: "goal: one sentence that says what the full set of drafts achieves" and "phase: number and name of the step of the plan that the draft belongs to; number starts at 1; drafts that can run at the same time share a phase; a draft is never in a phase before a phase of one of its deps; give a phase to each draft or to no draft". Keep each existing rule line and the body rules as they are.
   - handleCreateTickets passes the goal to the sender. The text fallback for a messenger with no DraftsSender does not change.
3. `internal/comms/types.go` and `internal/adapters/web/messenger.go`: the method SendDrafts gets the goal as a new argument of the type string, after threadID. The type Event gets the field Goal with the JSON name goal and omitempty, set only on the event of the type drafts. Change each implementation and each caller of SendDrafts (the test doubles too).
4. checkDrafts and the functions that it calls do not read the phase or the goal. Do not add a reason for a phase.
5. Docs: `.agent/system/FEATURE-MATRIX.md` (the row of the web chat API) and `.agent/system/side-chat-navigator.md` (the line that lists the event types) name the two fields and the rule "each draft has a phase or no draft has one".
6. Tests, table-driven where the cases share a shape:
   - `internal/comms/pilot_drafts_block_test.go`, test names that begin with TestDraftsBlock_Goal and TestDraftsBlock_Phase: a mapping with goal and drafts gives the goal; a plain list gives an empty goal; a goal of three lines becomes one line; a goal of 300 characters is cut to 200; each draft with a valid phase keeps it; one draft with no phase drops the phase of each draft; a number 0 drops all; an empty name drops all; the number 2 with two different names drops all; a draft in phase 1 with a dep in phase 2 drops all; a dep on an id that is not in the list does not drop the phases; a name of 100 characters is cut to 80; in each "drops all" case the id, title, body, labels and deps of each draft are as in the reply.
   - `internal/comms/chat_drafts_test.go`: a new test with the name TestCreateTickets_GoalAndPhasesReachTheSender (the sender double records the goal; each draft has its phase); a new test with the name TestCreateTickets_BadPhasesKeepKindAndShippable (a reply whose drafts pass the shippable check and whose phases are not consistent: the kind stays "ticket", the reasons stay empty, the phases are nil). The existing tests of this file pass with the old reply format.
   - `internal/adapters/web/api_test.go`: the JSON of a drafts event with a goal and phases holds the keys goal and phase with number and name; the JSON of a drafts event with an empty goal and nil phases holds neither the key goal nor the key phase.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/comms/ ./internal/adapters/web/ -run 'Draft|CreateTickets|Messenger'` passes; paste the output into the PR body.
- [ ] Add a shippable reason for a phase that is not consistent -> the test TestCreateTickets_BadPhasesKeepKindAndShippable fails
- [ ] Remove omitempty from the field phase -> the JSON test of the event with nil phases fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A phase or a goal that changes the kind, the shippable verdict or the order of the drafts. A retry of the drafting turn when the phases are dropped. A version field of the event. A store of the drafts event. The console repository. The chat session of the conversation and its context.

## Refs

- Navigator TASK-681 in this repo

---

### LEG G2 — repo: qf-studio/pilot — title: fix(chat): a phase of the ticket drafts is a named group — drafts with the same phase name become one phase, and the prompt asks for groups, not for one phase for each dependency level

probe: present qf-studio/pilot func[[:space:]]normalizeDraftPhases\(drafts
probe: present qf-studio/pilot func[[:space:]]draftPhasesConsistent\(drafts
probe: absent  qf-studio/pilot func[[:space:]]TestDraftsBlock_PhaseSameNameIsOnePhas[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-681. The drafting turn of the web chat (the action create_tickets) gives each ticket draft an optional phase with a number and a name (GH-7010). The prompt ticketDraftingPrompt is in `internal/comms/chat_turn_handler.go`; the function normalizeDraftPhases in `internal/comms/pilot_drafts_block.go` keeps the phases of a reply only when they are a consistent set, else it drops the phase of each draft.

A live run on 2026-12-12 showed a fault. A person asked for two named phases: "Library" for the drafts d1 and d2, "Command" for d3 and d4, where d2 needs d1. The model gave d1 the phase 1 "Library", d2 the phase 2 "Library", d3 the phase 3 "Command" and d4 the phase 4 "Docs": one number for each dependency level, and the name "Library" with two numbers. The check of today accepts this set, because it tests only that one number has one name. The console then shows "Phase 1 · Library" and "Phase 2 · Library".

Two causes: the prompt line of the phase says "a draft is never in a phase before a phase of one of its deps" and "drafts that can run at the same time share a phase", which reads as one phase for each dependency level; and the check does not test that one name has one number.

The rule that stays: phases are advisory. A phase set that is not usable is dropped as a whole; it never changes the kind or the shippable verdict of a draft, and it never fails the reply. The JSON names (phase, number, name) do not change.

## Scope

1. `internal/comms/chat_turn_handler.go`, the prompt ticketDraftingPrompt: replace the rule line of the phase with this meaning, in plain words: a phase is a named group of drafts, one step of the plan; the drafts of one phase can need each other; the number is the order of the groups and starts at 1; one name has one number and one number has one name; no draft is in a group before the group of one of its deps; use the phases that the report or the person names, else a small number of groups, and do not make one phase for each draft or for each dependency level; give a phase to each draft or to no draft. The example block shows two drafts in the same phase where the second needs the first.
2. `internal/comms/pilot_drafts_block.go`, normalizeDraftPhases: a new merge step BEFORE the consistency check, only when each draft has a phase with a number of 1 or above and a name that is not empty after a trim:
   - Two phases are the same group when their names are equal after a trim, with no difference between capital and small letters, and with each run of space taken as one space.
   - Each group gets the lowest number of its members and the name of the member with that lowest number (trimmed).
   - The groups are then numbered again from 1 with no gap, in the order of their lowest number.
   - After the merge the existing check runs as it is (one number has one name; no draft is before the phase of a dep of the list). When it fails, the phase of each draft is dropped, as today.
   A set where two DIFFERENT names have the same number is still dropped; the merge does not join different names.
3. The step never changes another field of a draft, and it never returns an error.
4. Docs: the sentence on the phase in `.agent/system/FEATURE-MATRIX.md` (the row of the web chat API) and in `.agent/system/side-chat-navigator.md` says that drafts with the same phase name are one phase and that the numbers have no gap.
5. Tests in `internal/comms/pilot_drafts_block_test.go`, table-driven, with these cases at least; the test of the first case has the name TestDraftsBlock_PhaseSameNameIsOnePhase:
   - The live case: d1 {1, Library}, d2 {2, Library} with dep d1, d3 {3, Command} with deps d1 and d2, d4 {4, Docs} with dep d3 gives d1 and d2 the phase {1, Library}, d3 {2, Command}, d4 {3, Docs}.
   - Names that differ only in letter case or in space ("Library", " library ", "LIBRARY") are one phase; the kept name is the one of the lowest number.
   - A set that is already correct (numbers 1, 1, 2) does not change.
   - Numbers with a gap (1, 3, 7 with three names) become 1, 2, 3.
   - The same name on both sides of a different phase where the merge breaks the order (d1 {1, A}, d2 {2, B} with dep d1, d3 {3, A} with dep d2) drops the phase of each draft.
   - Two different names with one number drop all (as today).
   - One draft with no phase drops all, and no merge runs (as today).
   - In each case the id, title, body, labels and deps of each draft are as in the reply.
6. The existing tests of the phases in the packages internal/comms and internal/adapters/web pass; change an expected value only where this issue changes the rule, and name each such change in the PR body.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/comms/ ./internal/adapters/web/ -run 'Draft|CreateTickets|Messenger'` passes; paste the output into the PR body.
- [ ] Remove the merge step -> the test TestDraftsBlock_PhaseSameNameIsOnePhase fails
- [ ] Join two different names that share a number -> the case of two names with one number fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A change of the JSON names or of the goal. A phase rule that changes the kind or the shippable verdict. A retry of the drafting turn. A merge of names that are only similar (a spelling difference, a synonym). The console repository.

## Refs

- Navigator TASK-681 in this repo

---

## Out of Scope

- The console side: the read of the two fields and the fallback.
- A store of the drafts event in the daemon. The event list is in memory; the console stores what it needs.
- The lost context of a conversation after a daemon restart. A different task plans it.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Where the goal is in the reply | A line of prose before the block; a top-level key of the block | A top-level key | The parser already accepts a mapping with the key drafts; prose is not reliable to read |
| A phase set that is not consistent | A reason in the shippable verdict; a repair of the numbers; drop of the full set | Drop of the full set | A reason turns a good draft into an epic; a repair guesses; the console has its own derivation as the fallback |
| Phases on some drafts only | Keep them; drop all | Drop all | The console gets one rule: each draft has a phase or none has |
| The sender interface | A second optional interface; a new argument of SendDrafts | A new argument | One interface, four call sites; a second interface doubles each test double |
| Old format | Refuse a plain list; accept it | Accept it | A model that keeps the old format must not fail the turn |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/comms/ ./internal/adapters/web/ -run 'Draft|CreateTickets|Messenger'
```

---

## Done

- [x] The leg G1 is merged and reviewed
- [x] A release holds it and the box runs it
- [x] The console session has the release number

---

## Refs

- Research of 2026-12-11 (session report): the drafting prompt, the parser, the event type, the consumers of a draft
- Request of the console session of 2026-12-11 (the roadmap from the drafts event)

---

**Last Updated**: 2026-12-12

## Refs

- G1 → https://github.com/qf-studio/pilot/issues/7010
- G2 → https://github.com/qf-studio/pilot/issues/7027
