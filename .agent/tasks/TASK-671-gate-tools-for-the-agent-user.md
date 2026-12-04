# TASK-671: Quality gates as the agent user — tools from the daemon user's home and tests that need Docker

**Status**: 🟡 **12-04 15:56Z: founder go for the repair. Part 1 (the tools) needs no step: `bun` and `pnpm` are system-wide on the box since 12-01, and the agent user runs them (the table of 11:11Z was wrong and is corrected below). Part 2 (a clear stop for a gate that cannot run) is in research for one ticket. Part 3 (container tests) is for the check date.** Before: 📅 **Check date 2026-12-08 (founder go, 12-04):** on that day the session brings one line of state, and the founder gives a go, a new date or a park. Open until then: the founder's go for the repair (the install of `bun` and `pnpm` on the box, the ticket for a clear stop, gate commands with no container tests); no repair step is done before that word. Before: 🚧 Planned 2026-12-04 10:40Z; no ticket yet. Founder go: 12-04 ("Ok, let's continue" on the list of 12-03; the item "close TASK-651 with this limit on record, and open one small task"). The first step is a read of the box and a design choice; it needs no code.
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
- [ ] 2. Compare the choices for containers: rootless Docker for the agent user, Podman, or no container tests in the gate; write the choice with its cost (needs 1)

### Phase 2: The box
- [ ] 3. `bun` and `pnpm` in the system paths become part of the box image through the infra repository (they are on the box since 12-01 by a hand install; operator with the infrastructure owner)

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
