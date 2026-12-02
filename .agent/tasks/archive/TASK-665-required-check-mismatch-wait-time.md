# TASK-665: Autopilot required-check mismatch — a wait time before the verdict, so a late summary job does not fail a green pull request

**Status**: ✅ **DONE 2026-12-02 10:45Z — archived.** The box runs v2.331.2 (build metric read at 10:45Z), which holds the fix. Before: ✅ **12-02 10:17Z: RELEASED in v2.331.2** (a hand tag on `8840313b4` after the founder's word "Release that"; the local push gate passed at the second try, the first try failed on the known macOS read test TestMemoryGraphBudgetCountsOnlyFailedReads). `git tag --contains 7f43c39a7` gives v2.331.2. The reporter has the answer on #6647 (https://github.com/qf-studio/pilot/issues/6647#issuecomment-7342256913). **Open: the box runs 2.331.1 at 10:17Z; archive when the build metric shows 2.331.2.** Before: ✅ **12-01 16:23Z: each ticket of this task is merged and reviewed after the merge.** The test for a re-run merged (#6872 → PR#6874, 16:21Z); two mutations each fail the intended test (https://github.com/qf-studio/pilot/pull/6874#issuecomment-7317511261). **Open: a release.** The newest tag v2.331.1 (15:12Z, on the box) is at `db3a90a84` and does not hold the fix `7f43c39a7`. After the release: the answer to the reporter on #6647 with the release number, then the archive. Before: 🚀 **12-01 15:49Z: the test for a re-run is DISPATCHED → [pilot#6872](https://github.com/qf-studio/pilot/issues/6872) (`pilot` + `no-decompose`).** The daemon's review fix merged before it (#6868 → PR#6871, 15:41Z) and is reviewed after the merge, no defect (https://github.com/qf-studio/pilot/pull/6871#issuecomment-7316555957): the Warn line has the `sha` field, and the verdict removes the record of the SHA. Not in a release yet. Before: ✅ **12-01 15:05Z: the fix merged (#6862 → PR#6865, 15:01Z, `7f43c39a7`) and is reviewed after the merge (https://github.com/qf-studio/pilot/pull/6865#issuecomment-7315296700): the tests pass, four mutations each fail the intended test, no defect in the production code.** One gap in the tests: no test covers a mismatch that goes away while the status is still pending (a re-run) and then comes back; the code is correct today. The daemon filed its own review ticket [#6868](https://github.com/qf-studio/pilot/issues/6868) for two minors (a `sha` field in the Warn line; the record of a SHA after the verdict). The test for the gap (step 2 of the route) waits for #6868, because both change the same files. Not in a release yet. Before: 🚀 **The fix ticket is DISPATCHED 2026-12-01 14:31Z → [pilot#6862](https://github.com/qf-studio/pilot/issues/6862) (`pilot` + `no-decompose`).** Nothing is held. Founder go: 12-01 ("Use nav research for the context lookup, then plan and dispatch").
**Created**: 2026-12-01
**Assignee**: Pilot

---

## Context

**Problem**: an outside user reported in [#6647](https://github.com/qf-studio/pilot/issues/6647) that autopilot marks a green pull request as failed. The repository has one required check that is a summary job (`needs:` each other job). GitHub creates that check-run some seconds after the last job completes. In that gap each check-run on the commit is complete and the required name is absent. The method checkRequiredChecks in `internal/autopilot/ci_monitor.go` then returns `CIConfigMismatch` at once. The pull request goes from `waiting_ci` to `failed`, and autopilot does not look at it again. The required check passes seven seconds later.

**Facts from the research (navigator-research, 12-01, main at `0c8c44ed4`)**:

- checkStatus calls checkRequiredChecks. CheckCI, WaitForCI and GetCIStatus call checkStatus. The check before the merge and the check after the merge use the same path, so one change covers both.
- The start lint (ProbeRequiredCheckCoverage) calls requiredCheckMismatch directly. It stays immediate.
- One CIMonitor serves one repository. It keeps maps with the commit SHA as key (discoveredChecks, discoveryStart, noChecksWarned). ClearDiscovery removes the entries of one SHA.
- The config value `ci_checks.discovery_grace_period` has a default of 60 seconds. Its map (discoveryStart) means "no check-run yet" and is removed when a check-run shows, so the map is not fit for this use. The value is.
- CIMonitor has no clock field; it calls time.Now directly. The field CompletedAt of a check-run can be empty, so the time of the first mismatch is the base, not the time of the last job.
- The poll interval is 30 seconds by default (10 seconds fast, 60 seconds idle).
- Three test files expect the mismatch verdict from the monitor at once: `internal/autopilot/gh4646_test.go`, `internal/autopilot/gh4478_ci_checks_leak_test.go`, `internal/autopilot/ci_monitor_test.go`. The full package test takes 47 seconds on the laptop.

**Goal**: a required check that is absent while each other check-run is complete reads as "not created yet" for a wait time. After the wait time the verdict of today comes back, so a real config error still fails the pull request with its clear message.

---

## Known Pitfalls & Patterns

- **LEARNING** (evidence-runner-pastes-nonzero-exit-under-passes-bullet): the evidence runner takes `go build` and `go test` commands only. The ticket has no make or lint bullet.
- **PITFALL** (mem-363, 12-01): a ticket must say what the agent does when a test fails that its change cannot cause. Without that line the repair leaves the scope and the review before the pull request holds the run.
- **PITFALL** (mem-361): before a ticket says what code does, read that code path. The call path and the test files above are read on main.
- **PATTERN** (GH-4646 tests): the mismatch verdict exists for a real config error. The fix delays it; it does not remove it.

---

## Acceptance Criteria

- [ ] The first poll that sees the mismatch for a commit returns `CIPending`.
- [ ] A required check that shows inside the wait time gives the status of that check (success for a passed summary job).
- [ ] A mismatch that stays for the full wait time returns `CIConfigMismatch` with the message of today.
- [ ] Each commit SHA has its own wait time. ClearDiscovery removes it.
- [ ] The start lint stays immediate.

---

## Route

### Phase 1: The fix
- [x] 1. The mismatch verdict waits for the discovery grace time before it fails a pull request (#6862)
- [x] 2. A test for a mismatch that goes away in a re-run and comes back (#6872)

### Phase 2: Close the user issue
- [x] 3. Review the pull request after the merge and post the review comment (needs 1)
- [x] 4. Answer the reporter on issue 6647 with the release that holds the fix (needs 1)

### Waits for you
- [ ] Nothing.

---

## Implementation

### LEG M1 — repo: qf-studio/pilot — title: fix(autopilot): the required-check mismatch waits for the discovery grace time — a summary job that GitHub creates late does not fail a green pull request

probe: present qf-studio/pilot CIMonitor\)[[:space:]]checkRequiredChecks\(
probe: present qf-studio/pilot CIMonitor\)[[:space:]]requiredCheckMismatch\(
probe: present qf-studio/pilot CIMonitor\)[[:space:]]ClearDiscovery\(
probe: absent  qf-studio/pilot mismatchFirstSeen[[:space:]]+map\[

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-665, user issue 6647. A repository has one required check that is a summary job with `needs:` on each other job. GitHub creates the check-run of that job some seconds after the last job completes. In that gap each check-run on the commit is complete and the required name is absent. The method checkRequiredChecks of CIMonitor in `internal/autopilot/ci_monitor.go` calls requiredCheckMismatch and returns CIConfigMismatch at once. The controller then moves the pull request from waiting_ci to failed and does not look at it again, and the required check passes some seconds later.

The call path: CheckCI, WaitForCI and GetCIStatus call checkStatus with the commit SHA. checkStatus calls checkRequiredChecks when the list of required checks is not empty. The check after a merge uses CheckCI too. ProbeRequiredCheckCoverage (the start lint) calls requiredCheckMismatch directly.

CIMonitor keeps maps with the commit SHA as key (discoveredChecks, discoveryStart, noChecksWarned) behind the mutex mu, and ClearDiscovery removes the entries of one SHA. The field ciChecks is never nil after NewCIMonitor, and its DiscoveryGracePeriod has a default of 60 seconds. CIMonitor has no clock field; it calls time.Now directly.

Keep the change small: only the items below. Do not change the controller, the config types or the SDK.

## Scope

1. CIMonitor gets a map from the commit SHA to the time of the first mismatch for that SHA (name it mismatchFirstSeen), a duration field for the wait time (name it mismatchGrace) and a clock field (a function that returns the time; time.Now by default). NewCIMonitor sets the wait time to the DiscoveryGracePeriod of ciChecks after the defaults are applied. Each read and write of the map holds mu.
2. checkStatus passes the commit SHA to checkRequiredChecks. When requiredCheckMismatch reports a mismatch and the wait time is more than zero: the first time for a SHA, record the time of the clock and return CIPending with one Info line that names the missing checks and the wait time that is left. At a later poll, return CIPending while the time since the record is less than the wait time. When the time since the record is the wait time or more, write the Warn line of today and return CIConfigMismatch. With a wait time of zero the behaviour is the behaviour of today.
3. When requiredCheckMismatch reports no mismatch for a SHA, remove the record of that SHA. A mismatch that goes away and comes back starts a new wait time.
4. ClearDiscovery also removes the record of the SHA.
5. requiredCheckMismatch and ProbeRequiredCheckCoverage do not change. The start lint stays immediate.
6. The tests that expect CIConfigMismatch at the first call (in `internal/autopilot/gh4646_test.go`, `internal/autopilot/gh4478_ci_checks_leak_test.go` and `internal/autopilot/ci_monitor_test.go`) set the wait time of their monitor to zero. Do not change what they assert.
7. New tests in a new file ci_monitor_mismatch_grace_test.go in the same package. Each test sets the clock field; no test sleeps. Give each test a name that starts with TestCIMonitor_MismatchGrace. The cases: (a) the first call with a mismatch returns CIPending; (b) a call after the clock moved by less than the wait time returns CIPending; (c) a call after the clock moved by the wait time returns CIConfigMismatch; (d) the required check shows as a passed run inside the wait time: the call returns CISuccess and the record of the SHA is gone; (e) a second SHA that first shows a mismatch after the first SHA reached its verdict returns CIPending; (f) ClearDiscovery for a SHA inside its wait time, then a call for the same SHA after the clock moved past the first wait time, returns CIPending; (g) a wait time of zero returns CIConfigMismatch at the first call.

When a test fails for a reason that this change cannot cause, do not change that test and do not change code outside the scope. Name the test and its output in the PR body.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ -run Mismatch` passes; paste the output into the PR body.
- [ ] `go test -count=1 ./internal/autopilot/` passes; paste the output into the PR body.
- [ ] Return CIConfigMismatch with no look at the record -> case (a) fails.
- [ ] Never remove the record when the mismatch goes away -> case (d) fails.
- [ ] Keep a single time value in place of the map -> case (e) fails.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A new config key. The field CompletedAt of a check-run. A change of the controller or of applyCIOutcome. A revival of a pull request that is already failed. The start lint. Any file other than `internal/autopilot/ci_monitor.go`, the three test files named in item 6 and the new test file.

## Refs

- Navigator TASK-665 in this repo · user issue 6647

---

### LEG M2 — repo: qf-studio/pilot — title: test(autopilot): the required-check mismatch wait — a mismatch that goes away in a re-run and comes back gets a new wait

probe: present qf-studio/pilot CIMonitor\)[[:space:]]clearMismatch\(
probe: present qf-studio/pilot func[[:space:]]TestCIMonitor_MismatchGrace_LateSummaryPassesAndDropsRecord\(
probe: absent  qf-studio/pilot func[[:space:]]TestCIMonitor_MismatchGrace_RerunStartsNewWait\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-665, a follow-up of pull request 6865. The method checkRequiredChecks of CIMonitor in `internal/autopilot/ci_monitor.go` removes the mismatch record of a SHA at four places: at the return for a failed check outside the list, at the return for a status that is not pending, in the branch for "no mismatch" while the status is pending, and at the verdict. The tests in `internal/autopilot/ci_monitor_mismatch_grace_test.go` cover the second and the fourth place only. The review after the merge removed the call in the "no mismatch" branch, and no test failed.

Tests only. Do not change `internal/autopilot/ci_monitor.go`.

## Scope

1. A test TestCIMonitor_MismatchGrace_RerunStartsNewWait in `internal/autopilot/ci_monitor_mismatch_grace_test.go`, with the fixture of that file: each job is complete and the required check is absent (the call returns CIPending); the clock moves by a part of the wait time; one job is in progress again (the call returns CIPending and the record of the SHA is gone); each job is complete again and the required check is absent; the clock moves so that the time since the FIRST mismatch is more than the wait time and the time since the second mismatch is less; the call returns CIPending.
2. A test TestCIMonitor_MismatchGrace_UnlistedFailureDropsRecord in the same file: a mismatch starts the wait; then a check outside the required list is failed and complete (the call returns CIFailure, and the record of the SHA is gone).
3. Add to the fixture only the helpers that these two tests need.

When a test fails for a reason that this change cannot cause, do not change that test and do not change code outside the scope. Name the test and its output in the PR body.

## Acceptance

- [ ] `go test -race -count=1 ./internal/autopilot/ -run MismatchGrace` passes; paste the output into the PR body.
- [ ] Remove the clearMismatch call in the branch for "no mismatch" -> TestCIMonitor_MismatchGrace_RerunStartsNewWait fails.
- [ ] Remove the clearMismatch call at the return for a failed check outside the list -> TestCIMonitor_MismatchGrace_UnlistedFailureDropsRecord fails.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

Any change of production code. Any file other than the test file named above.

## Refs

- Navigator TASK-665 in this repo · pull request 6865 · issue 6862

---

## Out of Scope

- A revival of a pull request that autopilot already marked as failed for this cause. A general revival is a different task.
- A wait time with its own config key. The discovery grace time is the same idea ("GitHub did not create it yet") and has the same default.
- The requests #6776 and #6777 of the same reporter.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Base of the wait time | The completion time of the newest check-run; the time of the first mismatch | The time of the first mismatch | CompletedAt can be empty, and the existing tests build runs without it |
| Length of the wait time | A new config key; the discovery grace time | The discovery grace time (60 s by default) | No new key; one poll interval is 30 s, so the verdict comes at the third poll |
| Place of the change | requiredCheckMismatch; checkRequiredChecks | checkRequiredChecks | The start lint calls requiredCheckMismatch and stays immediate; the check after a merge is covered |
| Time in tests | Sleep; a clock field | A clock field | No test sleeps; the controller of the same package has a clock already |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/autopilot/ -run Mismatch
go test -count=1 ./internal/autopilot/
```

---

## Done

- [x] The ticket is merged and reviewed after the merge.
- [x] A release holds the fix and runs on the box.
- [x] The reporter has an answer on issue 6647 with the release number.

---

## Refs

- User issue [#6647](https://github.com/qf-studio/pilot/issues/6647)
- GH-4646 (the reason for the mismatch verdict) · GH-4478 · GH-5468

---

**Last Updated**: 2026-12-01

## Refs

- M1 → https://github.com/qf-studio/pilot/issues/6862
- M2 → https://github.com/qf-studio/pilot/issues/6872
