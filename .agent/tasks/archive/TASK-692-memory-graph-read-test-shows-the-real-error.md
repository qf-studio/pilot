# TASK-692: The memory graph read test shows the real read error — a failed read as the agent user names its cause

**Status**: ✅ **COMPLETE 12-22 08:20Z, archived: founder decision 12-21: no repair of the test rig for macOS. Known limit: `TestMemoryGraphBudgetCountsOnlyFailedReads` can fail at random on macOS (`exit status 4: not a regular file`, about 1 run of 10), also in the pre-push gate; push again. The product on Linux is not affected.** Before: ✅ **12-17 12:52Z: the real error is known. #7167 merged (PR 7169, 10:30Z, light session review, no blocking fault). 20 runs on the laptop (macOS, `-short -race`, load average 2 to 10): 2 failures, each with ONE failed read of 1000 and the same Warn line: `exit status 4: not a regular file`, `class=exit:4`. That exit is the line `[ -f /dev/fd/3 ] || { echo "not a regular file" >&2; exit 4; }` of `agentReadRegularScript` (`internal/executor/agent_files.go`): the script opened the file as descriptor 3, and the test of `/dev/fd/3` said "no regular file" for a regular file. Reading (not proved by an experiment): the `/dev/fd` file system of macOS gives a wrong answer at random under load; on Linux `/dev/fd/3` is a link into `/proc`, and the CI is green. The agent route runs only on Linux (`runAsGOOS == "linux"`), so the product on the box does not have this fault; the laptop fault is in the test rig. Open: the founder decides between a repair of the rig for macOS and no change.** Known limit of PR 7169: a command that cannot start because a file is missing also wraps `fs.ErrNotExist` and is logged as "the path is missing for the agent user", not as `start`. Before: 🚀 **T1 DISPATCHED 12-17 09:48Z → [pilot#7167](https://github.com/qf-studio/pilot/issues/7167) (`pilot` + `no-decompose`): the test prints the real read error. Nothing is held.** Before: 🚧 **12-17 08:55Z: planned with the founder's word of 12-17 ("go"). One ticket is ready for dispatch.**
**Created**: 2026-12-17
**Assignee**: Pilot

---

## Context

**Problem**:
On 12-16 the first push of the tag v2.345.0 failed in the pre-push gate of the laptop. One test failed: `TestMemoryGraphBudgetCountsOnlyFailedReads/good_reads_cost_nothing` in `internal/executor/gh_repo_arg_test.go`:

```
gh_repo_arg_test.go:490: read 445 = 0 bytes, read .../pilot-ws-f1fd5067-GH-1-.../.agent/knowledge/graph.json: file does not exist; want the content
gh_repo_arg_test.go:494: 1 of 1000 good reads gave no content
```

The file exists. The test does 1000 reads through a mock `sudo` with 20 workers. Alone (`go test -short -race -count=6 -run TestMemoryGraphBudgetCountsOnlyFailedReads ./internal/executor/`) the test fails at random on macOS under load: 0 of 9 runs on v2.344.0 and `6a0ca4504`, 6 of 36 runs from `83c41725d` to `9a55df76f`. The CI on Linux is green on each of these commits. The second tag push passed. The numbers do not prove which commit is the cause.

The cause is not known, because the code hides it. `readMemoryGraphFile` in `internal/executor/git.go` returns the same `fs.ErrNotExist` path error for EACH error of `agentReadRegularFile`. The real error goes only into a Warn line, the test captures the log, and the test does not print it.

**Goal**:
A failed read of the memory graph in this test names its real cause in the test output. After that, one run series on the laptop tells whether the fault is in the product code or in the test rig.

---

## Known Pitfalls & Patterns

- **PITFALL** (mem-177): the pre-push gate runs the executor tests with the environment of git. A test that fails only in the gate can have its cause in that environment. The ticket keeps the test independent of `GIT_DIR`.
- **LEARNING** (mem-021): a test with a busy wait or a worker loop needs a deadline. The stress case of the ticket has one.
- **Pattern**: the files of an agent workspace are read through the agent route (`agentReadRegularFile` in `internal/executor/agent_files.go`); its script gives exit code 3 for a missing path and a different code for each other failure.

---

## Acceptance Criteria

- [ ] A failed read in `TestMemoryGraphBudgetCountsOnlyFailedReads` prints the real error of the agent read, not only "file does not exist".
- [ ] The Warn lines of the memory-doc guard that the test captured are in the output of a failed test.
- [ ] The rule of the product stays: the caller of `readMemoryGraphFile` still gets a missing-file error for a read that failed.
- [ ] 20 runs of the test on the laptop are recorded, with the real error of each failure.

---

## Route

### Phase 1: The failure names its cause
- [x] 1. The test prints the real read error and the captured Warn lines, and a read that failed for a different reason than a missing file is logged with its error class. (#7167)
- [x] 2. Run the test 20 times on the laptop and record the real error of each failure. (operator, needs 1)

### Waits for you
- [ ] After step 2: decide from the error whether the repair is in the product code (a retry of a transient read failure) or in the test rig.

---

## Implementation

### Phase 1: LEG T1
**Files**:
- `internal/executor/gh_repo_arg_test.go` - the output of a failed read, the stress case
- `internal/executor/git.go` - `readMemoryGraphFile`: the Warn line names the error class

---

## Out of Scope

- The read budget of the delivery and its limits.
- A retry inside `readMemoryGraphFile`. It waits for the evidence of step 2.
- The lint amend and the Navigator exclude.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Evidence first or repair first | Add a retry now; make the failure visible first | Visible first | The cause is not known. A retry now can hide a real fault of the agent route on Linux. |
| Where the real error shows | Change the return value of `readMemoryGraphFile`; print the captured Warn lines in the test | The test prints them | The callers depend on the missing-file error. The Warn line already holds the real error. |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/executor/ -run 'MemoryGraph'
```

---

## Done

- [x] The ticket is merged.
- [x] The 20 laptop runs are recorded in this document, with the real error text of each failure (status line of 12-17 12:52Z: runs 10 and 19 failed, `exit status 4: not a regular file`).

---

## Legs

### LEG T1 — repo: qf-studio/pilot — title: test(executor): a failed read of the memory graph names its real cause — the test prints the error of the agent read and the captured Warn lines, and the Warn line names the error class

probe: present qf-studio/pilot func[[:space:]]readMemoryGraphFile\(
probe: present qf-studio/pilot func[[:space:]]agentReadRegularFile\(
probe: present qf-studio/pilot func[[:space:]]TestMemoryGraphBudgetCountsOnlyFailedReads\(
probe: present qf-studio/pilot func[[:space:]]mockSudoSlow\(
probe: absent  qf-studio/pilot func[[:space:]]graphReadFailureRepor[t]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-692. `readMemoryGraphFile` in `internal/executor/git.go` reads the memory graph file of a workspace. With `run_as_user` set and a path of the agent route, it calls `agentReadRegularFile` (`internal/executor/agent_files.go`). For EACH error of that call it returns the same error: a path error with `fs.ErrNotExist`. When the real error is not `fs.ErrNotExist` and the context is not cancelled, it writes one Warn line ("memory-doc guard: read as the agent user failed, taken as a missing file") with the real error.

The test `TestMemoryGraphBudgetCountsOnlyFailedReads` in `internal/executor/gh_repo_arg_test.go` has the case "good reads cost nothing": 20 workers do 1000 reads of an existing file through a mock `sudo` (`mockSudoSlow`, on top of `mockSudoAgent` of `internal/executor/agent_workspace_test.go`). It captures the log with `captureLog`. On macOS under load the case fails at random (about 1 run of 6) with this output:

```
gh_repo_arg_test.go:490: read 445 = 0 bytes, read /private/var/folders/.../001/pilot-ws-f1fd5067-GH-1-1797463661697245000/.agent/knowledge/graph.json: file does not exist; want the content
gh_repo_arg_test.go:494: 1 of 1000 good reads gave no content
```

The file exists for the whole test. The output does not say why one read failed: the returned error is always the missing-file error, and the captured log is not printed. On Linux in the CI the case passes. The cause is not known. This issue makes the failure name its cause. It does NOT repair the cause.

## Scope

1. In the case "good reads cost nothing": when one read or more failed, print the captured log lines of the level WARN with the text "memory-doc guard" (use `logLines` of `internal/executor/handover_delivery_test.go`), at most 10 lines, with `t.Logf` or in the error text. Put the selection and the format into one helper `graphReadFailureReport` in the test file, and use it in each case of this test that reports a failed read.
2. A read that failed with exit code 3 of the agent script (the path is missing for the agent user; `runAgentFileScriptLimit` turns it into `fs.ErrNotExist`) writes NO Warn line today, so the test cannot tell it from a different failure. In `readMemoryGraphFile`, keep the returned error as it is, and add one Debug line for that case with the path and the real error. `captureLog` uses a text handler with the default level, which drops Debug lines: give this test a capture that holds Debug lines, and do not change the level for the other tests. The helper of item 1 prints these Debug lines too.
3. The Warn line of `readMemoryGraphFile` gets one more attribute `class`: `timeout` when the read context ran out (`context.DeadlineExceeded`), `exit` with the exit code when the error holds an `*exec.ExitError`, `start` when the command did not start (an `*exec.Error` or a path error of the command), `other` for each different error. `runAgentFileScriptLimit` wraps its errors with `%w`: use `errors.As` and `errors.Is`, and do not match error text.
4. Add one stress case to the test, skipped with `testing.Short()`: 4000 reads with 40 workers and no delay in the mock `sudo`, with a deadline of 90 seconds for the whole case. It reports with the helper of item 1. Its goal is evidence, so it fails the test when a read fails.
5. Do not change the number of workers or reads of the existing case, the delay of `mockSudoSlow`, or the read budget.
6. Say in the pull request body what the code tells about the possible causes: for each failure class of item 3, which step of `runAgentFileScriptLimit` or of the mock `sudo` chain (the `sleep`, the `exec` of the next `sudo`, the shell of the script) can produce it.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'MemoryGraph'` passes; paste the output into the PR body.
- [ ] Make agentReadRegularFile return a plain error for one read of the case -> the test output holds that error text and the class other
- [ ] Remove the Debug line of the exit code 3 case -> a test that reads a path that is missing for the agent user fails
- [ ] The PR body lists, for each failure class, the step that can produce it.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A retry of a failed read. A change of the error that `readMemoryGraphFile` returns. The read budget and its limits. The mock `sudo` of other tests. The cause of the random failure itself: it is decided after the evidence.

---

## Refs

- The pre-push gate log of the laptop, 12-16 (`/tmp/pilot-gate/go-test-short-20261217-003707-4383.log`)
- TASK-690 status line of 12-17 (the run counts per commit)

---

**Last Updated**: 2026-12-17

## Refs

- T1 → https://github.com/qf-studio/pilot/issues/7167
