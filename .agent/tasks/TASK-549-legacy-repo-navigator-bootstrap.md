# TASK-549: Legacy repo bootstrap — build real Navigator context on first run, persist it, and price it

**Status**: ✅ **12-16 15:00Z: a bootstrap delivers on the founder box (v2.344.0): two runs by the hand command, a small and a medium repository, each with exit code 0 and a filled README in the project clone (numbers in [TASK-581](TASK-581-bootstrap-unit-economics.md)). The console session has the proof line and the engine facts for its ticket of hosted documents (qf-studio/pilot-console#637, off by default). Two engine points block the turn-on, each read in the code and not shown by a run, each with no ticket yet (they wait for the founder): (1) `stageAndAmendCommit` in `internal/executor/lint.go` runs `git add -A` after a lint auto-fix that passes, with no `.agent/` exclude, so `.agent/` files that are not tracked can enter the commit of a pull request (the normal commit path drops them: `defaultExcludeDirs` in `internal/executor/git.go`); (2) the queue route hides the runs of other projects and the row of an automatic bootstrap (its project path is the workspace of the task) when the daemon runs with the default dashboard scope, so a console hold of a config push misses them. Also not proved by a run: the automatic mode (`executor.navigator.bootstrap: auto`).** Before: ✅ **12-16 13:30Z: CORRECTION of the line of 12-15 19:20Z: only the write repair (#7096, PR 7099) was in v2.343.1. The orphan sweep repair (#7097, PR 7101) is first released in v2.344.0 (12-16 13:29Z), with the repairs of TASK-687; the founder box runs v2.344.0. No bootstrap session ran on the box after `bootstrap-2026-12-15` (13:28Z, v2.343.0, failed), so no run has proved that the bootstrap delivers. Answer to the console session (12-16): render `navigator: true` in a project block; keep `executor.navigator.bootstrap` out until one run on the box is proved. Open: the cost measurement (TASK-581), with the founder's word and a spend limit.** Before: ✅ **12-15 19:20Z: both bootstrap repairs are released in v2.343.1 (15:04Z, by the release train) and the founder box runs it: the bootstrap delivers on a host with run_as_user (#7096, PR 7099) and the orphan sweep leaves a young run alone (#7097, PR 7101). The session review of PR 7101 (level high) found no blocking fault and five leftovers, two of them older than the change: the sweep can still fail a fresh run whose row has only an old event, and the reconcile at a daemon start stalls a bootstrap run in progress; one follow-up ticket comes with the founder's go. Open: the repeat of the cost measurement (TASK-581), which needs the founder's word with a spend limit.** Before: ✅ **12-15 14:10Z: the README copy and the docs routes by project name (#7076, #7077) are released in v2.343.0. The bootstrap repair for a host with run_as_user (#7096) is in a run; the orphan sweep repair (#7097) is in the queue.** Before: 🔎 **12-15 13:34Z: the cost measurement on the founder box (TASK-581) found that the bootstrap does NOT deliver on a host with run_as_user: two sessions on v2.342.0 and v2.343.0 left the README with its placeholders. Cause, proved in the session transcript (12 write tries, 13 tool errors "EACCES: permission denied"): the command runs the session in the project clone, which the daemon user owns, as the agent user. Two more faults: the report "Files written" names files that no write changed, and the orphan sweep of the daemon set the row of the second run to failed three seconds after its start. Two tickets dispatched 12-15 13:35Z (`pilot` + `no-decompose`): [#7096](https://github.com/qf-studio/pilot/issues/7096) (the bootstrap delivers with run_as_user) and [#7097](https://github.com/qf-studio/pilot/issues/7097) (the orphan sweep). `bootstrap: auto` for hosted projects stays off until both are released.** Before: ✅ **12-15 12:02Z: both tickets are merged: the README of a run reaches the project clone (#7076) and the docs routes know a configured project by its name (#7077). On main and in no release yet. Open: the release and its version number for the console session; the cost measurement (TASK-581); then the hosted config.** Before: 🚀 **12-14 21:32Z: two tickets dispatched with the founder's go (`pilot` + `no-decompose`): the README of a run reaches the project clone ([#7076](https://github.com/qf-studio/pilot/issues/7076)) and the docs routes know a configured project by its name ([#7077](https://github.com/qf-studio/pilot/issues/7077)). The founder's go covers the recommended scope rule: the docs of a project that is not the docs project of the daemon are served only with the dashboard scope "all". Open: the cost measurement (TASK-581), then the hosted config.** Before: 📝 **OPENED AGAIN 2026-12-14 20:54Z (founder: "Open") for the docs of a hosted project. A research of the code found two engine gaps, and two leg texts are written: D1 (the README of a scaffold or of a bootstrap session does not reach the project clone: the copy-back list has no README) and D2 (the docs routes do not know a project by its name). Evidence: a hosted canary answered 404 "no .agent directory" with no project and 404 "not found" for its project name. Not dispatched: the go of the founder is open. The cost measurement is TASK-581; each box step and each model spend needs a second word of the founder.** Before: ⏸ **PARKED 2026-12-04 (founder: "park for now").** No work until the founder opens it again. State at the park: the bootstrap session and the copy-back are on main (#5679, #5680, closed 10-14), with a manual trigger; the cold-start bench was not run; the console part waits on console#401; the three choices D1 to D3 have no answer. Before: 🚀 **PHASES 2+3 DISPATCHED 2026-10-14** — [#5679](https://github.com/qf-studio/pilot/issues/5679) bootstrap session (trigger config `navigator.bootstrap` default **manual** until D1 is answered) · [#5680](https://github.com/qf-studio/pilot/issues/5680) copy-back of worktree learnings. Phase 1 (cold-start bench) is a Navigator-session job, not filed. Phase 4 waits on console#401; phase 5 waits on D3.
**Created**: 2026-10-13
**Assignee**: Navigator plans · Pilot executes (pilot repo first, console second)
**Parent**: [TASK-405](archive/PILOT-CLOUD-TASKS-MOVED.md) · **Sibling**: [TASK-546](archive/PILOT-CLOUD-TASKS-MOVED.md) (pricing v3; D11 there points here) · [TASK-531](TASK-531-chat-issue-untracked-path-rewrite.md) (chat cites untracked `.agent/`)

---

## Context

**Problem**: Pilot's value is Navigator context (pitfall "Pilot without Navigator = just another Claude Code wrapper"). On a **new** project the first tickets build that context as they go. On a **legacy** repo (tenant onboarding of an existing codebase) the context never gets built, so every ticket and every chat turn re-derives the codebase from zero. Verified 2026-10-13:

- On a tenant clone Pilot scaffolds `.agent/` locally (`internal/executor/navigator.go` `Initialize`), git-ignored, never committed. The scaffold's `DEVELOPMENT-README.md` carries the three sections `loadProjectContext()` injects into every task prompt — **as placeholders**: "_Describe the major components… fill in during the first task session_", "_List the files a new session should read first_", "_Fill in the real source tree_" (`navigator.go` `contextInjectionSections`). Nothing fills them in. The injected "Project Context" on a legacy repo is skeleton text.
- No SOPs, no memories, no `graph.json` content exist, so `findRelevantSOPs` and the chat prompt's "grep graph.json and memories, cite instead of re-deriving" step are no-ops.
- `EnsureNavigatorInWorktree` (`internal/executor/worktree.go:996`) copies `.agent/` **source → worktree** before a task. No copy back was found: what a task learns in its worktree does not return to the clone, so the next task starts from the same skeleton.
- The chat is a Navigator research assistant by design (TASK-518/519). On a legacy repo each turn is a cold research session (up to 40 agent turns, 5 min) with no index to read. That is both the delivery gap and the token gap: cold context = more tokens per ticket, lower first-try green, and chat turns are not metered at all (TASK-546 D10).
- The product onboarding copy already admits it: "⚠️ No Navigator docs found… Pilot will still work, but won't know your patterns" (`product/ONBOARDING.md`).

**Goal**: a one-time, bounded **bootstrap run** on first attach of a legacy repo that writes a real `DEVELOPMENT-README.md` (components, key files, structure), seed SOPs and a starter `graph.json`; a **persistence path** so later tasks and chat turns accumulate memories instead of losing them; and a **price** for the bootstrap that is honest about its token cost.

---

## Known Pitfalls & Patterns

- **PITFALL** (100%) Navigator integration in the executor prompt is the core value; never drop the "Start my Navigator session" prefix in `BuildPrompt`. Reflected: Phase 2 only fills content; it does not touch the prompt chain.
- **PITFALL** `chat-filed-issues-cite-untracked-agent-scaffold` — `.agent/` is untracked on tenant clones; backticked `.agent/` paths get held by the base-presence gate. Reflected: the bootstrap output stays untracked unless D2 says commit; the chat prompt rule from TASK-531 stands.
- **PITFALL** GH-5221 — the installed plugin's README template lacks the three injection headers; `ensureContextSections` appends them. Reflected: Phase 2 writes into those exact headers.
- **LEARNING** `connect-means-wire-the-integration-not-create-work-in-product-repos` — bootstrap must not open PRs or file issues in the customer repo unless D2 says commit the scaffold.

---

## Decisions for the founder

| # | Question | Recommendation | Why |
|---|---|---|---|
| D1 | When does bootstrap run | **Automatically on first attach when `.agent/` is absent or still skeleton**, with a console toggle to defer | Without it the first tickets are the most expensive and least likely to ship; the toggle keeps control with the customer |
| D2 | Where the context lives | **Untracked on the box (as today) + synced to the console per org (S3/DB blob) so a box rebuild or re-provision restores it**; offer "commit `.agent/` to the repo" as an opt-in later | Committing into a customer repo on day one is intrusive; losing it on re-provision is worse |
| D3 | How bootstrap is priced | **One bootstrap counts as 10 tickets of the included allowance (its dollars go to the fair-use ceiling like any ticket); repeat bootstraps on demand cost a pack ticket each × 10** | Measured cost is unknown until Phase 1; 10 tickets ≈ $10–35 of tokens on Sonnet 5.5 is the right order for a 40-turn research session over a mid-size repo. Replace with the measured p50 after the first 10 runs |

Founder answers "D1–D3 ok" or sends changes.

---

## Acceptance Criteria

- [ ] After bootstrap, `DEVELOPMENT-README.md` on the tenant clone has non-placeholder content under `### Key Components`, `## Key Files`, `## Project Structure`, and `loadProjectContext()` injects it (test asserts no `_fill in_` text).
- [ ] `graph.json` holds ≥ 1 node per top-level package/module and ≥ 3 seed memories (patterns) written by the bootstrap; chat turns cite them (test on a fixture repo).
- [ ] Task runs write memories back: a learning recorded in a worktree is present on the clone after the task finalizes (copy-back or shared dir).
- [ ] Bootstrap is one recorded unit in the per-ticket ledger (TASK-546 Phase 1) with its tokens and cost, `kind=bootstrap`.
- [ ] Console shows "Context: bootstrapped <date>, N memories" on the instance page, with "Rebuild" behind a confirmation that states the cost in tickets.
- [ ] A legacy fixture repo (≥ 200 files, no `.agent/`) ships its first ticket first-try green with bootstrap, and the same ticket's token count is lower than without bootstrap (bench note).

---

## Implementation

### Phase 1: Measure the cold-start cost (pilot repo, bench)
- [ ] Pick two legacy fixtures (one Go, one TS, ≥ 200 files). Run 3 tickets each with the skeleton scaffold; record tokens, cost, turns, first-try result (`system/bench/` note).
- [ ] Run one chat research turn each; record tokens. These numbers set D3.

### Phase 2: Bootstrap run (pilot repo)
- [ ] `pilot navigator bootstrap [--project <path>]`: one `ExecuteChatTurn`-style read-only session with a dedicated prompt that **writes only under `.agent/`** (allowlist: read tools + `Write(.agent/**)`), fills the three injection sections, writes `system/architecture.md`, 3–10 pattern memories and a `graph.json` via the embedded `memory_writer` idiom; hard caps: 60 turns, 10 min, model = chat default.
- [ ] Runner calls it from `maybeInitNavigator()` when the README still carries a placeholder section and the project config has `navigator.bootstrap: auto` (default auto; `manual` defers).
- [ ] Mutation that must fail: remove the placeholder check → bootstrap must not re-run on an already-filled README.

### Phase 3: Persistence (pilot repo + console)
- [ ] Copy-back: on task finalize, merge `worktree/.agent/knowledge/**` and `.agent/sops/**` back to the clone (append-only, newest wins per file; never touch tracked files).
- [ ] Console: per-org `.agent/` snapshot (tar) uploaded by the daemon after bootstrap and nightly; restored by the reconciler at provision when the repo has no tracked `.agent/`. Reuse the instance-config snapshot path.
- [ ] Mutation that must fail: drop the copy-back → persistence test sees the memory missing on the clone.

### Phase 4: Metering + console UI
- [ ] Bootstrap rows in the ledger (`kind=bootstrap`, counted per D3); instance page shows context status and the Rebuild action; allowance UI counts bootstrap tickets.

### Phase 5: Copy + docs
- [ ] `product/ONBOARDING.md` "No Navigator detected" → "Pilot will build it: ~10 tickets of your allowance"; site line under "What's included"; `PRICING-MODEL.md` bootstrap note.

**Dispatch order**: 1 → 2 → 3 (pilot leg first, console leg after) → 4 → 5. Phase 4 depends on TASK-546 Phase 1 (ledger).

---

## Route (opened again 2026-12-14)

The founder opened this task again on 2026-12-14 for the docs of a hosted project: the Docs page of the console shows documents for a project of a hosted box. The steps below need no box step and no model spend.

### Phase A: The engine gaps
- [ ] A1. The README of a Navigator scaffold or of a bootstrap session reaches the project clone, so the docs routes and the next run see it (#7076)
- [ ] A2. The docs routes know a configured project by its name, and they tell "unknown project" from "no documents yet" (#7077)

### Phase A2: The bootstrap on a host with run_as_user (found by the measurement of 12-15)
- [ ] A3. The bootstrap command delivers its result on a host with run_as_user, and its report lists only files that changed (#7096)
- [ ] A4. The orphan sweep of the daemon does not fail a bootstrap run that just started (#7097)

### Phase B: Hosted projects (each step needs the founder's word)
- [ ] B1. The cost of one bootstrap session is measured on the canary (TASK-581; model spend)
- [ ] B2. The hosted config writes `navigator: true` for each project, and the bootstrap value that the founder chooses (the console; a restart of each box)

### Waits for you
- (nothing; the two decisions of 12-14 are in the status line)

---

## Legs

Two tickets. They change different packages and can run at the same time.

### LEG D1 — repo: qf-studio/pilot — title: fix(executor): the Navigator README of a run reaches the project clone — the copy-back copies DEVELOPMENT-README.md with a rule that a filled README is never replaced by a placeholder

probe: present qf-studio/pilot func[[:space:]]CopyNavigatorBackFromWorktree\(worktreePath
probe: present qf-studio/pilot func[[:space:]]copyNavigatorBackNoFollow\(worktreePath
probe: present qf-studio/pilot func[[:space:]]isNavigatorCopyBackPath\(path
probe: present qf-studio/pilot func[[:space:]]navigatorReadmeHasPlaceholder\(projectPath
probe: absent  qf-studio/pilot func[[:space:]]TestCopyNavigatorBack_ReadmeReachesTheClon[e]

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-549. With `navigator: true` on a project, the first run creates the folder `.agent/` in the WORKTREE of the run (maybeInitNavigator in `internal/executor/runner_git.go`, Initialize in `internal/executor/navigator.go`). At the end of the task the copy-back copies a fixed list of folders from the worktree to the project clone: knowledge/memories, sops and system, and it merges the knowledge graph (the list navigatorCopyBackDirs and the function CopyNavigatorBackFromWorktree in `internal/executor/worktree.go`; the variant for a second OS user is copyNavigatorBackNoFollow in `internal/executor/navigator_agent_copy.go`). The file `.agent/DEVELOPMENT-README.md` is NOT in that list.

Three effects follow:
- The docs routes of the daemon (`internal/gateway/docs.go`) read `.agent` of the clone. After the first run of a new project the clone has one seed file and no README.
- The function IsInitialized checks only the README, so each later run sees a clone that is "not initialized" and makes the scaffold again in its worktree.
- The bootstrap session in the automatic mode (maybeBootstrapNavigator calls ExecuteNavigatorBootstrap with the worktree path, `internal/executor/navigator_bootstrap.go`) fills the README in the worktree. The filled README is lost with the worktree. The guard is one time for each process, so after a restart of the daemon the PAID session can run again for the same project.

The command `pilot navigator bootstrap` writes into the clone directly and has no such gap.

The copy-back has rules that must stay: it never writes a path that git tracks in the clone, it does not copy a tracked file that the run did not change, it never deletes, and it writes each file in one step. The check of a clean project root (`internal/executor/finish_tripwires.go`, isNavigatorCopyBackPath) lets untracked files of the copy-back list pass.

## Scope

1. The copy-back also handles the ONE file `.agent/DEVELOPMENT-README.md`, with the rules of the list above and one more rule for this file:
   - The clone has no README: copy it.
   - The clone has a README: copy only when the README of the clone has a placeholder section (navigatorReadmeHasPlaceholder) AND the README of the worktree has none. A filled README is never replaced by a placeholder, and a filled README is never replaced by a different filled README.
   - git tracks the README in the clone: never write it.
2. The same rule in BOTH functions: CopyNavigatorBackFromWorktree and copyNavigatorBackNoFollow. Put the decision in one helper that both call, so the two cannot differ.
3. `internal/executor/finish_tripwires.go`, isNavigatorCopyBackPath: the path `.agent/DEVELOPMENT-README.md` counts as a copy-back path, so an untracked README in the clone is not "dirt" of the project root.
4. No change of the commit step: `.agent/` stays out of each commit and each pull request (the list defaultExcludeDirs of `internal/executor/git.go`).
5. Do NOT add `.nav-config.json`, the folder tasks or the folder of the context markers to the copy-back.
6. The count that the copy-back returns includes the README when it was written. The log line of the copy-back names it.
7. `.agent/system/FEATURE-MATRIX.md`: the row of the Navigator copy-back names the README and its rule.
8. Tests, table-driven, in the test files of the copy-back (`internal/executor/navigator_copyback_test.go` and the test file of the no-follow variant); each case for BOTH functions:
   - TestCopyNavigatorBack_ReadmeReachesTheClone: the clone has no `.agent`; after the copy-back the clone has the README of the worktree.
   - The clone README has a placeholder and the worktree README is filled: replaced.
   - The clone README is filled and the worktree README has a placeholder: kept, byte for byte.
   - Both filled and different: kept.
   - git tracks the README in the clone: untouched (extend TestCopyNavigatorBackFromWorktree_RefusesGitTrackedPaths).
   - A README that is a symbolic link in the worktree is not followed by the no-follow variant (the rule that the variant has for its other paths).
   - The tripwire: an untracked `.agent/DEVELOPMENT-README.md` in the clone does not fail the clean-root check; a different untracked Markdown file at the top of that folder still does.
   - One test through the real functions: a scaffold in a worktree (Initialize), then the copy-back, then IsInitialized of the CLONE is true.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'CopyNavigatorBack|NavigatorCopy|FinishTripwire|RootClean|NavigatorBootstrap'` passes; paste the output into the PR body.
- [ ] Copy the README with no placeholder check -> the case of the filled clone README fails
- [ ] Change only one of the two functions -> a case of the other function fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A change of the bootstrap session, of its mode or of its limits. A budget key for the bootstrap. A run of the bootstrap in the clone in place of the worktree. The docs routes of the gateway. A commit of `.agent/` into a repository. The hosted config.

## Refs

- Navigator TASK-549 in this repo
- GH-5679, GH-5680 (the bootstrap session and the copy-back)

---

### LEG D2 — repo: qf-studio/pilot — title: feat(gateway): the docs routes know a configured project by its name — tree, file, search and summary take the name or the path of a project of the daemon, and never a path that is not in the config

probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleGitGraph\(
probe: present qf-studio/pilot gitGraphProjects[[:space:]]+comms\.ProjectSource
probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Server\)[[:space:]]handleDocsTree\(
probe: absent  qf-studio/pilot func[[:space:]]TestDocsProjectByNam[e]

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-549. The docs routes of the daemon (`internal/gateway/docs.go`: the tree, one file, the search and the summary) read the folder `.agent` of ONE project path, which the start code sets with SetDocsProjectPath. The function resolveDocsAgentRoot compares the query value project, as a path, with that one path. A project NAME never matches. On a hosted box on 2026-12-14 the route answered 404 {"error":"not found"} for the name of its own project, and 404 {"error":"no .agent directory"} with no project value. The console knows a project by its name.

A second route already resolves a project by name in a safe way: handleGitGraph in `internal/gateway/dashboard.go` reads the project from the registry gitGraphProjects (the type comms.ProjectSource: GetProjectByName, which ignores the letter case, and ListProjects). The value of the request never becomes a path; the path comes only from the config. Both start sites set that registry, and a test pins the wiring (`cmd/pilot/docs_wiring_test.go`).

The daemon has a dashboard scope: with the start flag --dashboard-scope all its queue, history and ticket routes serve each project; without it they serve one project. Read how the server stores this scope (the routes of `internal/gateway/events.go` use it).

The founder's rule (2026-12-14, the recommended choice; check the task document for a later answer): the docs of a project that is NOT the docs project of the daemon are served only when the dashboard scope is all. The own project is served by its path or by its name in each scope.

## Scope

1. resolveDocsAgentRoot resolves the query value project in this order:
   - No value: the docs project of the daemon, as today.
   - The value matches the docs project path (the compare of today): that project.
   - The value is the name of a configured project (GetProjectByName of the registry): the path of that project from the config.
   - The value, as a canonical path, is the path of a configured project (ListProjects): that project.
   - Else: 404 with the body of today for an unknown project ("not found").
2. The scope rule: when the resolved project is not the docs project of the daemon and the dashboard scope is not all, answer 404 "not found" (the same body as an unknown project, so the answer does not tell that the project exists).
3. With no registry set (nil), the function works as today.
4. The path of the answer comes ONLY from the config or from SetDocsProjectPath. No value of the request is joined into a path. Each guard of today stays: the stat of `.agent`, the file path check with resolved symbolic links, the limit of 512 KB with status 413, and Markdown files only.
5. A known project with no folder `.agent` answers 404 {"error":"no .agent directory"}, as today for the docs project. An unknown project answers 404 {"error":"not found"}. Keep the two bodies different; a comment says that the console reads the difference.
6. One change in the resolver covers the four routes; check each of the four call sites.
7. `internal/mcpserver/tools.go`: the description of the argument project of pilot_docs_search says "the name or the path of a configured project". `docs/content/features/mcp-server.mdx` when it names the argument. `.agent/system/FEATURE-MATRIX.md`: the row of the docs routes names the lookup by name and the scope rule.
8. Tests, table-driven, in `internal/gateway/docs_test.go`, with a fake registry of two projects in temporary directories (one with `.agent`, one without). Test names begin with TestDocsProjectByName:
   - The name of the docs project, in a different letter case: its tree.
   - With the scope all: the second project by name and by path: its answer; the project with no `.agent`: "no .agent directory".
   - With the scope of one project: the second project by name and by path: "not found".
   - An unknown name, the value "../x", an absolute path that is not in the config: "not found", and no file outside the two projects is read.
   - No registry: the answers of today.
   - The same name case for the routes of one file, of the search and of the summary.
   - A file over 512 KB of the second project: 413.
   - The wiring test of `cmd/pilot/docs_wiring_test.go` still passes; extend it when the resolver needs a new setter.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ ./internal/mcpserver/ ./cmd/pilot/ -run 'Docs|MCPServer'` passes; paste the output into the PR body.
- [ ] Join the request value into a path -> the case of the value "../x" fails
- [ ] Remove the scope rule -> the case of the second project with the scope of one project fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A change of what the tree lists or of the file limits. A docs source that is not `.agent`. The Navigator scaffold, the copy-back and the bootstrap. A config key. The console.

## Refs

- Navigator TASK-549 in this repo
- GH-5003 (the shared body of an unknown project and a missing file)

---

### LEG D3 — repo: qf-studio/pilot — title: fix(executor): the bootstrap command delivers its result on a host with run_as_user — the session runs in an agent workspace and its files come back to the project, and the report lists only files that changed

probe: present qf-studio/pilot func[[:space:]]\(r[[:space:]]\*Runner\)[[:space:]]ExecuteNavigatorBootstrap\(ctx
probe: present qf-studio/pilot func[[:space:]]copyNavigatorToAgentWorkspace\(sourceRepo
probe: present qf-studio/pilot func[[:space:]]navigatorFilesWritten\(projectPath
probe: present qf-studio/pilot func[[:space:]]isNavigatorCopyBackPath\(path
probe: absent  qf-studio/pilot func[[:space:]]TestNavigatorBootstrap_RunAsUserDeliversIntoTheProjec[t]

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-549. Proof on a production host on 2026-12-15 (versions 2.342.0 and 2.343.0, the config value run_as_user of the Claude Code executor set to a second Unix user): the command `pilot navigator bootstrap --project PATH` on a fresh clone ran an agent session of 55 to 70 seconds, used 8,000 to 12,000 output tokens, printed "Files written (2)" and left NOTHING in the project: the README still had its three placeholder sections, the knowledge graph was empty, no architecture note and no memory existed. The transcript of the session has 12 write tries and 13 tool errors, each one "EACCES: permission denied" on a path under the folder .agent of the project.

The cause, read in the code of v2.343.0:
- ExecuteNavigatorBootstrap (`internal/executor/navigator_bootstrap.go`) starts the session with the project path as its working directory. With run_as_user, the model process is the agent user (the wrapper of `internal/executor/agent_command.go`). The project clone and the scaffold of .agent are owned by the daemon user with the modes 755 and 644, so the agent user cannot write there.
- A TASK run does not have this fault: the runner creates an agent workspace that the agent user owns (createAgentWorkspace in `internal/executor/agent_workspace.go`, called only from `internal/executor/runner.go`), copies the Navigator files into it (copyNavigatorToAgentWorkspace in `internal/executor/navigator_agent_copy.go`) and copies the results back at its end (the copy-back functions of `internal/executor/worktree.go` and of that file; they have the README since GH-7076). The command path does none of this.
- The report "Files written" (navigatorFilesWritten) lists each path of a Write or Edit tool call that exists on disk. A refused write also has a tool call, and the scaffold made the files, so the report names files that no write changed.
- The check of a clean project root (checkRootClean in `internal/executor/finish_tripwires.go`) reports a violation after EACH bootstrap of a fresh clone: the scaffold makes the untracked files .nav-config.json, .gitignore and tasks/.gitkeep in the folder .agent, and isNavigatorCopyBackPath does not know them.

## Scope

1. ExecuteNavigatorBootstrap: when run_as_user is set (read how the runner decides it for a task), the session does NOT run in the project path. Prepare a place that the agent user owns and can write, with the project files to read and the folder .agent to write, by the SAME functions that a task run uses for its agent workspace where they fit; when they need a git branch or a worktree that a bootstrap does not have, add the smallest helper beside them (a copy of the project tree without the folder .git is enough to read; say in the pull request what you chose and why). Run the session there. After the session, copy the folder .agent results back into the project with the copy-back function of the no-follow variant (so the rules of GH-7076 apply: a tracked path is never written, a filled README is never replaced by a placeholder, nothing is deleted). Remove the work place at the end, also after an error.
2. Without run_as_user nothing changes: the session runs in the project path as today.
3. When the work place cannot be made, the command fails BEFORE the model starts, with an error that names the cause; no token is spent.
4. The check of the placeholders and the report after the session read the PROJECT (after the copy-back), not the work place.
5. navigatorFilesWritten: the report lists a file only when its content changed in the project between the start of the command (after the scaffold) and its end (compare a hash or the size and the time of each file under .agent, taken before the session). A file that no write changed is not listed. When a write tool call had no effect, add one line to the summary of the command: "N write calls had no effect" with the count.
6. The summary of the command says "No file changed" in place of an empty list, and the command ends with exit code 1 when the session ran and no file changed (today it ends with 0).
7. `internal/executor/finish_tripwires.go`, isNavigatorCopyBackPath: the three scaffold files of the folder .agent (.nav-config.json, .gitignore, and a .gitkeep file in a folder of the scaffold) count as Navigator paths, so the check does not report a fresh scaffold. A different untracked file at the top of the folder .agent still counts as a violation.
8. The automatic bootstrap inside a task run (maybeBootstrapNavigator) already runs in the agent workspace of the task; do not change its place. It uses the new report of point 5.
9. `docs/content` (the page that names the command `pilot navigator bootstrap`, when one exists) and `.agent/system/FEATURE-MATRIX.md`: the row of the Navigator bootstrap says that the command works with run_as_user and what its report means.
10. Tests, table-driven. Use the test doubles that the tests of the agent workspace and of run_as_user use today (a fake of the agent command, no real second user):
    - TestNavigatorBootstrap_RunAsUserDeliversIntoTheProject: with run_as_user set and a fake model that writes a filled README, an architecture note under system and one memory file into ITS working directory: after the command the PROJECT has the three files, the working directory of the fake was not the project path, and the work place is gone.
    - The same with a fake model that fails: the work place is gone and the project has no new file.
    - Without run_as_user the fake runs in the project path (the behaviour of today).
    - The report: a fake model that makes a Write tool call whose write fails: the list is empty, the line "1 write calls had no effect" is in the summary, and the exit code is 1. A fake that changes one file: only that file is listed.
    - The tripwire: a fresh scaffold in a clean clone gives no violation; an extra untracked file at the top of .agent gives one.
    - A tracked README in the project is not written by the copy-back of the bootstrap.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ ./cmd/pilot/ -run 'NavigatorBootstrap|FinishTripwire|RootClean|CopyNavigatorBack|AgentWorkspace|NavigatorCmd'` passes; paste the output into the PR body.
- [ ] Run the session in the project path with run_as_user set -> TestNavigatorBootstrap_RunAsUserDeliversIntoTheProject fails
- [ ] List each path of a write tool call again -> the case of the failed write fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A change of the bootstrap prompt, of its tools, of its turn and time limits or of its model. A budget key. The orphan sweep of the autopilot (a second issue). A change of the ownership or of the modes of a project clone. The agent workspace of a task run.

## Refs

- Navigator TASK-549 in this repo
- GH-7076 (the README in the copy-back)

---

### LEG D4 — repo: qf-studio/pilot — title: fix(autopilot): the orphan sweep does not fail a run that just started — a running row with no event is left alone until it is older than the stale limit, so a bootstrap run keeps its real status

probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Controller\)[[:space:]]sweepOrphanedRunningExecutions\(
probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]FindOrphanedRunningExecutions\(
probe: present qf-studio/pilot func[[:space:]]\(r[[:space:]]\*Runner\)[[:space:]]beginBootstrapExecution\(
probe: absent  qf-studio/pilot func[[:space:]]TestSweepOrphanedRunning_LeavesAYoungRowWithNoEven[t]

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-549. Proof on a production host on 2026-12-15: the command `pilot navigator bootstrap` created its execution row (task id "bootstrap-" and the date, status running) at 13:28:07Z. At 13:28:10Z the row was failed, while the session ran until 13:29:18Z. At its end the command logged "CAS-guarded write rejected: row already terminal ... attempted_status=completed current_status=failed". The daemon of that host had started about one minute before.

The cause, read in the code of v2.343.0: sweepOrphanedRunningExecutions in `internal/autopilot/controller.go` runs at each scan for merged pull requests, also at the scan of the daemon start. It takes each row with the status running whose task id the dispatcher of THIS daemon does not run (FindOrphanedRunningExecutions in `internal/memory/store.go`). It skips a row whose last event is newer than its stale limit; a row with NO event is not skipped, and the age of the row is never read. It then sets the row to failed with the text "orphaned running execution: no live process and no merged PR found" (ResolveOrphanedRunningExecution).

A bootstrap run is such a row: the command, or the automatic bootstrap inside a task run, records it with its own task id (beginBootstrapExecution in `internal/executor/navigator_bootstrap.go`) and writes no event. The dispatcher never has that id. So each sweep during a bootstrap fails its row, also for the automatic bootstrap of a hosted project. The usage data then shows a failed run for a session that worked.

## Scope

1. The sweep leaves a running row alone when it has no event AND it is younger than the stale limit that the sweep uses for the last event (read the constant; do not add a second limit). The age is the start time of the row when it has one, else its creation time. A row with no event that is OLDER than the limit is resolved as today.
2. Put the rule where the candidates are chosen or where they are skipped, in one place, with a comment that names the case (a run that a different process started, or a run that has no event yet).
3. beginBootstrapExecution records one execution event at its start (the stage name in the style of the stages that exist, for example the start of the bootstrap), so the row has a heartbeat for the sweep and for the run story. Check that an event for a row with this task id does not break a reader of events.
4. No change of ResolveOrphanedRunningExecution, of the boot reconcile of the dispatcher or of the stale check of the dispatcher.
5. Tests, table-driven, in the test file of the sweep and of the store query:
   - TestSweepOrphanedRunning_LeavesAYoungRowWithNoEvent: a running row with no event, 10 seconds old, a task id that the dispatcher does not run: after the sweep it is still running.
   - The same row older than the stale limit: resolved as today (failed, or completed with a merged pull request).
   - A running row with a fresh event: left alone (the case of today).
   - A row with the task id of a bootstrap and the start event of point 3: left alone while it is young.
   - The existing tests of the sweep pass; change only an assert that the new rule makes wrong, and name each such change in the pull request.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ ./internal/memory/ ./internal/executor/ -run 'SweepOrphaned|OrphanedRunning|NavigatorBootstrap'` passes; paste the output into the PR body.
- [ ] Remove the age rule -> TestSweepOrphanedRunning_LeavesAYoungRowWithNoEvent fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A change of the stale limit. A new status. The usage data of a bootstrap. The work place of the bootstrap session (a second issue). A link of the bootstrap row to the task that started it.

## Refs

- Navigator TASK-549 in this repo
- GH-4423 (the guard of a terminal row)

---

## Out of Scope

- Committing `.agent/` into customer repos by default (D2 opt-in later).
- Installing the Navigator plugin on tenant boxes (the research method stays embedded in prompts, per TASK-519).
- Changing `BuildPrompt` structure or the "Start my Navigator session" prefix.
- Multi-repo orgs sharing one context (one `.agent/` per project path, as today).

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|---|---|---|---|
| Bootstrap engine | separate Python tool on the box, Claude Code session with write allowlist, run `nav-init` plugin | Claude Code session, writes limited to `.agent/**` | Plugin is not on tenant boxes; a session reuses `ExecuteChatTurn` plumbing and the chat prompt's research method |
| Trigger | manual only, auto on first attach, auto on first ticket | Auto on first attach with a deferral toggle | First ticket is the worst moment to pay cold-start; attach has idle time |
| Persistence | commit to repo, box-local only, console snapshot | Console snapshot + box-local | Survives re-provision without touching the customer's git history |
| Pricing unit | free, flat $, N tickets | N tickets (D3) | Fits the ticket vocabulary; no new price object |

---

## Verify

```bash
go test ./internal/executor/ -run 'Bootstrap|ContextSections|NavigatorCopyBack' -count=1
# bench: cold vs bootstrapped on the two fixtures, tokens + first-try result → system/bench/legacy-bootstrap-<date>.md
```

---

## Done

- [ ] Fixture repos ship first ticket first-try green after bootstrap; bench note shows the token delta.
- [ ] Memory written in a worktree is present on the clone after finalize.
- [ ] Ledger shows a `bootstrap` row with cost; allowance UI counts it.
- [ ] Onboarding copy and pricing doc updated.

---

## Refs

- `internal/executor/navigator.go` (`Initialize`, `contextInjectionSections`, `ensureContextSections`), `internal/executor/prompt_builder.go:219` (`loadProjectContext`), `internal/executor/worktree.go:996` (`EnsureNavigatorInWorktree`), `internal/executor/chat_prompt.go`, `internal/executor/chat_turn.go`
- `product/ONBOARDING.md` § "No Navigator Detected"; `system/side-chat-navigator.md`
- TASK-546 D10/D11, TASK-518/519 (chat as Navigator), TASK-531 (untracked `.agent/` citations)

---

**Last Updated**: 2026-10-14

## Refs

- D1 → https://github.com/qf-studio/pilot/issues/7076
- D2 → https://github.com/qf-studio/pilot/issues/7077
- D3 → https://github.com/qf-studio/pilot/issues/7096
- D4 → https://github.com/qf-studio/pilot/issues/7097
