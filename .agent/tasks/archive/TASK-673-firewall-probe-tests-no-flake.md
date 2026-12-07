# TASK-673: The tests of the firewall probe do not fail by chance in CI

**Status**: ✅ **12-07 12:40Z: DONE AND ARCHIVED.** The ticket merged (#6930 → PR#6934, 12:31Z, `24c79c8de`) and is reviewed after the merge (https://github.com/qf-studio/pilot/pull/6934#issuecomment-7482205178): no defect; the family tests pass with the race detector; two mutations each fail only the intended test. The cause of the two CI failures stays not proven: when a test of this family fails again in CI, read the message for "(probe start error:". Not in a release yet (the train of 12-07 15:00Z). Before: 🚀 **The ticket is DISPATCHED 2026-12-07 11:28Z → [pilot#6930](https://github.com/qf-studio/pilot/issues/6930) (`pilot` + `no-decompose`).** It runs after the daemon's own ticket #6929 (review points of PR 6925), which changes the same folder. Planned 2026-12-07. Founder go: 12-07 ("3. yes" on the question for a ticket). One ticket.
**Created**: 2026-12-07
**Assignee**: Pilot

---

## Context

**Problem**: two tests of the firewall probe of `run_as_user` failed in GitHub CI, each one time, each on a pull request that changed only docs, and each passed on a second run of the job:

- 2026-12-02: `TestRunAsFirewallPassedResultKeptForSameLiveListenerOnly` (no output kept).
- 2026-12-04 (run 47360377410, first attempt): `TestRunAsFirewallControlDialKeepsItsLimit` failed after 0.00 s with "firewall probe: the agent user cannot connect to a control listener on 127.0.0.1, the probe tool (bash /dev/tcp) does not work".

A failed `test` job on a docs pull request costs 15 to 25 minutes and a hand step (the second run). The same failure on a code pull request starts the CI fix path of the daemon for a fault that the change did not make.

**What the code read of 12-07 shows** (40 tests with the name prefix TestRunAsFirewall in `internal/executor`; none runs in parallel; the package variables are restored after each test):

- The tests run a real bash. The helper mockSudoAgent (`internal/executor/agent_workspace_test.go`) writes a script with the name sudo into a temp directory and puts it first in the search path; the probe then runs through it against real listeners on 127.0.0.1.
- The control dial has a limit of 3 s. A failure after 0.00 s is therefore no timeout: the dial ended at once with a result other than "connected".
- agentDialAs (`internal/executor/agent_command.go`) gives the result agentDialNotRun for each start error and drops the error text.

**Cause: not proven.** 600 local runs of four tests of the family gave no failure. Two causes fit the facts:

1. **A port number is used two times.** The helper loopbackPort (with the argument false) opens a listener, reads its port and closes it. The test puts that number into a rule of the mock script ("refuse this port"). The preflight then opens its control listener on a new port that the kernel selects. When the kernel gives the same number, the mock refuses the control dial, and the check fails at once.
2. **The mock script cannot start.** The script is written and started directly after. While a different goroutine of the test binary starts a process, the child can hold the write handle of the file for a moment, and the start fails with "text file busy". agentDialAs reports that as "the probe tool does not work".

**Goal**: neither cause can fail a test, and the next failure of this kind names its cause in the test output.

---

## Known Pitfalls & Patterns

- **PITFALL** (mem-357): a mutation that fails the right test one time does not prove a test free of timing. → The ticket asks for a test that forces each of the two causes, not for a count of green runs.
- **PITFALL** (mem-363): say what the agent does when a test fails that its change cannot cause.
- **PITFALL** (12-04, the hold of pull request 6925): a failed CI check on a pull request with more than 200 production lines gets no fix ticket from the daemon. → The ticket is small and adds no backend double.
- **PATTERN**: the live listener tests (`internal/executor/agent_firewall_live_test.go`) replace the dial functions and restore them after the test. They are the model for an injection point.

---

## Acceptance Criteria

- [x] A start error of the probe process is in the failure text of the preflight.
- [x] The control listener of a test never gets a port number that the test reserved for a rule.
- [x] The mock script is ready to start before a test uses it.
- [x] The production behaviour of the probe has no change other than the added error text.

---

## Route

### Phase 1: The tests
- [x] 1. The firewall probe tests cannot fail from a reused port number or from a mock script that is not ready, and a start error shows its text (#6930)

### Phase 2: Close
- [x] 2. Review the pull request after the merge and post the review comment (needs 1)

### Waits for you
- [x] Nothing.

---

## Implementation

### LEG F1 — repo: qf-studio/pilot — title: fix(executor): the firewall probe tests cannot fail from a reused port number or a mock script that is not ready — a start error of the probe shows its text

probe: present qf-studio/pilot func[[:space:]]mockSudoAgent\(
probe: present qf-studio/pilot func[[:space:]]loopbackPort\(
probe: present qf-studio/pilot func[[:space:]]agentDialAs\(
probe: absent  qf-studio/pilot runAsControlListe[n][[:space:]]=

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-673. The preflight of run_as_user has a firewall probe: checkRunAsFirewall in `internal/executor/agent_command.go` opens a control listener on 127.0.0.1 with a port that the kernel selects, and agentDialAs connects to it as the agent user through bash. 40 tests with the name prefix TestRunAsFirewall cover it (`internal/executor/agent_firewall_test.go` and `internal/executor/agent_firewall_live_test.go`). They use a real bash through the helper mockSudoAgent in `internal/executor/agent_workspace_test.go`, which writes a script with the name sudo into a temp directory.

Two of these tests failed one time each in CI on pull requests with no code change, and passed on the second run: TestRunAsFirewallPassedResultKeptForSameLiveListenerOnly, and TestRunAsFirewallControlDialKeepsItsLimit (after 0.00 s, with the text "the agent user cannot connect to a control listener on 127.0.0.1, the probe tool (bash /dev/tcp) does not work"). The cause is not proven; 600 local runs gave no failure. Two causes fit:

- The helper loopbackPort with the argument false opens a listener, reads its port and closes it. The test uses that number in a rule of the mock script (for example through rejectPort). The control listener of the preflight can get the same number from the kernel; the mock then refuses the control dial.
- The mock script is written and started directly after. When a different goroutine of the test binary starts a process at that moment, the start of the script can fail with "text file busy". agentDialAs returns agentDialNotRun for each start error and drops the error text, so the failure reads as a probe tool that does not work.

Keep the change small: only the items below.

## Scope

1. agentDialAs keeps the start error. Give the caller the error text for the result agentDialNotRun (a second return value, or a field of a small result struct; select the smaller change). checkRunAsFirewall and each other caller put that text into the failure message of the check, after the present text, in the form "(probe start error: TEXT)", cut to 200 characters. With no start error the messages are equal to the messages of today. No other production behaviour changes: the results, the limits and the kept result stay as they are.
2. A package variable for the listen call of the control listener, with the name runAsControlListen, used by checkRunAsFirewall; its default is the listen call of today. It is the injection point for tests, in the style of runAsAgentDial.
3. Tests reserve ports through one helper. A port number that a test took from loopbackPort (open or closed) is recorded for that test. The test helper that prepares the preflight sets runAsControlListen to a function that listens again when the kernel gives a recorded number (close the listener and listen again, up to 20 times, then fail the test with a clear message). It restores the variable after the test.
4. mockSudoAgent makes the script ready before it returns: write the file, close it, then start it one time with the argument true (the script runs its arguments) and try again for up to 2 seconds while the start fails with the error for a busy text file. When it still fails, the helper fails the test with that error. This check must not leave a line in the log file that the tests count (clear the log after it, or make the script skip the log for this one call).
5. New tests, each named with the prefix TestRunAsFirewall:
   - a control listener that would get a reserved number: with a listen stub that gives a reserved number on the first call and a free one on the second, the helper of item 3 gives the preflight the second one, and the preflight passes;
   - a start error is visible: call agentDialAs with settings whose sudo is a path that does not exist, and check that the result is agentDialNotRun and that the returned error text is not empty; then check through the preflight that the failure message holds "(probe start error:";
   - the log count of mockSudoAgent is zero directly after the helper returns.
6. Do not move the 40 tests to stubs, and do not change what they assert.

When a test fails for a reason that this change cannot cause, do not change that test and do not change code outside the scope. Name the test and its output in the PR body.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run TestRunAsFirewall` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run TestRunAsUser` passes; paste the output into the PR body.
- [ ] Make the helper of item 3 return the first listener with no check -> the new test for a reserved number fails.
- [ ] Drop the error text in agentDialAs -> the new test for a visible start error fails.
- [ ] The PR body says that the cause of the two CI failures is not proven, and which of the two causes each item closes.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The firewall rules and the host script. The limits of the dials. The kept result of the preflight. A move of the tests to stubs. Each test outside the family, except a shared helper that the items name. Any file outside `internal/executor`.

---

## Out of Scope

- The other two timing tests that failed one time each on the laptop only (`TestWithRetry_ExponentialBackoff`, `TestMemoryGraphBudgetCountsOnlyFailedReads`): no second failure, no ticket.
- A proof of which cause fired in CI. The ticket closes both and makes the next failure readable.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Cause not proven | Wait for a third failure; close both candidates and show the error text | Close both and show the text | Each failure costs a CI run and can start the CI fix path; the two repairs stay in test helpers, plus one error text |
| Port reuse | Keep the reserved listener open; an injection point for the control listener | The injection point | A reserved port must refuse a connection in some tests, so it cannot stay open; the dial functions already have this style |
| Scope of the test change | Move 40 tests to stubs; repair two helpers | Repair two helpers | The tests are the proof of the real bash probe; a move to stubs loses that |

---

## Verify

```bash
go test -race -count=1 ./internal/executor/ -run TestRunAsFirewall
```

---

## Done

- [x] The ticket is merged and reviewed after the merge.

---

**Last Updated**: 2026-12-07

## Refs

- F1 → https://github.com/qf-studio/pilot/issues/6930
