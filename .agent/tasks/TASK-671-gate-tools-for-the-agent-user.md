# TASK-671: Quality gates as the agent user — tools from the daemon user's home and tests that need Docker

**Status**: ✅ **12-12 19:23Z: the Docker gate class is released in v2.337.0 (12-09 15:03Z). The box runs v2.339.0 since 12-12 15:21Z. Open items stay: a gate command with no container for two projects, the box image step for `bun` and `pnpm`, a live case of the clear stop.** Before: ✅ **12-08 17:22Z: a missing Docker socket and a stopped Docker service are in the class "cannot run in this environment" (#6944 → PR#6957), reviewed after the merge, no defect; it goes into the release of 12-09.** Before: 🚀 **12-08 13:53Z: the founder decided the container part: the gate of the box runs no container tests, CI runs them (a project gets a gate command with no container through its `quality` block).** The founder asked for a check against "the change that runs tests before CI": the gates of a run (build, test, lint) run before the pull request since long; the changes of 12-01 (25 minutes for a package in the push gate of a laptop) and of 12-07 (the clear stop) do not conflict with the decision, because each test with no container still runs before CI. This repository has no container test. One ticket is dispatched ([#6944](https://github.com/qf-studio/pilot/issues/6944)): a missing Docker socket or a stopped Docker service is in the class "cannot run in this environment" (today only "permission denied" on the socket is), so such a gate gets no retry. Open: the gate command with no container for the two projects with container tests (their repositories, not this one); the box image step for `bun` and `pnpm` (TASK-657); a live case of the clear stop. Before: ✅ **12-07 12:40Z: the clear stop is RELEASED in v2.334.0 (a hand tag on the founder's word, 12:14Z; the box runs it since 12:16Z).** The daemon's own review of PR 6925 found two real points that the session's review did not find (an optional gate in the class stopped a ticket whose required gate failed for code; no repair sentence for a failure that is also a permanent pattern); its ticket #6929 → PR#6932 merged 11:46Z and is reviewed (no defect). v2.334.0 did not hold PR 6932; v2.335.0 (12-07 15:12Z, on the box 15:15Z) holds it. Before: ✅ **12-07 10:55Z: the clear stop merged (#6924 → PR#6925, 10:53Z, `78595edfa`) and is reviewed after the merge (https://github.com/qf-studio/pilot/pull/6925#issuecomment-7479756998): no defect; the three mutations of the ticket each fail the intended test.** The pull request was held from 12-04 16:27Z: CI refused one test double that discarded the arguments of `Backend.Execute`, and the daemon filed no fix ticket (size guard: 262 production lines, limit 200). The repair was one hand commit on the branch (`649d5c259`, founder word 12-07); the daemon took the pull request again and merged it. Not in a release yet (train 15:00Z). Open: the container part (check date 12-08), the box image step, a live case as proof. Before: 🟡 **12-04 15:56Z: founder go for the repair. Part 1 (the tools) needs no step: `bun` and `pnpm` are system-wide on the box since 12-01, and the agent user runs them (the table of 11:11Z was wrong and is corrected below). Part 2 (a clear stop for a gate that cannot run) is DISPATCHED 15:57Z → [pilot#6924](https://github.com/qf-studio/pilot/issues/6924) (`pilot` + `no-decompose`). Part 3 (container tests) is for the check date.** Before: 📅 **Check date 2026-12-08 (founder go, 12-04):** on that day the session brings one line of state, and the founder gives a go, a new date or a park. Open until then: the founder's go for the repair (the install of `bun` and `pnpm` on the box, the ticket for a clear stop, gate commands with no container tests); no repair step is done before that word. Before: 🚧 Planned 2026-12-04 10:40Z; no ticket yet. Founder go: 12-04 ("Ok, let's continue" on the list of 12-03; the item "close TASK-651 with this limit on record, and open one small task"). The first step is a read of the box and a design choice; it needs no code.
**Created**: 2026-12-04
**Assignee**: Navigator session (research and box reads), then Pilot

---

## Context

**Problem**: since 2026-11-26 each agent session and each quality gate of the founder box runs as the second Unix user `pilot-agent` (TASK-651, archived). That user has no access to the home of the daemon user and no access to the Docker socket. This is the purpose of the isolation. Two projects of the box could not pass their gates for this reason, and each ticket was delivered by hand:

| Date | Project | Ticket | Gate output | Cause |
|---|---|---|---|---|
| 12-01 09:25Z | pilotcloud-site | 44 | `make: bun: Permission denied` (build, test, lint) | `bun` is installed in the home of the daemon user (`~/.bun/bin`); the agent user cannot run it |
| 12-01 13:32Z to 14:21Z | auth-service | 582 | `check host "unix:///var/run/docker.sock": docker info: permission denied` | `make test` starts a Postgres container (testcontainers); the socket is `root:docker`, mode 660, and the agent user is not in the group |

**Facts from the box (read 12-04 10:40Z, read-only)**:

- The daemon user is in the group `docker`. The agent user is in the group `pilot` only.
- Docker 25.0.14 runs as root (not rootless). Podman is not installed.
- Since 11-26 the log names the Docker socket for one ticket only (auth-service 582, six runs). 93 runs completed in the same time.
- Each failed run left its agent workspace on the box by design (one commit that was not pushed). Eight are in `/var/lib/pilot/agent/workspaces`; both tickets are closed by merged hand pull requests (auth-service 583, pilotcloud-site 45).
- The daemon retried each ticket to its cap: the cause is not one that a retry can repair.

**Step 1, the gate tools of the box (read 12-04 11:11Z; CORRECTED 12-04 15:56Z)**:

The first table of 12-04 said that the agent user cannot run `bun` and `pnpm`. That was wrong: the check looked only at the first match in the search path of the daemon (the copy in the home of the daemon user). Facts of the second read (15:54Z):

| Tool | Where the agent user finds it | Proof |
|---|---|---|
| go, make, node, npm, python3, git, gh, golangci-lint | system paths | 13 projects, runs complete each day |
| bun 1.3.14 | `/usr/local/bin/bun`, root, since 12-01 13:30Z (not installed by this session) | a make target as the agent user with the search path of the daemon prints the version; pilotcloud-site ticket 46 completed 12-02; three console UI tickets completed 12-04 |
| pnpm 9.15.4 | `/usr/bin/pnpm`, root, since 12-01 08:33Z (the copy of the daemon user is 10.34.6) | the same make target prints the version |
| docker | the binary is found; the socket refuses the agent user | auth-service ticket 582, six runs on 12-01 |

Result: the failure of pilotcloud-site ticket 44 (12-01 09:25Z) came before the system-wide install and cannot happen again for that cause. The open limit is tests that need a container: 2 of 13 projects have such tests by their module file, and one of the two completed tickets as the agent user this week, so only auth-service is proven. Open point for the box image (TASK-657): `bun` and `pnpm` in the system paths must be part of the image, and the two pnpm versions differ.

A check of a tool for the agent user must run the command AS that user (`sudo -n -u pilot-agent env PATH=... make ...`), not `command -v` as the daemon user.

**Why the Docker group is not the fix**: a member of the group `docker` can start a container with the host file system mounted. That is equal to root, and it would give the agent user each secret that TASK-651 took away. (The daemon user is in that group today; this is a separate point for TASK-657.)

**Goal**: a project whose gates need a tool outside the system paths, or a container, can pass its gates as the agent user, with no root-equal right for that user. When a gate cannot run for such a cause, the run stops at the first failure with a clear reason and does not retry to the cap.

---

## Known Pitfalls & Patterns

- **PITFALL** (mem-336): before a plan says Pilot runs on a repository, check the live daemon config. → Step 1 lists the gate commands of each project of the box.
- **PITFALL** (mem-352, mem-357): find the production caller before a ticket adds an option. → The stop reason of step 4 is written against the gate runner path, after a read of it.
- **PITFALL** (mem-354): before a step that moves a key or a credential, read the recorded decision. → A rootless container engine for the agent user changes the box image; that is a step for the infrastructure owner through the infra repository (TASK-657), not a hand step.
- **LEARNING** (mem-337): each temporary state of the box gets a timer and a look at the first gate result.

---

## Acceptance Criteria

- [ ] A table of each project of the box: its gate commands, each tool outside the system paths, and whether a gate needs a container.
- [ ] A recorded design choice for tools (system-wide install through the box image) and for containers (rootless engine for the agent user, or tests with no container for the gate, or no container tests on the box).
- [ ] A gate that fails with "Permission denied" on a tool or on the Docker socket ends the run with a reason that names the cause, and the ticket is not retried to the cap.
- [ ] One ticket of pilotcloud-site and one of auth-service pass their gates as the agent user.

---

## Route

### Phase 1: Facts and design
- [x] 1. Read the gate commands and tools of each project of the box; write the table (operator)
- [x] 2. **Decided 12-08 (founder): no container tests in the gate of the box; CI runs them.** Compare the choices for containers: rootless Docker for the agent user, Podman, or no container tests in the gate; write the choice with its cost (needs 1)

### Phase 2: The box
- [ ] 3. `bun` and `pnpm` in the system paths become part of the box image through the infra repository (they are on the box since 12-01 by a hand install; operator with the infrastructure owner)

### Phase 3: The daemon
- [x] 4. A gate that cannot start its tool or reach Docker ends the run with a clear reason and no retry (needs 1) (#6924)
- [x] 5. A missing Docker socket and a stopped Docker service are in the same class (#6944) — merged 12-08 17:22Z (PR#6957), reviewed

### Side tracks
- [x] Remove the eight kept agent workspaces of 12-01 — DONE 12-04 13:15Z on the founder's word; the directory is empty (operator; each holds one commit that is on no remote, and both tickets are delivered by other pull requests)
- [ ] The daemon user is in the group docker, which is equal to root; decide with TASK-657

### Waits for you
- [x] The word to remove the eight kept workspaces (given 12-04).
- [x] The choice of step 2 (given 12-08: no container tests in the gate of the box).

---

## Implementation

Code read 12-04 (the gate and retry path): the gate runs in `internal/quality/runner.go` (runGate); the loop inside one execution is in `internal/executor/runner.go` (maxAutoRetries = 2); the identical-failure rule compares the full error text of the newest two failed rows with no change of the text, and the text holds the last 20 output lines of each failed gate, so test output with times or container names never matches; a gate through make exits 2 for a recipe line that exits 127, so it does not reach the runner-missing class.

### LEG G1 — repo: qf-studio/pilot — title: fix(executor): a quality gate that cannot run in its environment ends the ticket at the first failure with a clear reason — no retry for a tool with no permission or a refused Docker socket

probe: present qf-studio/pilot ErrGateRunnerMissing
probe: present qf-studio/pilot func[[:space:]]isGateTimeoutFailure\(
probe: present qf-studio/pilot Dispatcher\)[[:space:]]priorClaimWasDeterministicFailure\(
probe: absent  qf-studio/pilot func[[:space:]]isGateEnvironmentFailur[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-671. On a host with run_as_user, each quality gate runs as the agent user. Two tickets of other projects failed there for a cause that no code change can repair:

- Gate command `make build`, output: `make: bun: Permission denied` and `make: *** [Makefile:4: build] Error 127`. The tool was in a home directory that the agent user cannot read.
- Gate command `make test`, output with the line `check host "unix:///var/run/docker.sock": docker info: permission denied`. The tests start a container, and the agent user has no access to the Docker socket.

What the daemon did: inside one execution it sent the failure back to the agent two times (the loop with maxAutoRetries in `internal/executor/runner.go`). Then the dispatcher picked the ticket again. The first ticket stopped at the second execution by the identical-failure rule. The second ticket ran five executions, because that rule compares the full error text and the output tail of the tests differs in each run; it stopped at the repick hard cap.

What exists today:

- `internal/quality/runner.go`, runGate: when the gate command itself exits 127, or make has no such target (missingMakeTarget), the result gets ErrGateRunnerMissing. `internal/executor/quality.go` carries it as RunnerMissing in QualityGateDetail; such an outcome is not sent back to the agent, and qualityGateFailureHeadline says that it is not a code failure.
- A gate through make does not reach that path: make exits 2 when a recipe line exits 127 or 126.
- `internal/executor/dispatcher.go`: priorClaimWasDeterministicFailure with escalateDeterministicFailure stops a ticket at the first failure of a known class. isGateTimeoutFailure (GH-6889) is the model for a check on the summary line of a gate.

Keep the change small: only the items below.

## Scope

1. A new class of gate result, "the gate cannot run in this environment". Give it its own error value in `internal/quality/runner.go` (beside ErrGateRunnerMissing) and its own field in QualityGateDetail. runGate sets it for a failed gate in these cases only:
   - the gate command itself exits 126;
   - the output has a make line for a recipe command that could not start: a line of the form "make: NAME: Permission denied" or "make: NAME: No such file or directory" (NAME is one word with no space), or a line of the form "make: *** [...] Error 127" or "make: *** [...] Error 126" (also with the prefix "make[N]:");
   - the output has one line that holds both "docker.sock" and "permission denied" (any letter case).
   A bare "Permission denied" in the output of a test is NOT in the class.
2. The existing runner-missing class stays as it is, and its tests pass with no change.
3. Inside one execution: when one or more failed gates are in the new class, the outcome is not sent back to the agent (no auto-retry), also when a different gate failed for a code cause. The agent cannot repair the environment, so the execution cannot pass.
4. The summary line of such a gate (qualityGateFailureSummary) says: the command, then "cannot run in this environment (CAUSE): not a code failure", where CAUSE is the matched line, cut to 160 characters. The headline (qualityGateFailureHeadline) says that the gates could not run in this environment and names no count of auto-retries.
5. Across executions: a function isGateEnvironmentFailure in `internal/executor/dispatcher.go` reads the stored error text and matches the summary line of item 4 (a line that starts with "- gate" and holds "cannot run in this environment"), in the way isGateTimeoutFailure does. priorClaimWasDeterministicFailure returns true for a failed row that matches. The ticket then stops at the first failure through escalateDeterministicFailure, and it is not picked again.
6. The stop reason and the issue comment name the cause: the gate command, the matched line, and one sentence that a person must repair the host (install the tool in a system path, or give the gate a variant with no container) and re-arm the ticket. Find where the comment for a deterministic failure is built and use that place.
7. Tests, table-driven, beside the existing ones (`internal/quality/gh5622_test.go`, `internal/executor/quality_test.go`, `internal/executor/dispatcher_test.go`):
   - runGate: each case of item 1 gives the new class; a test output with a bare "Permission denied" line and exit 1 does not; exit 127 of the gate itself still gives the runner-missing class; "make: *** [Makefile:4: build] Error 2" does not.
   - one execution with an environment-class gate and a code-failed gate: no retry prompt is built, and the error text has the summary line of item 4.
   - dispatcher: one failed row with the environment summary line → the ticket is stopped as a deterministic failure at the next pick, with the reason of item 6; a failed row with an ordinary gate failure is picked again as today; a row with the timeout line of GH-6889 behaves as today.

After the change these things must NOT happen: a second execution of a ticket whose gate could not run for one of the causes of item 1; a retry prompt to the agent for such a gate; the class for an ordinary test failure that only prints "Permission denied".

When a test fails for a reason that this change cannot cause, do not change that test and do not change code outside the scope. Name the test and its output in the PR body.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/quality/...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run GateEnvironment` passes; paste the output into the PR body. Name each new test so that this pattern selects it.
- [ ] `go test -race -count=1 ./internal/executor/ -run IdenticalFailureStreak` passes; paste the output into the PR body.
- [ ] Remove the docker.sock case from runGate -> its runGate test case fails.
- [ ] Return false from isGateEnvironmentFailure -> the dispatcher test for the stop at the first failure fails.
- [ ] Send the outcome back to the agent for the new class -> the test for no retry prompt fails.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

Any change of the host, of run_as_user or of the preflight. A way to run container tests as the agent user. The identical-failure rule and its text compare. The repick hard cap. The CI failure classifier of the autopilot. Gate commands of a project config.

---

### LEG G2 — repo: qf-studio/pilot — title: fix(quality): a gate whose tests cannot reach Docker is in the class "cannot run in this environment" — a missing socket or a stopped Docker service gets no retry

probe: present qf-studio/pilot func[[:space:]]gateEnvironmentCause\(exitCode
probe: present qf-studio/pilot func[[:space:]]isGateEnvironmentFailure\(text
probe: absent  qf-studio/pilot func[[:space:]]TestGateEnvironmentCause_DockerNotReachabl[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-671 (quality gates as the agent user). The function gateEnvironmentCause in `internal/quality/runner.go` says whether a failed gate cannot run on this host; such a gate stops the ticket at the first failure with a clear reason (no code change can repair it). For Docker the class holds one case: a line with both "docker.sock" and "permission denied".

A host can refuse Docker in other ways, and the result for the ticket is the same. The socket file does not exist for the user of the gate ("dial unix /var/run/docker.sock: connect: no such file or directory"). The service does not run ("Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?", "dial unix /var/run/docker.sock: connect: connection refused"). Today each of these is a plain code failure: the run is repeated and the agent tries to repair code that has no defect.

The founder decided on 2026-12-08: the gate of a host with a restricted agent user runs no container tests; CI runs them. A project gets a gate command with no container through its quality block. This issue is the safety net for a project that has no such command yet.

The dispatcher finds the class by the marker text of the gate summary line (isGateEnvironmentFailure in `internal/executor/dispatcher.go`), not by the cause line. So the dispatcher needs no change.

## Scope

1. `internal/quality/runner.go`, gateEnvironmentCause: a line is in the class when it holds "docker.sock" and one of "permission denied", "no such file or directory", "connection refused"; or when it holds "cannot connect to the docker daemon". The compare ignores case, as today. Update the comment list of the class.
2. Tests, table-driven, test name TestGateEnvironmentCause_DockerNotReachable, in `internal/quality/gh5622_test.go` or a new file beside it: each of the three messages of the Context gives the class and the line as the cause; the same messages with exit code 0 do not; a line "open testdata/docker.sock.golden: no such file or directory" IS in the class (document this in the comment as an accepted cost); a line "no such file or directory" with no "docker.sock" is not; a line "connection refused" with no "docker.sock" is not.
3. One test that the gate summary line of such a failure carries the marker that isGateEnvironmentFailure matches (look for the existing test of the permission case and add a case).

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/quality/` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'GateEnvironment'` passes; paste the output into the PR body.
- [ ] Keep only the "permission denied" case -> TestGateEnvironmentCause_DockerNotReachable fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A way to run containers as the agent user. A probe for Docker before the gate. The stop reason text and the repair sentence. Optional gates (they already stop nothing). The per-project gate commands.

## Refs

- Navigator TASK-671 in this repo

---

## Out of Scope

- Any right for the agent user that is equal to root (the group docker, sudo).
- A change of the tests of the two projects. Their owners decide that.
- The read token for the agent user (founder decision 11-30: none).

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Docker for the agent user | The group docker; a rootless engine; no container tests in the gate | Open (step 2) | The group is equal to root and is excluded; the other two have a cost that step 2 states |
| Tools in the home of the daemon user | Open the home; copy the tool; system-wide install in the image | System-wide install in the image (to confirm in step 2) | The home holds the config and the secrets of the daemon |

---

## Done

- [ ] The table and the design choice are in this document.
- [ ] The box image holds the tools; the two projects pass a gate run as the agent user.
- [ ] The stop reason ticket is merged and reviewed after the merge.

---

## Refs

- `.agent/tasks/archive/TASK-651-agent-uid-isolation.md` (the isolation; closed 12-04 with this limit on record)
- `.agent/tasks/TASK-657-founder-box-setup-through-infra-repo.md` (the box image and the infra repository)

---

**Last Updated**: 2026-12-04

## Refs

- G1 → https://github.com/qf-studio/pilot/issues/6924
- G2 → https://github.com/qf-studio/pilot/issues/6944
