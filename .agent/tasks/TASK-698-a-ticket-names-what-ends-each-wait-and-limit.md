# TASK-698: A ticket names what ends each wait, lock and limit — a check before the dispatch, and an experiment for a ticket question in Pilot

**Status**: 🔎 **12-25 10:40Z: the check is dispatched as [pilot#7232](https://github.com/qf-studio/pilot/issues/7232) (`pilot` + `no-decompose`). The experiment is done, the bar is NOT met: 6 of 7 known ticket faults found (bar 4), but 3 of 10 clean tickets with a false alarm (bar 2). No report was wrong; the extra ones are true and not worth a change. Report: `.agent/system/bench/ticket_question_experiment_2026-12.md`. No step in the daemon. Waits for the founder: the question as a tool of the planning session.** Before: 📝 12-25: planned after one research pass.
**Created**: 2026-12-25
**Assignee**: Pilot (ticket 1), session (steps 2 and 3)

---

## Context

**Problem**:
On 12-24 the ticket #7216 (TASK-697) said "no code stops a merge that has started". Pilot built exactly that. A merge that hangs then blocks the self-upgrade with no end. The pre-PR review compares the code with the ticket, so it did not report the wrong rule; the session review after it did (PR 7219, closed). The same shape is on record from 12-15 and 12-16 (TASK-687, TASK-688): most important faults came from the ticket text, not from the executor.

**Goal**:
A wrong rule in a ticket is found before a run costs time. A ticket that changes a wait, a lock, a limit or a cancel says what ends it, who waits on it, and what happens when it hangs. If an experiment shows a gain, Pilot asks the same question about each ticket, also for tickets that a customer writes.

**What the research of 12-25 found**:

1. The first idea was one more question in the checklist of the review and the history of the task as input. Both are dropped:
   - Calibration run 5 added one checklist item, lost 7 earlier hits and had no net gain (`.agent/system/bench/post_merge_reviewer_calibration_2026-10.md`). A pass finds about 18 to 19 of the 52 defects whatever the prompt tells it to look at.
   - The task document of TASK-697 held the same wrong rule as the ticket. As review input it would have confirmed the fault.
2. The review comes too late for a wrong ticket. The fix round of the pre-PR review can change only code; a blocking defect about the ticket ends in a needs-human hold, or the agent breaks the ticket to clear it, and no second review follows.
3. The calibration set cannot measure this question: about 2 of its 52 defects are about a wait or a cancel, and none clearly says that the ticket is wrong.
4. The judge before the run (`internal/executor/intent_judge.go`) sees the title, the body and the repository name, and no code.
5. A word check on the 283 legs of the task documents since TASK-640: two or more risk words in the Scope flag 57 legs (20 percent). All four legs of TASK-697 are in this group, and one leg each of TASK-687 and TASK-688. One word is enough for 100 legs (35 percent), which is too many. The threshold was chosen after a look at this data, so it is a start value and no proof.

---

## Known Pitfalls & Patterns

- **PITFALL** (90%, `ticket-rule-must-name-every-writer-and-every-entry-point`): most important faults of 12-15 and 12-16 came from the ticket text. The new section extends this rule to waits, locks and limits.
- **PITFALL** (`pre-pr-reviewer-treats-unsatisfiable-issue-requirement-as-blocking`): a review that blocks a rule of the ticket holds the pull request. The experiment writes to no pull request and holds nothing.
- **DECISION** (mem-333): no draft holds; the review comes after the merge. A wrong ticket must therefore be found before the run.
- **LEARNING** (`navigator-pr-review-executes-reviewer-not-verified-list-not-a-reread`): the value of the session review is in execution, not in a second read of the diff.
- **PITFALL** (dispatch SOP): an absent probe must not match the task document itself.

---

## Acceptance Criteria

- [ ] The dry run of the dispatch script refuses a leg that has two or more risk words in its Scope and no section on what ends each wait.
- [ ] A leg with no such words is filed as today, with no new work.
- [ ] The section is part of the filed issue, so Pilot and its review read it.
- [ ] The experiment gives a number for found ticket faults and for false alarms, and a written decision: build it or drop it.

---

## Route

### Phase 1: The check before the dispatch
- [ ] 1. The dispatch script asks for a section on what ends each wait, lock and limit, and the authoring rules explain it. (#7232)

### Phase 2: The experiment
- [x] 2. A separate question about the ticket runs on old tickets with known faults and on clean tickets, three times each, and changes nothing. (operator)
- [ ] 3. The result goes to the founder: build the question into Pilot, or drop it. (operator, needs 2)

### Waits for you
- [ ] Dispatch of the check, and the go for the experiment.

---

## Implementation

### Phase 1: LEG T1
**Files**:
- `scripts/nav-dispatch-legs.py` - the check in the pre-flight
- `.agent/sops/onboarding/new-project-issue-authoring.md` - a new rule and a checklist line
- `.agent/sops/development/dispatch-task-legs-to-pilot.md` - the leg shape and a recovery row

### Phase 2: The experiment (session, no product code)

**The question**, in a call of its own and not in the review passes, because an added item costs hits there: "Does a rule of this ticket cause a new fault, when the code does exactly what the ticket says? For each wait, lock, limit, retry and cancel that the ticket adds, removes or changes: what ends it, who waits on it, what happens when it hangs? Report at most three faults, each with the sentence of the ticket and the place in the code. Report none when there is none."

**Input**: the ticket text and a read-only checkout of the commit on main before the run started. No diff, no task document. The project memories stay as they were at that commit, so no later lesson is in the input.

**Cases**:
- With a known ticket fault: #7210, #7213, #7216 (TASK-697), #7107 (TASK-687), #7111, #7112, #7120 (TASK-688). Before the first run the known fault of each one is written into the case file, from the record. A case with no clear fault in the record is removed.
- Clean: 10 merged tickets of the same weeks with two or more risk words in the Scope and with no follow-up ticket about their rules. They are chosen by a fixed rule (the newest first) before the first run.

**Runs**: each case three times with the review model of the box, to see the noise. That is 51 calls. A review takes about 140 seconds on average, so with three calls at the same time the runs need about 40 minutes.

**Score**: a hit is the known fault or the same cause. A false alarm is a fault on a clean ticket that is wrong or that nobody would act on. A true new fault on a clean ticket is counted on its own and not as a false alarm.

**Bar, fixed before the first run**: build it only when at least half of the known faults are found in two of three runs, AND at most 2 of the 10 clean tickets give a false alarm in two of three runs. The cases come from few tasks, so a pass is a reason for a shadow run in the daemon, not for a gate.

**If it passes**: a new plan for a step after the claim and before the code, in shadow mode first (it writes to the log and the store only). It would also cover the tickets of customers, who have no Navigator. **If it fails**: the check of phase 1 stays, and the result is recorded so that nobody repeats it.

---

## Out of Scope

- A new item in the checklist of the pre-PR or the post-merge review.
- The task document or earlier pull requests as review input.
- The log of the agent session as review input.
- A gate in the daemon that holds or refuses a ticket.
- The rest of the calibration set and its harness.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Where a wrong rule is found | The review; the judge before the run; the planning | The planning first | The fault is cheapest there, the writer can repair the ticket, and the research has the code open. |
| How the planning is forced | A text in the SOP only; a check in the script | Both, the script refuses | A text alone did not work: the rule on writers and entry points was on record on 12-16, and the fault of 12-24 had the same source. |
| When the check asks | Each leg; one risk word; two or more risk words | Two or more | 20 percent of the past legs, and all four of TASK-697; one word gives 35 percent. |
| The question in Pilot | In the checklist; a call of its own; not at all | A call of its own, only after the experiment | An added item lost hits in run 5; without a measure the gain is not known. |
| The history of the task | Task document; earlier pull requests; none | None | The document held the same wrong rule. |

---

## Verify

```bash
python3 -m unittest discover -s scripts -p "*_test.py"
python3 scripts/nav-dispatch-legs.py .agent/tasks/TASK-698-a-ticket-names-what-ends-each-wait-and-limit.md --checkout qf-studio/pilot=. --only T1 --dry-run
```

---

## Done

- [ ] The check is on main, and CI runs its tests.
- [ ] The next dispatched leg with risk words has the section.
- [ ] The result of the experiment is in `.agent/system/bench/`, and the decision is recorded here.

---

## Legs

### LEG T1 — repo: qf-studio/pilot — title: feat(scripts): the dispatch script refuses a leg that changes waits, locks or limits and does not say what ends them

probe: present qf-studio/pilot ^def[[:space:]]parse_legs\(
probe: present qf-studio/pilot unittest[[:space:]]discover[[:space:]]-s[[:space:]]scripts
probe: absent  qf-studio/pilot ^def[[:space:]]risk_words\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-698. `scripts/nav-dispatch-legs.py` files the legs of a task document as GitHub issues. Its pre-flight checks the paths, the references and the probes of each leg. It does not look at the rules of the leg. On 12-24 a leg said that no code may stop a merge; the code did that, and a merge that hangs then held the self-upgrade with no end. The writer of a leg must say what ends each wait, lock and limit that the leg changes.

## Scope

1. In `scripts/nav-dispatch-legs.py` add a function risk_words that takes the body of a leg and returns the risk words in its Scope section, in order, with repeats. The Scope section starts at the line "## Scope" and ends at the next line that starts with "## " or at the end of the body. With no Scope section it uses the whole body. The words, as whole words and in any case: lock, locks, mutex, timeout, time limit, deadline, SIGTERM, SIGKILL, kill, kills, killed, cancel, cancels, cancelled, canceled, drain, drains, drained, hang, hangs.
2. A leg with two or more risk words must have a section with the heading "### What ends it" and at least one bullet line ("- ") under it, before the next heading. Without it the pre-flight adds one problem line with the id of the leg, the number of risk words, up to five different words, and the name of the missing heading. The pre-flight then fails as for each other problem, also with the option for the dry run.
3. The section stays in the body of the filed issue. The words inside this section are not counted by risk_words.
4. The docstring at the top of the script describes the check in the style of the text about the probes.
5. In `.agent/sops/onboarding/new-project-issue-authoring.md` add a rule 3e after rule 3d: a leg that changes a wait, a lock, a limit, a retry or a cancel has the section "### What ends it", with one bullet for each of them. Each bullet answers three questions: what ends it, who waits on it, and what happens when it hangs. A bullet "none: REASON" is allowed when the words are there and no behaviour changes. Add an example of one good bullet, and one line for it in the pre-flight checklist of that file.
6. In `.agent/sops/development/dispatch-task-legs-to-pilot.md` add the section to the leg shape and to the rules under it, and one row for the new problem line in the recovery table.

## Tests

A new file, plain text: scripts/nav_dispatch_legs_test.py. CI runs each file in the folder scripts whose name ends with _test.py, with unittest. The name of the script holds hyphens, so load it with importlib. No test calls gh or the network.

- A Scope with two risk words and no section gives the problem line with the id and the words.
- The same leg with the section and one bullet gives no problem. With the heading and no bullet it gives the problem.
- One risk word gives no problem. Two risk words in the Context and none in the Scope give no problem.
- "unlock", "blocked" and "skills" are no risk words. "Timeout" and "SIGTERM" are.
- Risk words inside the section "### What ends it" are not counted.
- A run of the main function with the dry run option on a small task document in a temporary git repository with a ref origin/main returns 2 for a leg with the problem and 0 for a leg without it. The environment of each git command has no GIT_DIR, GIT_WORK_TREE and GIT_INDEX_FILE.

## Acceptance

- [ ] `python3 -m unittest scripts/nav_dispatch_legs_test.py` passes; paste the output into the PR body.
- [ ] Lower the limit from two risk words to one -> the test with one risk word fails
- [ ] Count the words of the whole body in place of the Scope -> the test with the words in the Context fails
- [ ] Accept the heading with no bullet -> the test with no bullet fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A check of the text in the bullets. Legs that are filed already. The spec validator and the judge of the daemon. An option that switches the check off.

---

## Refs

- PR 7219 and issue 7216 (the wrong rule), issue 7222 (its replacement).
- The research report of 12-25 (its facts are in the Context of this document).

---

**Last Updated**: 2026-12-25

## Refs

- T1 → https://github.com/qf-studio/pilot/issues/7232
