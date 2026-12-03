# TASK-669: The ShellCheck job of CI has a pinned version, and the box scripts pass ShellCheck 0.12.0

**Status**: ✅ **12-03 17:15Z: DONE AND ARCHIVED.** The ticket merged (#6905 → PR#6906, 16:44Z, `dd1810dae`) and is reviewed after the merge (https://github.com/qf-studio/pilot/pull/6906#issuecomment-7386169272): no defect; the mock suite has 925 checks (923 before), and two mutations each fail only the intended check. The job "Box Scripts (ShellCheck + tests)" is green on main with ShellCheck v0.12.0 (run 47154221323). Pull request 6904 (ticket #6903) got a branch update at 16:46Z; the daemon took it again (`redriveHeldPR`) and all 10 checks passed at 17:04Z. Nothing is open. Before: 🚀 **The ticket is DISPATCHED 2026-12-03 16:05Z → [pilot#6905](https://github.com/qf-studio/pilot/issues/6905) (`pilot` + `no-decompose`).** Nothing is held. Open after the merge: the review, then the branch update of pull request 6904 (ticket #6903, held with `pilot-needs-human`). Planned 2026-12-03 16:04Z. Founder go: 12-03 ("let's fix that"). One ticket.
**Created**: 2026-12-03
**Assignee**: Pilot

---

## Context

**Problem**: since 2026-12-03 04:47Z the CI job "Box Scripts (ShellCheck + tests)" fails for each pull request of this repository. The first failed run is pull request 6904 (ticket [#6903](https://github.com/qf-studio/pilot/issues/6903)), which does not change a file of `scripts/box`. The daemon counts each failed check, so it set the stop label on #6903 and merged nothing.

**Facts (read 12-03)**:

- The job in `.github/workflows/ci.yml` uses the action `ludeeus/action-shellcheck` at 2.0.0 with only the input scandir. The action then downloads the newest stable ShellCheck at each run.
- ShellCheck 0.12.0 was released on 2026-12-03 at 04:47Z. The last run on main (12-02 15:28Z) used 0.11.0 and passed.
- 0.12.0 has the new rule SC2337: under pipefail, the exit code of a pipe into `grep -q` is subject to a race. It gives 7 warnings and no other line: `scripts/box/setup-agent-user.sh` lines 677 and 814, and `scripts/box/setup-agent-user_real_test.sh` lines 218, 223, 390, 396 and 402.
- The two files have no change since 11-27. GitHub requires only the checks `test` and `lint`; the failed job is not a required check, but the autopilot of the daemon treats it as a CI failure.
- The daemon filed no CI fix ticket for pull request 6904: its size guard has a limit of 200 production lines and the pull request has 772.

**Goal**: the job passes again and does not change with the next ShellCheck release. The 7 pipes get a form with no race. After the merge, pull request 6904 gets a branch update so that its checks run again.

---

## Known Pitfalls & Patterns

- **PITFALL** (mem-352, mem-357): write the ticket against the production path. The ticket names the workflow step and the 7 lines.
- **PITFALL** (mem-363): say what the agent does when a test fails that its change cannot cause.
- **PATTERN** (11-11, golangci-lint 2.14.0 flagged a line on main): a tool that CI takes at its newest version breaks main with no change of the code. A pinned version turns the upgrade into a reviewed change.

---

## Acceptance Criteria

- [x] The ShellCheck step names one fixed ShellCheck version.
- [x] ShellCheck 0.12.0 gives no line for `scripts/box`.
- [x] The mock test suite and the real-host test suite of the agent user script pass in CI.
- [x] Pull request 6904 has a green "Box Scripts (ShellCheck + tests)" job after its branch update.

---

## Route

### Phase 1: The repair
- [x] 1. The ShellCheck job uses a fixed version, and the seven pipes into grep have a form with no race (#6905)

### Phase 2: The held ticket
- [x] 2. Review the pull request after the merge and post the review comment (needs 1)
- [x] 3. Update the branch of pull request 6904 and read its checks (operator, needs 1)

### Waits for you
- [x] Nothing.

---

## Implementation

### LEG C1 — repo: qf-studio/pilot — title: fix(ci): the ShellCheck job has a pinned version, and seven pipes into grep -q in scripts/box get a form with no race (SC2337)

probe: present qf-studio/pilot ludeeus/action-shellcheck@2\.0\.0
probe: present qf-studio/pilot cloud_init_plan[[:space:]]"\$1"[[:space:]]\|[[:space:]]grep
probe: absent  qf-studio/pilot shellcheck@2\.0\.0[[:space:]]+#[[:space:]]pinned

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-669. The CI job "Box Scripts (ShellCheck + tests)" in `.github/workflows/ci.yml` runs the action ludeeus/action-shellcheck at 2.0.0 with only the input scandir. With no version input the action downloads the newest stable ShellCheck at each run. ShellCheck 0.12.0 was released on 2026-12-03. It has the new rule SC2337: under pipefail, the exit code of a pipe into grep with the option q is subject to a race, because grep can exit at the first match and the left command can then die from a closed pipe. Since that release the job fails for each pull request of this repository with these 7 warnings and no other line:

- `scripts/box/setup-agent-user.sh` line 677: the pipe of id, tr and grep in the check of the group of the daemon user.
- `scripts/box/setup-agent-user.sh` line 814: the pipe of cloud_init_plan into grep.
- `scripts/box/setup-agent-user_real_test.sh` lines 218 and 223: two negated pipes of the firewall list command into grep.
- `scripts/box/setup-agent-user_real_test.sh` lines 390, 396 and 402: three pipes of printf with the variable IPT_CHAIN into grep.

Each of the two scripts sets errexit, nounset and pipefail.

Keep the change small: only the items below.

## Scope

1. In `.github/workflows/ci.yml`, the ShellCheck step of the job box-scripts gets the action input version with the value v0.12.0. Add a comment of one or two lines above the step: the version is fixed, because a new ShellCheck release must not fail the job with no change of the code; an upgrade is a change of this line.
2. Change the 7 pipes so that grep does not read from a pipe. For the three printf lines, grep reads the variable by a here-string. For the other four lines, put the output of the left command into a local variable first, then grep reads the variable by a here-string.
3. Keep the result of each line for each input:
   - When the left command passes, the line gives the result of grep, as today.
   - When the left command fails, the line gives the result that it gives today under pipefail (the pipe fails; a negated pipe then passes). Do not let errexit stop the script at the new assignment: today a failed left command does not stop the script at these lines.
   - Write one line for each of the 7 changes into the PR body: the form before, the form after, and the result for a failed left command.
4. Do not add a ShellCheck disable comment for SC2337, and do not add a ShellCheck config file.
5. Do not change the lines that hold a pipe into grep inside a string for bash with the option c (for example lines 377, 382, 494 and 618 of the real-host test). ShellCheck does not flag them.
6. Tests: the mock suite `scripts/box/setup-agent-user_test.sh` must pass with the same count of checks as on main. When a changed line of `scripts/box/setup-agent-user.sh` has no check in the mock suite for the failed left command, add one check for it there. The real-host suite runs only in CI (the job "Box Scripts (real iptables and systemd)"); do not run it on this host.

When a test fails for a reason that this change cannot cause, do not change that test and do not change code outside the scope. Name the test and its output in the PR body.

## Acceptance

- [ ] `bash scripts/box/setup-agent-user_test.sh` passes; paste the last lines of the output with the count of checks into the PR body.
- [ ] `bash scripts/box/pilot-backup-s3_test.sh` passes; paste the last lines of the output into the PR body.
- [ ] The ShellCheck step of the workflow names the version v0.12.0.
- [ ] No line of the two changed scripts pipes into grep with the option q outside a quoted string.
- [ ] The PR body holds the 7 lines of item 3.
- [ ] The PR body says whether a ShellCheck binary of version 0.12.0 was present on this host. When it was, paste its output for the directory scripts/box. When it was not, say that the CI job of this pull request is the proof.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

Any other ShellCheck rule. Any other workflow job or action version. Any script outside `scripts/box`. The file `scripts/box/testdata/mock-host-cmds.sh` (its grep calls read files). Any Go file. Pull request 6904 and its branch.

## Refs

- Navigator TASK-669 in this repo · the first failed run is on pull request 6904

---

## Out of Scope

- A general upgrade policy for CI tools (golangci-lint is already pinned; other actions stay as they are).
- A change to the size guard of the CI fix path of the daemon. It worked as designed for pull request 6904.
- The content of pull request 6904. Its review follows its own merge.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Which version to fix | 0.11.0 (the last green one); 0.12.0 with the 7 lines changed | 0.12.0 with the 7 lines changed | The CI job of the fix pull request then proves the change of the 7 lines; with 0.11.0 the proof needs a second step later |
| How to handle SC2337 | A disable comment; a new form of the lines | A new form of the lines | The rule names a real race under pipefail; the lines are few |
| Who writes the change | A hand edit; a Pilot ticket | A Pilot ticket | The project rule; the fix pull request passes its own job, so the broken job does not block it |

---

## Verify

```bash
bash scripts/box/setup-agent-user_test.sh
bash scripts/box/pilot-backup-s3_test.sh
gh pr checks <the fix pull request>
```

---

## Done

- [x] The ticket is merged and reviewed after the merge.
- [x] The job "Box Scripts (ShellCheck + tests)" is green on main.
- [x] Pull request 6904 has a green job after its branch update.

---

**Last Updated**: 2026-12-03

First failed run: https://github.com/qf-studio/pilot/actions/runs/47107059988 · ticket [#6903](https://github.com/qf-studio/pilot/issues/6903)

## Refs

- C1 → https://github.com/qf-studio/pilot/issues/6905
