# TASK-671: Quality gates as the agent user — tools from the daemon user's home and tests that need Docker

**Status**: 📅 **Check date 2026-12-08 (founder go, 12-04):** on that day the session brings one line of state, and the founder gives a go, a new date or a park. Open until then: the founder's go for the repair (the install of `bun` and `pnpm` on the box, the ticket for a clear stop, gate commands with no container tests); no repair step is done before that word. Before: 🚧 Planned 2026-12-04 10:40Z; no ticket yet. Founder go: 12-04 ("Ok, let's continue" on the list of 12-03; the item "close TASK-651 with this limit on record, and open one small task"). The first step is a read of the box and a design choice; it needs no code.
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

**Step 1, the gate tools of the box (read 12-04 11:11Z, read-only; 13 project entries in the daemon config)**:

| Tool | Path for the daemon user | The agent user can run it | Projects whose gates call it |
|---|---|---|---|
| go, make, node, npm, python3, git, gh, golangci-lint | system paths (`/usr/bin`, `/usr/local/bin`) | yes | 9 |
| bun | `~/.bun/bin` of the daemon user | NO | 2 (pilotcloud-site and one more front end) |
| pnpm | `~/.bun/bin` of the daemon user | NO | 1 by its Makefile; the config has three more gate commands that call pnpm |
| docker (the binary) | `/usr/bin/docker` | yes, but the socket refuses the agent user | 1 by its Makefile |
| container tests (testcontainers or dockertest in the module file) | the Docker socket | NO | 2 (auth-service and one more service) |

Result: 5 of 13 projects cannot pass each gate as the agent user today: 3 for a tool in the home of the daemon user and 2 for a container; no project is in both sets. This comes from the Makefile targets and the module files, not from a gate run of each project; one of the two container projects completed tickets as the agent user this week, so its configured gate does not start a container. Two projects have no Makefile; their gate commands come from the config. yarn, cargo, playwright and chromium are absent on the box.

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
- [ ] 2. Compare the choices for containers: rootless Docker for the agent user, Podman, or no container tests in the gate; write the choice with its cost (needs 1)

### Phase 2: The box
- [ ] 3. The tools of the table go into the box image through the infra repository (operator with the infrastructure owner, needs 2)

### Phase 3: The daemon
- [ ] 4. A gate that cannot start its tool or reach Docker ends the run with a clear reason and no retry (needs 1)

### Side tracks
- [x] Remove the eight kept agent workspaces of 12-01 — DONE 12-04 13:15Z on the founder's word; the directory is empty (operator; each holds one commit that is on no remote, and both tickets are delivered by other pull requests)
- [ ] The daemon user is in the group docker, which is equal to root; decide with TASK-657

### Waits for you
- [x] The word to remove the eight kept workspaces (given 12-04).
- [ ] The choice of step 2, when it is written.

---

## Implementation

No ticket text yet. Step 4 becomes one small ticket after a read of the gate runner (`internal/executor/quality.go` and the identical-failure rule of TASK-656).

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
