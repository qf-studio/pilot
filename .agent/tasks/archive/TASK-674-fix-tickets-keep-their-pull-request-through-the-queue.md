# TASK-674: A fix ticket keeps its pull request through the queue — and a push that fails the same way three times stops

**Status**: ✅ **COMPLETE 12-22 08:20Z, archived: the founder accepts the test evidence (12-21). The proof on the box stays open by observation: a new fix run for a CI failure did not occur up to 12-13.** Before: ⏳ **12-13 13:25Z: no new fix run for a CI failure since GH-625 (daemon log 12-09 17:40Z to 12-13 12:55Z: one line "Reusing branch from autopilot-meta footer", of 12-09 17:46Z). The proof stays half done.** Before: ✅ **12-12 19:23Z: released in v2.337.0 (12-09 15:03Z). The box runs v2.339.0 since 12-12 15:21Z. Box proof, half done (12-09 17:46Z, fix run GH-625): the log shows "Reusing branch from autopilot-meta footer" and "Resolved autopilot-fix worktree base" with the branch of the pull request. Open: a fix run that pushes with success (the push of GH-625 was refused for a correct reason: a person had moved the branch).** Before: ✅ **12-08 20:46Z: the four tickets are merged and reviewed, no defect (PR 6965, 6968, 6970, 6971). Open: the release of 12-09 and the proof on the box with the next fix ticket.** Before: 🚀 **12-08 18:12Z: the storage ticket has its pull request (#6959 → PR#6965, open, CI); the queue ticket #6960 STARTED BESIDE IT at 18:09Z although its text names #6959 as needed first (the two change different directories, and the run of #6959 had ended) — read its pull request with care: it must not add the columns a second time. The six kept workspaces of ticket 6954 are removed (18:10Z, founder word "remove").** Before: 12-08 17:30Z: four tickets dispatched: the row stores the two fix fields ([#6959](https://github.com/qf-studio/pilot/issues/6959)), the queue keeps them ([#6960](https://github.com/qf-studio/pilot/issues/6960), after the first), three identical `infra` failures stop a ticket ([#6961](https://github.com/qf-studio/pilot/issues/6961)), the firewall probe tests ([#6962](https://github.com/qf-studio/pilot/issues/6962)).** Written after two failures of the day (see Context).
**Created**: 2026-12-08
**Assignee**: Navigator session (research and box reads), then Pilot

---

## Context

**Problem**: on 2026-12-08 the pull request 6953 (ticket 6942, parallel runs as the default) failed one CI test. Autopilot closed it and filed the fix ticket 6954 for the same branch. Five runs of the fix ticket ended with the same push error (`hand-over: the base … is not an ancestor of the tip …`), 12 to 40 minutes each; the session closed the ticket during the sixth run and filed a fresh one (6958). Three defects are behind this:

1. **The fix ticket ran from main, not from its pull request.** The handler reads the pull request number and the commit from the footer of a fix ticket and puts them on the task (the fields FromPR and FixFromSHA). The queue does not keep them: `Lifecycle.Begin` does not copy them into the execution row, the row has no column for them, and `buildTaskFromExecution` does not restore them. So each queued fix ticket reaches the runner with both fields empty and starts from the default branch. Box log of each run: "worktree starts from the default branch but origin already has the task branch", base_ref=origin/main. With `run_as_user` the agent then built on the old branch, and the hand-over refused a tip that does not descend from the base of the workspace. Without `run_as_user` the same loss replaces the branch of the pull request by a new start from main with a lease push (not seen today; it follows from the code).
2. **The same push failure ran again and again.** The status of a failed push is `infra`. The dispatcher picks an `infra` ticket again up to 8 times (`dispatcherInfraRepickCap`). The stop for identical failures counts only the status `failed`.
3. **The first CI failure was a test that fails by chance.** `TestRunAsFirewallControlDialKeepsItsLimit` gives each probe 200 ms. The limit includes the start of the mock sudo script. On a loaded runner (the package took 754 s) the start alone is longer, and the probe ends as "did not run" with an empty text. Two more tests of the family have a limit of 300 ms and no warm-up.

**Goal**: a fix ticket continues the branch of its pull request, also after the queue. A ticket whose push fails three times with the same text stops and asks for a person. The firewall probe tests do not depend on the speed of the runner.

---

## Known Pitfalls & Patterns

- **PITFALL** (95%, poller-labels-in-progress-before-dispatcher-claim-wedge): a ticket can keep its in-progress label after a dropped pickup. The stop of step 3 must use the existing escalation path, which sets the label for a person; no new label logic.
- **PITFALL** (95%, terminal-status-without-rearm-probe-kills-operator-recovery): a new stop needs the same way back as the existing one. Step 3 reuses `escalateIdenticalFailureStreak`, which has it.
- **PATTERN** (GH-6233): `ContinueBranchSHA` went through the same three places (the row, `Begin`, `buildTaskFromExecution`). Steps 1 and 2 follow it.

---

## Acceptance Criteria

- [ ] A fix ticket that waits in the queue reaches the runner with the pull request number and the commit of its footer.
- [ ] A ticket whose last three runs ended as `infra` with the same error text is not picked a fourth time; it gets the same escalation as three identical `failed` runs.
- [ ] The three firewall probe tests with a short limit pass 50 times in a row with `-race` on a loaded host.
- [ ] On the box: the next fix ticket of a failed pull request logs "Resolved autopilot-fix worktree base" and pushes.

---

## Route

### Phase 1: The fix ticket keeps its pull request
- [x] 1. The execution row stores the pull request number and the commit of a fix ticket (two new columns) (#6959)
- [x] 2. The queue copies both values into the row and gives them back to the task (#6960, needs 1)

### Phase 2: No endless repeat
- [x] 3. Three runs that end as `infra` with the same error text stop the ticket and ask for a person (#6961)

### Phase 3: The test that fails by chance
- [x] 4. The firewall probe tests warm the mock sudo script and use a limit that a loaded runner can meet (#6962)

### Side tracks
- [x] The kept agent workspaces of ticket 6954 on the box — six removed 12-08 18:10Z on the founder's word (exact names, no live process, no active run of the ticket)
- [ ] A ticket that names an open pull request of a different directory as needed first still starts beside it (seen 12-08 18:09Z, #6960 beside PR#6965): read the dependency rule of the poller, then decide on a ticket

### Waits for you
- [x] The word to remove the kept workspaces of ticket 6954 (given 12-08: "remove")

---

## Implementation

Four tickets. Steps 2, 3 and 4 change `internal/executor` and run one after the other; step 1 changes `internal/memory` only.

### LEG X1 — repo: qf-studio/pilot — title: feat(memory): the execution row stores the pull request and the commit of a fix ticket — two columns, written and read with the row

probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]SaveExecution\(
probe: present qf-studio/pilot ALTER[[:space:]]TABLE[[:space:]]executions[[:space:]]ADD[[:space:]]COLUMN[[:space:]]continue_branch_sha
probe: absent  qf-studio/pilot FixFromSHA[[:space:]]+string[[:space:]]+//[[:space:]]GH

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-674. A fix ticket of autopilot names its pull request and the head commit of that pull request in its footer. The handler puts them on the task (the fields FromPR and FixFromSHA of the executor Task). A task waits in the queue as a row of the table executions (the type Execution in `internal/memory/store.go`). The row has no place for the two values, so they are lost before the run. Seen on a production host on 2026-12-08: a fix ticket ran six times from the default branch and could not push.

The field ContinueBranchSHA went the same way before (GH-6233): a column continue_branch_sha added by an ALTER TABLE line in the migration list, a field of Execution, a place in the insert of SaveExecution, and a place in each select that fills an Execution. Follow that pattern exactly.

This issue adds the storage only. No code of the executor reads or writes the new fields yet; a second issue does that.

## Scope

1. `internal/memory/store.go`: two new fields of Execution, FromPR (int) and FixFromSHA (string), each with a comment that names its use. Two ALTER TABLE lines in the migration list: from_pr INTEGER and fix_from_sha TEXT.
2. SaveExecution writes both. Each select that fills an Execution reads both with COALESCE (0 and the empty text for an old row). Search for each query that reads continue_branch_sha and give it the two columns too; the queue reader named in the comment near "continue_branch_sha and inherited_head were missing" is one of them.
3. Tests in the package internal/memory, table-driven: a round trip of a row with FromPR 6953 and a 40-character FixFromSHA through SaveExecution and each reader that returns an Execution (the reader by ID, the queue reader); a row with neither gives 0 and the empty text; a database made before this change (create the table with no new column, then open the store) gets the columns and reads old rows with no error.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/memory/` passes; paste the output into the PR body.
- [ ] Leave from_pr out of the queue reader -> the round trip test of the queue reader fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

Each file of the package internal/executor. The handler. The dashboard. An index for the new columns.

## Refs

- Navigator TASK-674 in this repo

---

### LEG X2 — repo: qf-studio/pilot — title: fix(executor): a fix ticket that waits in the queue keeps its pull request and its commit — the run continues the branch of the pull request, not the default branch

probe: present qf-studio/pilot func[[:space:]]buildTaskFromExecution\(exec
probe: present qf-studio/pilot func[[:space:]]\(l[[:space:]]\*ExecutionLifecycle\)[[:space:]]Begin\(
probe: present qf-studio/pilot func[[:space:]]\(r[[:space:]]\*Runner\)[[:space:]]recordReplaceableBranchHead\(
probe: absent  qf-studio/pilot func[[:space:]]TestBuildTaskFromExecution_KeepsFixFiel[d]s\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{X1}} merged first (the two fields of the execution row).

Navigator TASK-674. The handler of a GitHub ticket reads the footer of a fix ticket and sets FromPR and FixFromSHA on the task. The runner uses them: with both set it starts the worktree from the head of the pull request branch (ResolveFixContinuationBaseRef) and can replace the remote head with a lease. Between the two, the task waits in the queue: Begin in `internal/executor/lifecycle.go` builds the execution row, and buildTaskFromExecution in `internal/executor/dispatcher.go` builds the task of the worker from the row. Begin copies ContinueBranchSHA (GH-6233) and not the two fix fields; buildTaskFromExecution restores ContinueBranchSHA and the inherited head and not the two fix fields.

Result, seen on a production host on 2026-12-08: each of six runs of a fix ticket logged "worktree starts from the default branch but origin already has the task branch" (recordReplaceableBranchHead returns early only when FromPR or FixFromSHA is set, so both were empty), started from the default branch, and failed at the push. No line "Resolved autopilot-fix worktree base" was in the log.

What must not happen: a task that is no fix ticket gets a value in one of the fields; a hold continuation (ContinueBranchSHA) changes its behaviour.

## Scope

1. `internal/executor/lifecycle.go`, Begin: copy task.FromPR and task.FixFromSHA into the row, beside ContinueBranchSHA.
2. `internal/executor/dispatcher.go`, buildTaskFromExecution: restore both from the row.
3. Search the package for each other place that builds a Task from an Execution or an Execution from a Task (a re-queue, a retry row, a recovery at the daemon start) and treat the two fields as ContinueBranchSHA is treated there. Name each place in the PR body, also the ones that need no change.
4. Tests, table-driven, test name TestBuildTaskFromExecution_KeepsFixFields: Begin with a task, read the row from a test store, buildTaskFromExecution; cases: a fix ticket (FromPR 6953, a 40-character FixFromSHA) keeps both; a plain task has 0 and the empty text; a hold continuation keeps ContinueBranchSHA and has no fix field.
5. One test at the runner or worker level: a queued fix ticket reaches the point of the worktree base decision with both fields set (assert on the task that the backend double receives, or on the base ref that the worktree code is asked for). A test double for Backend.Execute in this test must record its arguments (the CI check "Check Argument-Discarding Mocks" refuses a double that discards them).

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'TestBuildTaskFromExecution|FixFields|FixContinuation'` passes; paste the output into the PR body.
- [ ] Remove the copy in Begin -> TestBuildTaskFromExecution_KeepsFixFields fails
- [ ] Remove the restore in buildTaskFromExecution -> TestBuildTaskFromExecution_KeepsFixFields fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The hand-over check (checkHandOverTip stays as it is: it must refuse history that does not build on the base of the workspace). The handler and the footer format. The lease push. The package internal/memory.

## Refs

- Navigator TASK-674 in this repo

---

### LEG X3 — repo: qf-studio/pilot — title: fix(executor): three runs that end as infra with the same error stop the ticket — the identical-failure stop also counts the status infra

probe: present qf-studio/pilot func[[:space:]]\(d[[:space:]]\*Dispatcher\)[[:space:]]priorClaimsHadIdenticalFailureStreak\(
probe: present qf-studio/pilot func[[:space:]]\(d[[:space:]]\*Dispatcher\)[[:space:]]escalateIdenticalFailureStreak\(
probe: present qf-studio/pilot const[[:space:]]dispatcherInfraRepickCap[[:space:]]=
probe: absent  qf-studio/pilot func[[:space:]]TestDispatcher_IdenticalInfraStrea[k]

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-674. A run whose push fails ends with the status infra ("push failed" is in infraErrorSignatures in `internal/executor/runner.go`). The dispatcher in `internal/executor/dispatcher.go` picks such a ticket again, up to dispatcherInfraRepickCap times (8), because a failure of the infrastructure is often gone at the next run. The stop for a ticket that fails the same way again and again (priorClaimsHadIdenticalFailureStreak, then escalateIdenticalFailureStreak) counts only rows with the status failed.

Seen on a production host on 2026-12-08: five runs of one ticket, 12 to 40 minutes each, ended as infra with the same error rule ("push failed after 3 attempt(s): hand-over: the base A is not an ancestor of the tip B"). The cause was a defect of the daemon, not of the network; no later run could pass.

The error texts of two such runs are not equal as strings: commit IDs, a workspace path and a time differ. So the compare for infra rows must ignore the parts that change.

## Scope

1. A function that makes the compare key of an error text: each run of 7 or more hexadecimal characters becomes one fixed mark, each run of digits becomes one fixed mark, and a path below the temporary directory or below a workspace directory becomes one fixed mark. Keep it small and pure; a table test pins it with the two real texts above (two different pairs of commit IDs give the same key) and with two different rules (a different key).
2. The dispatcher: when the last consecutiveIdenticalFailureThreshold rows of the ticket (the same task ID and project, newest first) all have the status infra and the same compare key, the ticket is not picked again; it goes to escalateIdenticalFailureStreak with the text of the newest row. Put the check where the infra re-pick is decided, before the count against dispatcherInfraRepickCap. A row with a different status between them breaks the streak. The existing rule for the status failed keeps its exact string compare.
3. The stop reason that a person reads says "the same infrastructure failure N times" and holds the newest error text.
4. Tests, table-driven, test names that begin with TestDispatcher_IdenticalInfraStreak: three infra rows with the same rule and different commit IDs stop the ticket (the escalation is called one time, no new run starts); two such rows do not; three infra rows with three different rules do not; infra, failed, infra does not; three failed rows with the same text still stop through the old rule.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'IdenticalInfraStreak|IdenticalFailure'` passes; paste the output into the PR body.
- [ ] Compare the full error strings -> the case with different commit IDs fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The value of dispatcherInfraRepickCap. The list infraErrorSignatures. The removal of kept agent workspaces. Labels (the escalation function sets what it sets today).

## Refs

- Navigator TASK-674 in this repo

---

### LEG X4 — repo: qf-studio/pilot — title: test(executor): the firewall probe tests with a short limit do not depend on the speed of the runner — the mock sudo is warm before the preflight and the limit is 1.5 seconds

probe: present qf-studio/pilot func[[:space:]]TestRunAsFirewallControlDialKeepsItsLimit\(
probe: present qf-studio/pilot func[[:space:]]warmMockSudo\(t
probe: present qf-studio/pilot func[[:space:]]runFirewallPreflight\(t
probe: absent  qf-studio/pilot func[[:space:]]warmFirewallMoc[k]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-674. The test TestRunAsFirewallControlDialKeepsItsLimit in `internal/executor/agent_firewall_test.go` failed in CI on 2026-12-08 on a pull request that does not touch its code: "firewall probe: the probe of the metadata address 127.0.0.1:35627 did not run as the agent user", with an empty probe text. The package took 754 seconds in that job.

Cause: the test sets runAsDialTimeout to 200 milliseconds. In agentDialAs (`internal/executor/agent_command.go`) that limit covers the whole run of the probe command: the start of the mock sudo script, its first lines and the connection. When the limit ends before the script prints its start line, probeTimeLimitResult sees no start line and gives "did not run", not "no answer". The first run of a new script takes up to a second on a loaded host; the helper warmMockSudo exists for this (GH-6530), and some tests of the family call it. This test does not: its mock is made inside runFirewallPreflight. TestRunAsFirewallMetadataTimeoutPasses and TestRunAsFirewallGatewayTimeoutRefuses have a limit of 300 milliseconds and the same weak point.

What the test must still catch: the control connection has its own limit (runAsControlDialTimeout, 3 seconds). When the control dial uses runAsDialTimeout instead, the test must fail.

## Scope

1. `internal/executor/agent_firewall_test.go`, runFirewallPreflight: after the mock sudo is made and before the preflight runs, run the mock one time outside each measured limit (a call of warmMockSudo, or a small helper of its own when the mock of this function needs different arguments to exit at once). Each test that goes through runFirewallPreflight is then warm.
2. TestRunAsFirewallControlDialKeepsItsLimit: runAsDialTimeout becomes 1500 milliseconds and the slow branch of the mock for the control connection sleeps 2 seconds (above 1.5, below the 3 seconds of the control limit). Update the comment with the three numbers and the reason.
3. TestRunAsFirewallMetadataTimeoutPasses and TestRunAsFirewallGatewayTimeoutRefuses: the same warm-up; raise the limit to 1500 milliseconds when the slow branch of their mock is longer than that (read the mock: it must stay above the limit, or the test proves nothing).
4. Search the file for each other test that sets runAsDialTimeout below one second and treat it the same way. Name each one in the PR body with its old and new limit and the seconds that the change adds to the run of the file.
5. No change of a file that is not a test.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=20 ./internal/executor/ -run 'TestRunAsFirewall'` passes; paste the last lines of the output into the PR body.
- [ ] In `internal/executor/agent_command.go`, give the control dial the limit runAsDialTimeout -> TestRunAsFirewallControlDialKeepsItsLimit fails (run this mutation, paste the failed line, then restore the file)
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

Each file that is not a test. The limits of production code. The other causes that pull request 6934 repaired.

## Refs

- Navigator TASK-674 in this repo

---

## Out of Scope

- A second base for the hand-over check. With the two fields kept, the fix run starts from the branch of its pull request and the check holds.
- The reason why the agent built on the old branch in a workspace that started from main (not read; it is gone with steps 1 and 2).
- A lower value of the infra re-pick cap.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| How a fix run as the agent user pushes again | A second accepted base in the hand-over check; keep the fix fields through the queue | Keep the fields | The comments of the runner say a fix continues the pull request; the loss in the queue is the defect; the security check stays strict |
| Compare of infra errors | The full string; a key with commit IDs, numbers and paths removed | The key | Two runs of the same failure never have the same commit IDs |
| Where the warm-up of the mock sudo goes | In each test; in the shared helper | The shared helper | A new test of the family is warm with no extra line |
| Storage and use of the fix fields | One ticket; two tickets | Two | The row change with its migration and the executor change together pass one hour |

---

## Verify

```bash
go test -race -count=1 ./internal/memory/
go test -race -count=1 ./internal/executor/ -run 'TestBuildTaskFromExecution|IdenticalInfraStreak'
go test -race -count=20 ./internal/executor/ -run 'TestRunAsFirewall'
```

---

## Done

- [x] The four tickets are merged and reviewed
- [ ] A release holds them and the box runs it
- [ ] The next fix ticket of a failed pull request on the box logs "Resolved autopilot-fix worktree base" and pushes

---

## Refs

- Research of 2026-12-08 (session report): the path of a fix ticket from the handler to the runner; the retry rule of the status infra; the probe limit of the firewall tests
- Box reads of 2026-12-08 17:23Z and 17:27Z (read-only): the six rows of ticket 6954 and the base line of each run
- Pull requests 6953 (closed), 6934 (the earlier repair of the firewall tests); tickets 6942, 6954, 6958

---

**Last Updated**: 2026-12-08

## Refs

- X1 → https://github.com/qf-studio/pilot/issues/6959
- X2 → https://github.com/qf-studio/pilot/issues/6960
- X3 → https://github.com/qf-studio/pilot/issues/6961
- X4 → https://github.com/qf-studio/pilot/issues/6962
