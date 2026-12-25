# TASK-698: A ticket names what ends each wait, lock and limit — a check before the dispatch, and an experiment for a ticket question in Pilot

**Status**: ✅ **COMPLETE, archived 12-25 13:15Z. The script for the question (#7235, [PR 7238](https://github.com/qf-studio/pilot/pull/7238), 12:55Z) and the set-up wizard (#7236, [PR 7239](https://github.com/qf-studio/pilot/pull/7239), 12:49Z) are merged and reviewed after the merge; both wait for the next release (the script needs none). Proof: all seven mutations of the two tickets make a test fail; a real run with the program claude on macOS gave two answers in 28 seconds, and a SIGTERM left no process and no folder. PR 7239: no important finding. KNOWN LIMITS of the script (session decision, no ticket): (1) the export honors `export-ignore` of `.gitattributes`, so such files are missing with no warning; no local checkout uses it on 12-25; (2) a run under `nohup` still ends at SIGHUP, with a message; (3) a leg that depends on a leg that is not merged is judged against code without that change (SOP § 2b).** Before: 🚀 **12-25: #7232 is merged ([PR 7234](https://github.com/qf-studio/pilot/pull/7234), 11:17Z), reviewed after the merge, no fault. Founder decision (12-25): no step in the daemon; the planning session asks the question before each dispatch. Two tickets dispatched (`pilot` + `no-decompose`): [pilot#7235](https://github.com/qf-studio/pilot/issues/7235) the script for the question, [pilot#7236](https://github.com/qf-studio/pilot/issues/7236) the set-up wizard (two faults that the experiment found). First use of the question, on these two tickets: four gaps in the script ticket (a SIGTERM left a model call with no end, waiting legs started after a stop, a login error was hidden, the Bedrock variables were removed), repaired before the dispatch; none in the wizard ticket.** Before: 🔎 **12-25 10:40Z: the check is dispatched as [pilot#7232](https://github.com/qf-studio/pilot/issues/7232) (`pilot` + `no-decompose`). The experiment is done, the bar is NOT met: 6 of 7 known ticket faults found (bar 4), but 3 of 10 clean tickets with a false alarm (bar 2). No report was wrong; the extra ones are true and not worth a change. Report: `.agent/system/bench/ticket_question_experiment_2026-12.md`. No step in the daemon. Waits for the founder: the question as a tool of the planning session.** Before: 📝 12-25: planned after one research pass.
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

- [x] The dry run of the dispatch script refuses a leg that has two or more risk words in its Scope and no section on what ends each wait.
- [x] A leg with no such words is filed as today, with no new work.
- [x] The section is part of the filed issue, so Pilot and its review read it.
- [x] The experiment gives a number for found ticket faults and for false alarms, and a written decision: build it or drop it.

---

## Route

### Phase 1: The check before the dispatch
- [x] 1. The dispatch script asks for a section on what ends each wait, lock and limit, and the authoring rules explain it. (#7232)

### Phase 2: The experiment
- [x] 2. A separate question about the ticket runs on old tickets with known faults and on clean tickets, three times each, and changes nothing. (operator)
- [x] 3. The result goes to the founder: build the question into Pilot, or drop it. (operator, needs 2)

### Phase 3: The question as a tool of the planning
- [x] 4. A script asks the question for each ticket before the dispatch, and the session reads the answer. (#7235, needs 3)

### Side tracks
- [x] The set-up wizard finishes a source with "Continue without validation" and forgets a refused token with "Skip". (#7236)

### Waits for you
- [x] Dispatch of the check, and the go for the experiment.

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

- [x] The check is on main, and CI runs its tests.
- [x] The next dispatched leg with risk words has the section.
- [x] The result of the experiment is in `.agent/system/bench/`, and the decision is recorded here.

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

### LEG T2 — repo: qf-studio/pilot — title: feat(scripts): a script asks a model if a rule of a ticket causes a new fault — one call per leg before the dispatch, and the answer is for the writer only

probe: present qf-studio/pilot ^def[[:space:]]parse_legs\(
probe: present qf-studio/pilot ^def[[:space:]]risk_words\(
probe: present qf-studio/pilot Does[[:space:]]a[[:space:]]rule[[:space:]]of[[:space:]]this[[:space:]]ticket|does[[:space:]]a[[:space:]]rule[[:space:]]of[[:space:]]this[[:space:]]ticket
probe: absent  qf-studio/pilot ^def[[:space:]]ask_leg\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-698. An experiment of 12-25 (`.agent/system/bench/ticket_question_experiment_2026-12.md`) asked a model one question about 17 old tickets before their code existed: does a rule of the ticket cause a new fault? It found 6 of 7 known faults. It also reports true points that are not worth a change, on 3 of 10 good tickets, so no automatic step uses it. The founder decided on 12-25: the planning session asks the question before each dispatch, and a person or the session reads the answer.

## Scope

1. A new script, plain text: scripts/nav-ticket-question.py. Arguments as in `scripts/nav-dispatch-legs.py`: the task document, one or more --checkout owner/repo=path, and --only with leg ids. More options: --model (default claude-opus-5-6) and --timeout in seconds (default 300, for one call). It loads parse_legs from `scripts/nav-dispatch-legs.py` with importlib and does not copy it.
2. For each leg it makes a temporary folder, exports origin/main of the checkout of the leg into it with git archive, and removes CLAUDE.md, the folder .claude and the file .mcp.json from the export. The export holds no git history. Legs of one repository share one export. The folder is removed at the end, also after an error, SIGINT (Ctrl-C), SIGTERM or SIGHUP.
3. A function ask_leg runs the program claude one time for a leg, in the export folder, with the title and the body of the leg on stdin and these arguments: -p, --model, --system-prompt with the question, --tools and --allowedTools with Read,Grep,Glob, --setting-sources with an empty value, --strict-mcp-config, --disable-slash-commands, --no-session-persistence, --output-format text. The environment of the call has no variable whose name starts with GIT_ or CLAUDE, with these exceptions, which the login can need: CLAUDE_CONFIG_DIR, CLAUDE_CODE_OAUTH_TOKEN, and each name that starts with CLAUDE_CODE_USE_ or CLAUDE_CODE_SKIP_ (Bedrock, Vertex).
4. The question is the text in the section "The question" of `.agent/system/bench/ticket_question_experiment_2026-12.md`, copied word for word into a constant of the script. Do not change its words: the result of the experiment holds for this text only. A comment names the source file.
5. Up to four legs are asked at the same time. The output has one block for each leg, in the order of the document: the id and the title, then the answer of the model, unchanged.
6. The exit code is 0 when each leg has an answer, also when an answer reports a fault: the script does not judge. It is 1 when a call failed, reached its limit or gave an empty answer; the block of that leg then says which, with the exit code, the last 300 characters of the error output and the last 300 characters of the standard output: the program writes a login error to the standard output. The other legs still get their answers. It is 2 for a wrong argument or a leg with no checkout.
7. The script writes nothing into the task document and calls neither gh nor the network by itself.
8. In `.agent/sops/development/dispatch-task-legs-to-pilot.md` add a step between the dry run and the filing: run the script; for each reported fault decide one of three: repair the text of the leg, name the effect under "Out of scope" with its reason, or drop it as not worth a change; ask again only after a change of a rule. Say that the script does not decide, and that about one good ticket of three gets a remark that is not worth a change. In `CLAUDE.md` add the script to point 4 of the session checklist, in a few words.

### What ends it
- The call of the model: it ends when the program exits or after --timeout (300 seconds); then the script kills the process group of the call. The person at the terminal waits for it. A call that hangs gives the failure block of its leg and the exit code 1, and the other legs are not stopped.
- The wait for up to four calls: it ends when each call has ended, by the limit above. A leg that waits for a free place starts only while the script is not stopped.
- A stop of the script by SIGINT, SIGTERM or SIGHUP: no new call starts, the process group of each call that runs is killed, the temporary folder is removed, and the script exits with 128 plus the number of the signal. After a SIGKILL of the script nothing cleans up; that is accepted.

## Tests

A new file, plain text: scripts/nav_ticket_question_test.py, run by CI with unittest like the other files there. No test calls the real program claude: a small shell script with the name claude in a temporary folder at the front of PATH takes its place and records its arguments, its stdin, its environment and its folder.

- Two legs in a temporary git repository with a ref origin/main: two blocks in the order of the document, also when the second answer comes first; the exit code is 0 when the answer holds a fault.
- The fake program sees the export of origin/main with no folder .git, no CLAUDE.md, no .claude, and not a file that is only in the working tree.
- The arguments hold each option of point 3, and the environment has no variable GIT_DIR and no CLAUDECODE.
- A fake program that sleeps with a child process and a limit of one second: the leg gets its failure block, the exit code is 1, the child is gone, and the other leg has its answer.
- An exit code of the fake program that is not 0, with its reason only on the standard output: the failure block holds the reason. An empty answer: failure block. The exit code is 1 in both cases.
- SIGTERM to the script with six legs and fake programs that sleep: the script ends in a short time, no fake program and no child of it is left, legs five and six never started, and the temporary folder is gone.
- The variables CLAUDE_CODE_USE_BEDROCK and CLAUDE_CONFIG_DIR reach the fake program.
- The temporary folder is gone after a normal run and after a failed one.
- The constant of the script is equal to the text in the section "The question" of the report.

## Acceptance

- [ ] `python3 -m unittest scripts/nav_ticket_question_test.py` passes; paste the output into the PR body.
- [ ] Kill only the program and not its process group at the limit -> the test with the child process fails
- [ ] Handle only SIGINT and not SIGTERM -> the test with SIGTERM fails
- [ ] Export the working tree in place of origin/main -> the test of the export fails
- [ ] Return 1 when an answer holds a fault -> the test of the exit code fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A step in the daemon or in CI. A change of the pre-flight of `scripts/nav-dispatch-legs.py`. A score or a filter of the answers. A run against tickets that are filed already.

### LEG W1 — repo: qf-studio/pilot — title: fix(onboard): "Continue without validation" finishes the set-up of the ticket source, and "Skip" keeps the config as it was

probe: present qf-studio/pilot ^func[[:space:]]handleValidationFailure\(
probe: present qf-studio/pilot Continuing[[:space:]]without[[:space:]]validation"
probe: absent  qf-studio/pilot ^type[[:space:]]validationChoice[[:space:]]

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

The first-run wizard `pilot onboard` tests the credentials of a ticket source (`cmd/pilot/onboard_ticket.go`). When the test fails, handleValidationFailure offers three choices. Since GH-6796 the test of a GitHub token is a real API call, so a user with a good token and no network now reaches this menu. Two of its choices are wrong:

- "2 Continue without validation" prints "Continuing without validation" and returns nil. Each caller returns that value at once, so the questions for the repository and the label are not asked, polling is not set and Enabled stays false. The source is off, and the user gets no hint.
- "3 Skip" returns nil too, but the credentials are already in the config of the state, and `cmd/pilot/onboard.go` saves that config at the end. For GitHub, resolveGitHubToken then prefers the refused token of the config over a good GITHUB_TOKEN or the login of the gh program. When the source had a good token before, it is lost.

The seven sources share this function: GitHub, Linear, Jira, GitLab, Azure DevOps, Asana and Plane. The Slack and Telegram steps in `cmd/pilot/onboard_notify.go` do it right: "Continue anyway" goes on, and "no" changes nothing.

## Scope

1. handleValidationFailure returns the choice of the user and starts nothing itself: a small type validationChoice with three values, retry, proceed and skip. An empty line, an unknown answer and the end of the input are skip, as today. The texts of the menu stay as they are.
2. Each of the seven set-up functions acts on the choice:
   - retry: put the config of this source back as it was before this set-up, then run the set-up again.
   - proceed: go on with the questions after the test exactly as after a good test, and enable the source. The last line says that the connection was not tested, for example "✓ GitHub Issues configured (connection not tested)".
   - skip: put the config of this source back as it was before this set-up, and return nil.
3. "As it was before" is a copy of the config of the source from the start of the set-up function, before a default config is made: nil stays nil. The copy must not share a pointer, a slice or a map that the set-up function changes (Polling, ProjectIDs). One helper for all seven functions when that is simple. An early exit before the test ("Skipped - no token provided" and its like) puts the config back in the same way.
4. Asana with proceed: there is no list of workspaces, so only the question for the workspace id follows, with its rules of today.
5. Plane with proceed asks for the project pairing as after a good test. No text prints a credential; keep the mask of the Plane step.
6. No change of the tests of the connections, of the order of the questions, or of the Slack and Telegram steps.

## Tests

In `cmd/pilot/onboard_test.go`, table-driven, with the reader input of the present wizard tests, a server from httptest that answers 401 for GitHub, and package variables that are put back after the test. Use the fake tokens of `internal/testutil/tokens.go`. Where the connection test of a source is a stub that only an empty value fails, make it a package variable so that a test can let it fail.

- For each of the seven sources, choice 2: the source is enabled with polling on, the answers after the menu are in the config, and the output says that the connection was not tested.
- For each of the seven sources, choice 3 and the end of the input: the config of the source is deeply equal to the one before, one time from nil and one time from a config with an older credential.
- Choice 1 and then a good credential: the new credential is in the config, and nothing of the first try is left.
- The case "failed connection test then skip" of `cmd/pilot/onboard_plane_test.go` passes; change it only where it asserts that the refused key stays in the config.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ -run 'Onboard|ValidateGitHubConn|ValidationFailure'` passes; paste the output into the PR body.
- [ ] Return from the GitHub set-up at choice 2 -> its case of the test for choice 2 fails
- [ ] Keep the credentials in the config at choice 3 -> the test for choice 3 fails
- [ ] Share the Polling pointer between the copy and the config -> the test for choice 3 from an older config fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

Real connection tests for the sources that have a stub. The text for a rate limit of the GitHub API during the test. The Slack and Telegram steps. The order of the token sources in resolveGitHubToken.

---

## Refs

- PR 7219 and issue 7216 (the wrong rule), issue 7222 (its replacement).
- The research report of 12-25 (its facts are in the Context of this document).

---

**Last Updated**: 2026-12-25

## Refs

- T1 → https://github.com/qf-studio/pilot/issues/7232
- T2 → https://github.com/qf-studio/pilot/issues/7235
- W1 → https://github.com/qf-studio/pilot/issues/7236
