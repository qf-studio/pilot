# TASK-664: Parallel runs — two tickets of one project run at the same time, behind a config value that defaults to one

**Status**: ✅ **COMPLETE 12-16 18:45Z (founder decision 12-16: close after the week).** Final read of the box with the limit 3, window 12-09 17:40Z to 12-16 17:40Z (the box DB and the daemon log through SSM, `sar -q`, the metrics route). Finished rows: the pilot project 57, each completed; the console 20, each completed; the console UI 45: 37 completed, 2 held for a person (GH-634, GH-638, 12-11), 2 superseded, 1 failed (GH-697, 12-14; its second run merged), 1 stalled (GH-684, 12-13), 1 infra (GH-625, 12-09), 1 declined. Starts of one project less than 60 seconds apart: 4. Conflicting pull requests: 0 (the counter `pilot_prs_conflicting_total` is 0; no conflict line in the log). Daemon log: no line of the stale sweep ("Marking stale running task as stalled", "Task stalled"); 18 error lines, none names a parallel run (16 are the kept and removed workspaces of GH-6987). CPU, 4 cores, 1-minute load, mean for each day 12-09 to 12-16: 1.48 / 0.28 / 0.54 / 0.66 / 0.35 / 0.86 / 0.60 / 0.48; peak 14.09 on 12-09 (the day of the release with the limit 3) and below 9.2 on each later day; samples above 4: 15 / 1 / 2 / 7 / 2 / 7 / 2 / 3 of 143. Memory: 12 GB of 15 available. Queue wait: the metric gives a sum and a count only (mean 13.6 minutes over 1,002 runs; 15 minutes at the read of 12-08), so the 90th percentile of the last acceptance line has NO reading; that line is closed as not measurable. Not explained by this read: the stalled row GH-684 has no stale sweep line in the log. Known limit from 12-16 (TASK-689): `use_worktree: false` with a run limit above one runs the tickets in one clone. The repo primer of the side tracks was never started; it needs its own task when the founder wants it.** Before: 🔎 **12-16 14:50Z: read of the box with the limit 3, 12-09 17:40Z to 12-16 14:50Z (the week ends 17:40Z; through `pilot mcp` and `sar -q`): 108 finished rows of the three projects, 107 completed, 1 failed (GH-697 of the console UI, 12-14; its second run merged); no "as stalled" line and no error line that names a parallel run since 12-13 12:55Z; CPU load mean 0.35 / 0.86 / 0.60 / 0.27 on 12-13 to 12-16, peak 6.83, samples above 4: 2 / 7 / 2 / 0 of 143 for each day; memory 11 GB of 15 available. Not read: the conflicting pull requests. No direct reading exists for the 90th percentile of the queue wait. At the start of 12-16 13:29Z the daemon removed three kept workspaces of GH-6987 older than 7 days ("its commits are lost"). Open: the final read after 17:40Z and the founder's word to close the task.** Before: ✅ **12-13 13:25Z: the first read of the box with the limit 3 is done (window 12-09 17:40Z to 12-13 12:55Z, read through `pilot mcp` and `sar -q`).** 48 finished rows, each `completed` (this repository 14, console 13, console UI 21); no `failed` row; two `needs_human` rows in the 50 newest (GH-634 and GH-638 of the console UI, 12-11). The daemon log has no stalled line ("Marking stale running task as stalled", "Task stalled", "transitioning to stalled"). It has 21 error lines and none names a parallel run: 16 are the four kept workspaces of GH-6987 (the same four at each daemon start), 5 are "CAS-guarded write rejected: row already terminal". Two tickets of this repository started 19 seconds apart on 12-12 19:23Z (GH-7028, GH-7027) and both completed. CPU, 4 cores, 1-minute load: mean 0.28 / 0.54 / 0.66 on 12-10 / 12-11 / 12-12; peak 7.88 / 7.66 / 9.15; samples above 4: 1 / 2 / 7 of 143 for each day. Memory available: 11 GB of 15. Open: the one-week window of the acceptance list. Before: ✅ **12-12 19:23Z: released in v2.337.0 (12-09 15:03Z); the box config has `max_concurrent_runs: 3`. The box runs v2.339.0 since 12-12 15:21Z. Open: the first-day read of the box (CPU load, failed and stalled rows).** Before: ✅ **12-08 18:08Z: each code step is merged: the default of 3 (#6958 → PR#6964), reviewed after the merge, no defect; it goes into the release of 12-09. After that release EACH project of a host with no value runs up to three tickets at the same time (the collision rule decides each second and third start).** Open: step 17 (the first-day read on the box: CPU load, failed and stalled rows). Before: 🚀 **12-08 17:30Z: the maximum 3 is released (#6941 → PR#6949, merged 14:29Z, reviewed, no defect; v2.336.0 on the box since about 15:20Z). The box config has `max_concurrent_runs: 3` since 16:34Z (founder word: "change to 3 after release"); the daemon reads it at its next start, at the latest with the release of 12-09 (three runs were active, so no restart).** The default of 3: PR#6953 of #6942 failed one CI test that has no relation to the change (a firewall probe test that fails by chance); its fix ticket #6954 could not push in five runs (TASK-674). The session closed #6942 and #6954 at 17:24Z and filed the same text again as [#6958](https://github.com/qf-studio/pilot/issues/6958). Before: 🚀 **12-08 13:53Z: the window closed with a pass, and the founder decided: parallel runs are the normal behaviour and the limit is 3.** Two tickets are dispatched: the fixed maximum goes from 2 to 3 ([#6941](https://github.com/qf-studio/pilot/issues/6941)), and a project with no value takes a global default of 3 ([#6942](https://github.com/qf-studio/pilot/issues/6942), after the first). The window read of 12-08 10:37Z (box, read-only): 5 second-run starts (none after 12-04), 0 conflicting pull requests; rows of the pilot project since 12-01 09:38Z: 25 completed, 1 needs a person, 0 failed, 0 stalled; all projects: 57 completed, 5 failed, 1 stalled, 1 superseded, 1 needs a person; queue wait: mean 15 min over the last 1000 runs (the metric gives a sum and a count, so the p90 of the last criterion has NO direct reading); memory: 12.5 GB of 15.8 GB available, run peak p99 370 MB. The value 2 stays on the box until the two tickets are released; then the box gets 3 (a config change with a restart, founder word needed). Not measured: CPU load of three runs with their gates on 4 CPUs. Before: 📅 **Check date 2026-12-08 (founder go, 12-04):** on that day the session brings one line of state, and the founder gives a go, a new date or a park. The week report of the window comes on that day, after 09:38Z, with the question whether the value 2 stays. Before: 🚀 **12-01 12:10Z: the first two runs side by side completed (#6854 and #6855, started 11:26Z; no error line, no conflict). The push gate change merged (#6855 → PR#6857, 11:53Z) and is reviewed after the merge, no defect. The test change merged (#6854 → PR#6858, 12:00Z) and is reviewed after the merge, no defect. No ticket of this plan is open. The throughput roadmap shows the window. Nothing waits for the founder; next: the daily read of the window to 12-08.** Before: **12-01 11:26Z: the window is proven and runs. The daemon wrote "Project worker runs tickets in parallel" with `max_concurrent_runs=2` for the pilot project at 09:40:19Z (the first pilot ticket after the restart); the gauge `pilot_project_inflight_runs` showed 1; 0 error lines after the restart. No second run beside a run yet (one ticket in the queue). The push gate ticket [#6852](https://github.com/qf-studio/pilot/issues/6852) was HELD before a pull request at 10:34Z (`needs_human`): its change of the gate and the Makefile was right, but its run also changed the executor test TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts, and the ticket text put each test out of scope, so the review before the pull request blocked it and no time was left for a fix round. The test change points to a real fault of that test (merged with #6843): it wants the start of A before C, but each run has its own goroutine (startRun), so the order is not fixed; on the loaded box C came first. Three acceptance lines of the ticket (`bash -n`, `grep -c`) were not in the allowlist of evidence commands and landed in "Not verified". Two fresh tickets replace it (dispatched 11:26Z, the old one closed as replaced): [#6855](https://github.com/qf-studio/pilot/issues/6855) the gate timeout with a limit of two files and no Go file; [#6854](https://github.com/qf-studio/pilot/issues/6854) the test accepts each order of its two first starts.** Before: **12-01 09:39Z: THE WINDOW RUNS (step 13). The founder said "Approved, go both" (12-01, for the window and for the push gate ticket). On the box the pilot project has `max_concurrent_runs: 2` since 09:37Z (one inserted line after its path line; the copy before the change is `~/.pilot/config.yaml.bak-20261201-before-parallel-window`); the daemon restarted 09:37:46Z to 09:38:11Z with an empty queue, version 2.331.0, no error line after the start. The window ends 12-08 09:38Z. Stop rule: the first run that fails with a cause that names the second run. To go back: remove the line (or put the copy in place) and run the restart helper. The INFO line "Project worker runs tickets in parallel" comes with the first pilot ticket after the restart (the worker is made at that moment); that ticket is the push gate ticket [#6852](https://github.com/qf-studio/pilot/issues/6852) (a 25-minute package timeout in `scripts/pre-push-gate.sh`), dispatched at this time.** Before: **12-01 09:09Z: release v2.331.0 holds each code ticket of the plan and runs on the founder box. The tag reached GitHub at 08:59Z, the release was published at 09:02Z, the box shows 2.331.0 since 09:09Z; `git tag --contains 389998ed6` names `v2.331.0`. The second tag push failed at 08:39Z: the package `internal/executor` reached the default 10-minute test timeout under `-race` on the laptop (no failed assertion; the test in flight was 4 seconds old). The third push ran the full gate with `GOFLAGS=-timeout=25m` and passed (1148 s; the test step 1094 s); no `--no-verify`. No project has `max_concurrent_runs: 2`. Open: the founder's word "window go" for step 13.** Before: **12-01 08:31Z: the founder said "let's release it" (08:09Z). The tag `v2.331.0` is on the green head of main `ec54e6d68` (local tag, 08:10Z). Its first push failed in the local push gate at 08:24Z (the output was not kept); the second push runs from a worktree of the tagged commit with the whole gate output in a file. The tag is NOT on GitHub yet; the box runs 2.330.0. No `--no-verify` without the founder's word ("tag no-verify go"); the release train of about 15:05Z is the other way.** **Each code ticket of the plan is merged and reviewed (steps 1 to 12 and 14); the founder confirmed it (12-01 08:28Z). Open: the release on the box, then the founder's word "window go" for step 13.** Before: **2026-12-01 01:55Z — stop, pause and drain with two runs (tests only) merged ([#6843](https://github.com/qf-studio/pilot/issues/6843) → PR#6848) and is reviewed after the merge, no defect. Each code ticket of the plan is merged: steps 1 to 12 and 14, and the fix of the daemon review (issue 6841). Open: a release, the box version, then the founder's word for the one-week window (step 13).** Before: 2026-12-01 01:13Z — the daemon review ticket for the worker pool merged ([#6841](https://github.com/qf-studio/pilot/issues/6841) → PR#6846) and is reviewed: the stale-row reap now takes the row of a run that panicked with the limit 2.** Before: **2026-12-01 00:39Z — the branch rule of the collision function merged ([#6839](https://github.com/qf-studio/pilot/issues/6839) → PR#6844) and is reviewed after the merge, no defect. (12-01.) The daemon's own review of the worker pool filed issue 6841: a run that panics with the limit 2 keeps its row running, because the stale-row reap skips a project with a live worker; the session's review did not find it.** Before: 2026-11-30 23:53Z — dispatched: stop, pause and drain for each run ([#6843](https://github.com/qf-studio/pilot/issues/6843)).** Before: 2026-11-30 23:47Z — the worker pool merged ([#6835](https://github.com/qf-studio/pilot/issues/6835) → PR#6840) and is reviewed after the merge, no defect. A real host starts no second run until the branch rule fix (issue 6839) merges.** Before: 2026-11-30 23:11Z — dispatched: the branch rule of the collision function ([#6839](https://github.com/qf-studio/pilot/issues/6839)).** Before: 2026-11-30 23:08Z — the gauge pilot_project_inflight_runs merged ([#6830](https://github.com/qf-studio/pilot/issues/6830) → PR#6837) and is reviewed after the merge, no defect. ** Before: 2026-11-30 22:00Z — dispatched: the worker pool ([#6835](https://github.com/qf-studio/pilot/issues/6835)).** Before: 2026-11-30 21:57Z — the function that says whether two tickets can run together (no caller yet) merged ([#6825](https://github.com/qf-studio/pilot/issues/6825) → PR#6833) and is reviewed after the merge, no defect. ** Before: 2026-11-30 21:28Z — the run limit reaches the worker (nothing reads it yet) merged ([#6824](https://github.com/qf-studio/pilot/issues/6824) → PR#6831) and is reviewed after the merge, no defect. ** Before: 2026-11-30 21:03Z — dispatched: the in-flight metric ([#6830](https://github.com/qf-studio/pilot/issues/6830)).** Before: 2026-11-30 20:54Z — the claim of a queued row merged ([#6823](https://github.com/qf-studio/pilot/issues/6823) → PR#6827) and is reviewed after the merge, no defect. ** Before: 2026-11-30 19:25Z — dispatched: the run limit reaches the worker ([#6824](https://github.com/qf-studio/pilot/issues/6824)); the function that says whether two tickets can run together ([#6825](https://github.com/qf-studio/pilot/issues/6825)).** Before: 2026-11-30 19:22Z — dispatched: the claim of a queued row ([#6823](https://github.com/qf-studio/pilot/issues/6823)).** Before: 2026-11-30 19:18Z — the run of one ticket in its own method (a pure move) merged ([#6816](https://github.com/qf-studio/pilot/issues/6816) → PR#6820) and is reviewed after the merge, no defect. ** Before: 2026-11-30 18:34Z — the cleanup of stale worktrees merged ([#6811](https://github.com/qf-studio/pilot/issues/6811) → PR#6819) and is reviewed after the merge, no defect. Phase 1 is complete.** Before: 2026-11-30 18:03Z — the agent workspace takes the creation lock merged ([#6810](https://github.com/qf-studio/pilot/issues/6810) → PR#6817) and is reviewed after the merge, no defect. ** Before: 2026-11-30 17:31Z — dispatched: the run of one ticket in its own method ([#6816](https://github.com/qf-studio/pilot/issues/6816)).** Before: 2026-11-30 17:27Z — the running set of the project worker merged ([#6807](https://github.com/qf-studio/pilot/issues/6807) → PR#6814) and is reviewed after the merge, no defect. ** Before: 2026-11-30 16:20Z — the config value max_concurrent_runs (no reader yet) merged ([#6806](https://github.com/qf-studio/pilot/issues/6806) → PR#6809) and is reviewed after the merge, no defect. ** Before: 2026-11-30 16:16Z — dispatched: the agent workspace takes the creation lock ([#6810](https://github.com/qf-studio/pilot/issues/6810)); the cleanup of stale worktrees ([#6811](https://github.com/qf-studio/pilot/issues/6811)).** Before: 2026-11-30 16:13Z — one creation lock for each repository merged ([#6804](https://github.com/qf-studio/pilot/issues/6804) → PR#6808) and is reviewed after the merge, no defect. It was the first run with the Jev acceptance gate in enforce mode: 4 items, 4 agreed with the regex, no wrong line from the gate.** Before: 2026-11-30 15:42Z — dispatched: the config value max_concurrent_runs ([#6806](https://github.com/qf-studio/pilot/issues/6806)); the running set of the project worker ([#6807](https://github.com/qf-studio/pilot/issues/6807)).** Before: 2026-11-30 15:37Z — the first ticket is dispatched ([#6804](https://github.com/qf-studio/pilot/issues/6804)): each WorktreeManager of one repository shares one creation lock. The second ticket (the agent workspace takes the same lock) is specified and waits for the first.
**Created**: 2026-11-30
**Assignee**: Pilot (the tickets), the session (the reads, the box window)

---

## Context

**Problem**:
Pilot runs one ticket at a time for each project. The baseline of 2026-11-30 (`.agent/system/throughput-roadmap.md`): a ticket waits under one minute at the median but 60 minutes at the 90th percentile, because it waits behind the running ticket of its project. A run takes 18 minutes at the median. 93 % of the runs are one complexity class, so a fast lane has almost no tickets to carry. The founder word of 2026-11-30 ("go next" on the list with the recommended order) starts the program with parallel runs.

The serial point is the project worker of the dispatcher (`internal/executor/dispatcher.go`: one worker for each project path; its queue function takes the oldest queued row and runs it to the end before the next). Projects already run beside each other. `orchestrator.max_concurrent` is not a run limit: it limits poller goroutines that wait for a run.

Nothing in the code is ready for two runs of one repository:
- Each run builds its own WorktreeManager (`internal/executor/runner.go`), so the creation lock of the manager (createMu, the guard of the git race of issue 1312) is never shared.
- With the agent user (run_as_user, on at the founder box) a run gets its own clone, but its creation still runs git commands in the daemon's repository (a fetch, a commit lookup, the transport of the base) with no lock.
- The cleanup of stale worktrees scans by a name match and uses the branch main.
- Several readers of the dispatcher assume one running row for each project.
- The scope-overlap hold of the SDK poller reads paths from the ticket text; a ticket with no path counts as disjoint from each other ticket.
- No check of free memory stands before a second run.

**Goal**:
One project can run two tickets at the same time when its config says so. The default stays one run, and each ticket before the last has no effect until that value is raised. The 90th percentile of the queue wait falls well below 60 minutes with no rise in conflicting pull requests, failed runs or memory pressure.

---

## Known Pitfalls & Patterns

- **PITFALL** (90%, mem-101): the project worker is the one serial point; `orchestrator.max_concurrent` only parks poller goroutines. Reflected: the worker pool ticket changes the worker, not that config value, and the value stays.
- **PITFALL** (85%, mem-102): a fresh WorktreeManager for each call has an unshared createMu, so two runs of one repository bring the git race of issue 1312 back. Reflected: step 1 comes before each other step.
- **PITFALL** (85%, held-task-at-queue-head-starves-serial-project-worker): a held ticket at the head of the queue takes the serial worker again and again. Reflected: the worker pool ticket must take the next runnable row for a free slot, and its tests hold the head.
- **PITFALL** (98%, mem-177): a test with git fixtures can write to the real repository when GIT_DIR is exported. Reflected: each ticket with git tests uses temporary repositories of the test only and no environment of the caller.

---

## Acceptance Criteria

- [x] Two creations of a worktree or of an agent workspace for one repository never run their git commands on the daemon's repository at the same time.
- [x] With the default config the behaviour is the behaviour of today: one run for each project.
- [x] With the value at two for one project, two tickets with disjoint scope run at the same time, and no ticket runs two times.
- [x] A ticket with no scope in its text runs alone.
- [x] The box shows the number of runs in flight for each project.
- [x] After a one-week window on one project: the 90th percentile of the queue wait is lower, and the conflicting pull requests, the failed and stalled runs and the memory stay at the baseline. — closed 12-16: the conflicting pull requests, the failed and stalled runs and the memory are at the baseline; the 90th percentile of the queue wait has no reading (the metric is a sum and a count).

---

## Route

### Phase 1: Two creations for one repository are safe
- [x] 1. Each WorktreeManager of one repository shares one creation lock (#6804)
- [x] 2. The creation of an agent workspace takes the same lock around its git commands on the daemon's repository (#6810)
- [x] 3. The cleanup of stale worktrees touches only the worktrees of its own ticket and uses the real base branch (#6811)

### Phase 2: The dispatcher can hold two runs
- [x] 4. A config value for the number of runs of one project, default one, with no reader yet (#6806)
- [x] 5. The readers of the dispatcher that assume one running ticket for each project work with a set of running tickets (#6807)
- [x] 6. The run of one ticket moves out of the queue function into its own method, with no change of behaviour (#6816)
- [x] 7. A queued row is claimed with one conditional update, so two takers of one row cannot both win (#6823)
- [x] 8. The dispatcher learns the run limit of each project from the config; the worker stores it and nothing reads it yet (#6824)
- [x] 9. A function says whether a queued ticket can run beside the running tickets of its project; no caller yet (#6825)
- [x] 10. The worker starts up to its limit of runs; a second run takes only a ticket that the function of step 9 allows (#6835)
- [x] 11. Stop, pause, the upgrade drain and the status count each run of a worker (#6843)

### Phase 3: Sight before the first window
- [x] 12. A metric for the runs in flight of each project (#6830)
- [x] 14. The collision function lets the default branch of a ticket pass; today its branch rule refuses each production row, so no second run would start (#6839)

### Phase 4: The window on the box
- [x] 13. **Closed 12-08 with a pass (see the status line).** Runs since 12-01 09:38Z, ends 12-08 09:38Z (the pilot project).** One project of the founder box runs with the value two for one week; the queue wait and the danger metrics are read each day (operator, needs 1 to 12 and 14)

### Phase 5: Three runs as the normal behaviour (founder decision 12-08)
- [x] 15. A project can run three tickets at the same time: the fixed maximum of the config value goes from 2 to 3 (#6941) — merged 12-08 14:29Z (PR#6949), reviewed, released in v2.336.0
- [x] 16. **Merged 12-08 18:08Z (PR#6964), reviewed.** Parallel runs are the default: a project with no value takes a global setting, which is 3 when unset; the poller default goes from 2 to 3 (#6958; it replaces #6942, whose fix ticket could not push — TASK-674)
- [x] 17. **Done: first-day read 12-13, final read 12-16 (see the status line).** **The config line is 3 since 12-08 16:34Z (a copy of the old file is beside it); active after the next start of the daemon.** The box runs with the limit 3 after the release of 15 and 16; read the first day: CPU load, failed and stalled runs (operator, needs 16)

### Side tracks
- [x] The test of a free row behind a conflict accepts each order of its two first starts ([#6854](https://github.com/qf-studio/pilot/issues/6854), dispatched 12-01 11:26Z): found by the held run of the push gate ticket — merged 12-01 12:00Z (PR#6858), reviewed after the merge, no defect; the other tests of the two-run worker have no such fault (checked by the session: a fixed order is right in each of them)
- [x] The push gate gives each test package 25 minutes, second ticket ([#6855](https://github.com/qf-studio/pilot/issues/6855), dispatched 12-01 11:26Z; it replaces the held one) — merged 12-01 11:53Z (PR#6857), reviewed after the merge, no defect
- [x] Held and replaced: the first push gate ticket ([#6852](https://github.com/qf-studio/pilot/issues/6852), dispatched 12-01 09:39Z): a tag push from the laptop failed on the default 10-minute limit of the executor package
- [ ] The repo primer (a shorter run): its own task document after phase 1
- [x] Box read 11-30 15:40Z (60 days, read-only): the model process of a run peaks at 287 MB (median), 330 MB (p90), 431 MB (max) — the gate commands are not in that number; the host has 15.8 GB (12.6 GB available) and 4 CPUs; a run beside a run of a different project takes 18.8 min at the median against 17.0 min alone (326 against 378 runs), so the host carries two runs with about 11 % cost; no memory limit shows for two runs, step 8 stays as a safety step

- [x] Estimate on the box 11-30 23:10Z (read-only; a Python copy of the rules of the collision function over the rows of the last 60 days; 294 pairs of a running ticket and the next ticket of its project that waited behind it): with the branch rule as merged, 0 pairs are allowed (each row has TaskBranch set). With the rule of step 14: 61 pairs allowed (20.7 %, a lower bound: each `#N` mention counted as a dependency), 130 refused for a common directory (44.2 %), 74 for a ticket with no `no-decompose` label (25.2 %), 14 for the ID form, 12 for a continuation, 3 for an unknown scope. So about one waiting ticket in five can start at once; the `no-decompose` label on more tickets would raise that

### Waits for you
- [x] The word for the box change to the limit 3 (step 17) — given 12-08 ("change to 3 after release")
- [x] The word for the window on the box (step 13): given 12-01 ("Approved, go both")

---

## Design of the worker pool (code research 2026-11-30 16:27Z)

- **The scheduling part stays in one goroutine.** The checks that skip or hold a row and the two local maps of the loop are not safe for two goroutines. Only the run part (after the transition) runs beside a second one.
- **The claim decides who has a row** (step 7). The transition of today does not: its condition also matches a running row.
- **A second run takes only a ticket that cannot collide** (steps 9 and 10). The guard refuses a row when: its task ID is already running; it or the running ticket has no `no-decompose` label (an epic runs its children inline, and the takeover of a self-owned child assumes one runner); it has a task branch, a continue-branch SHA or an inherited head (a fix or a continuation on a borrowed branch); its source is not GitHub (only the GitHub poller holds back tickets with the same directories); its text names no directory (the SDK poller never groups such a ticket, so two of them can touch the same files); its text names the running ticket as a dependency, or the reverse.
- **Each run goroutine needs its own panic guard and its own removal from the running set**; today a panic unwinds through the one worker goroutine.
- **The worker must listen while runs are in flight** (a new signal, stop, the context, a freed slot); today it is blocked inside the run.
- **Stop cancels the one context of the worker and waits; the queue function must join its run goroutines before it returns** (step 11). The upgrade drain polls GetRunningTaskIDs, which must give each run. The admission pause is checked at the pick and must also stand before a second slot is filled.
- **Not in the first cut: a memory guard.** The box numbers show no memory limit for two runs (see the side track), and no helper for the free memory of the host exists. The window of step 13 reads the memory each day; a guard is written only when the window shows a need.
- **Not verified, to check in the tickets:** the ID form of decomposed subtasks; whether a prerequisite that runs with no pull request yet holds its dependant; two near arms of the usage-limit pause.

---


## Window log

One line for each day of the window (box, read-only, through SSM).

- **12-01 (13:33Z):** 1 second-run start (#6855 beside #6854, 11:26Z). 0 conflicting pull requests. 0 error lines since the restart. Memory available 12.5 GB of 15.8 GB.
- **12-02 (10:17Z):** 3 second-run starts in total (11:26Z, 14:33Z #5505 beside #6862, 14:47Z #6864 beside #5505). Rows of the pilot project since the start: 8 completed, 1 held (#6852, before the first parallel run), 1 in a run; no failed and no stalled row. 0 conflicting pull requests. 13 error lines on the box, none names a second run (12 are the failed quality gates of auth-service GH-582, 1 is a Slack socket line). Memory available 12.2 GB. The daemon restarted at 09:33:38Z (not by this session); the config line is in place and the worker logged `max_concurrent_runs=2` again at 09:37:56Z. The stop rule did not fire.
- **12-03 (16:03Z):** 3 second-run starts in total; none since 12-01 14:47Z (on 12-02 and 12-03 the tickets of the pilot project changed the same folder or came one at a time). Rows of the pilot project since the start: 13 completed, 1 failed (#6903: a CI job failed from the ShellCheck release of 12-03, TASK-669; no second run was live), 1 held (#6852). 0 conflicting pull requests. 14 error lines on the box, none names a second run (12 are auth-service GH-582, 1 is a Slack socket line, 1 is a refused write to a finished row). Memory available 13.1 GB. No daemon start since 12-02 09:33Z; the build is v2.332.0. The stop rule did not fire.
- **12-04 (10:37Z):** 3 second-run starts in total; none since 12-01 14:47Z (#6905 ran alone on 12-03). Rows of the pilot project since the start: 15 completed, 1 held (#6852); #6903 completed after the CI repair. 0 conflicting pull requests. 14 error lines on the box, the same as on 12-03; none names a second run. Memory available 13.1 GB. No daemon start since 12-02 09:33Z; the build is v2.332.0. The stop rule did not fire.
- **12-07 (10:54Z; no session ran on 12-05 and 12-06):** 5 second-run starts in total; 2 new on 12-04 (10:43Z #6909 beside #6908, 11:15Z #6914 beside #6913), each pair merged with no conflict. Rows of the pilot project since the start: 21 completed, 1 failed (#6926: a test of its own change failed in CI), 1 held (#6852); #6924 was held on a CI check and merged on 12-07 after a repair. 0 conflicting pull requests. 16 error lines on the box; none names a second run (12 are auth-service GH-582 of 12-01, 1 Slack socket line, 3 refused writes to a finished row). Memory available 12.7 GB. No daemon start since 12-02 09:33Z (the upgrade to v2.333.0 on 12-04 kept the process). The stop rule did not fire.

---

## Implementation

### LEG P1 — repo: qf-studio/pilot — title: fix(executor): each WorktreeManager of one repository shares one creation lock — two runs of one repository cannot race in git worktree add

probe: present qf-studio/pilot func[[:space:]]NewWorktreeManager\(repoPath
probe: present qf-studio/pilot func[[:space:]]NewWorktreeManagerWithPool\(repoPath
probe: present qf-studio/pilot func[[:space:]]TestConcurrentWorktrees\(
probe: absent  qf-studio/pilot func[[:space:]]repoCreationLoc[k]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (parallel runs, step 1). The type WorktreeManager in `internal/executor/worktree.go` has the field createMu: it serializes the creation of a worktree, because two `git worktree add` commands on one repository race on the files of the common git directory (issue 1312). The lock is a field of the manager. But each run builds its own manager: `internal/executor/runner.go` calls NewWorktreeManager(task.ProjectPath) for each task (two places), and the standalone helpers CreateWorktree and CreateWorktreeWithBranch in `internal/executor/worktree.go` do the same. So two managers of one repository never share the lock. Today that does no harm, because the dispatcher runs one ticket at a time for each project. The next tickets of TASK-664 let two tickets of one project run at the same time.

A shared manager is not the fix: a manager holds the base branch of its task (SetBaseBranch), and two tasks can have different base branches.

What must not happen: two managers of the same repository in the creation section at the same time; one lock for different repositories; a deadlock of a manager that takes the lock two times in one call path.

## Scope

1. `internal/executor/worktree.go`: a package function repoCreationLock(repoPath string) *sync.Mutex that returns the one lock of a repository from a package registry (a sync.Map). The key is the cleaned absolute path with symbolic links resolved (filepath.Abs, filepath.EvalSymlinks; when a step fails, the cleaned path); the same repository through a different spelling of the path gets the same lock.
2. The field createMu of WorktreeManager becomes a pointer to that lock, set in NewWorktreeManager and in NewWorktreeManagerWithPool. Each place that locks createMu keeps its place and its order. Read each call path of CreateWorktree, CreateWorktreeWithBranch, Acquire and the pool functions: where a function that holds the lock calls a function that takes it, keep the behaviour of today (the lock is not reentrant).
3. No change to `internal/executor/runner.go` and to the agent workspace code (the next ticket).
4. Tests in `internal/executor/worktree_test.go`, with temporary repositories of the test only (git init in t.TempDir; no environment of the caller: clear GIT_DIR and GIT_WORK_TREE for the git commands of the test):
   - TestRepoCreationLock_SameRepoSameLock (two managers of one path, and one path through a symbolic link: the same pointer).
   - TestRepoCreationLock_DifferentReposDifferentLocks.
   - TestWorktreeManagers_ShareCreationLock: eight goroutines, each with its OWN manager of one repository, call CreateWorktreeWithBranch with different task IDs and branches; each creation succeeds; each cleanup runs; run with the race detector.
   - TestWorktreeManagers_CreationIsSerial: a test seam (a package variable called inside the creation section, nil in production) counts the managers inside the section at the same time; with eight goroutines the maximum is one.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'TestRepoCreationLock|TestWorktreeManagers_|TestConcurrentWorktrees|TestCreateWorktree|TestWorktree'` passes; paste the output into the PR body.
- [ ] Give each manager its own new lock in NewWorktreeManager -> TestWorktreeManagers_CreationIsSerial fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The agent workspace path (createAgentWorkspace). The runner. The cleanup of stale worktrees. The dispatcher and each config value. A lock across processes.

---

### LEG P2 — repo: qf-studio/pilot — title: fix(executor): the creation of an agent workspace takes the creation lock of its repository around the git commands on the daemon's repository

probe: present qf-studio/pilot func[[:space:]]\(m[[:space:]]\*WorktreeManager\)[[:space:]]createAgentWorkspace\(ctx
probe: present qf-studio/pilot func[[:space:]]repoCreationLock\(repoPath
probe: present qf-studio/pilot func[[:space:]]transportWorkspaceBase\(ctx
probe: absent  qf-studio/pilot func[[:space:]]TestCreateAgentWorkspace_DaemonRepoStepsAreSeria[l]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (parallel runs, step 2). With the option run_as_user a run gets its own clone under the workspace root: createAgentWorkspace in `internal/executor/agent_workspace.go`, a method of WorktreeManager. The clone is isolated for each run. But before the clone exists, the function runs git commands in the daemon's repository (m.repoPath): rememberAgentGitIdentity, resolveBaseBranch, fetchOriginBranchForWorktree (a fetch of the base branch, with FETCH_HEAD as a fallback), resolveCommitSHA, and transportWorkspaceBase (it writes a ref of the workspace in the daemon's repository and carries the base to the clone). None of them is under a lock. Two creations for one repository at the same time can fail on a ref lock of the fetch, or read the FETCH_HEAD of the other.

The package function repoCreationLock(repoPath) gives the one creation lock of a repository; each WorktreeManager holds it in createMu.

What must not happen: the lock held while the agent user's commands run in the clone for a long time (the lock covers only the steps on the daemon's repository); a deadlock with a function that already takes createMu; a changed result of the function for one caller.

## Scope

1. `internal/executor/agent_workspace.go`, createAgentWorkspace: take m.createMu from before the first git command on m.repoPath to after the last step that reads or writes the daemon's repository (read transportWorkspaceBase and the steps after it; release the lock as early as the code allows, and before the steps that only work in the clone). Each error return inside the section releases the lock. Say in a comment which step is the last one on the daemon's repository.
2. Tests beside the tests of createAgentWorkspace in the directory of `internal/executor/agent_workspace.go`, in their form (the same fakes for the agent user and the workspace root):
   - TestCreateAgentWorkspace_DaemonRepoStepsAreSerial: a test seam (a package variable called inside the section, nil in production) counts the callers inside the section at the same time; four goroutines, each with its own manager of one repository; the maximum is one; each creation succeeds.
   - TestCreateAgentWorkspace_ErrorReleasesTheLock: a creation that fails inside the section; a second creation after it does not block (a time limit of the test of ten seconds is the proof).
   - TestCreateAgentWorkspace_LockIsNotHeldAfterReturn.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'TestCreateAgentWorkspace|TestAgentWorkspace|TestRepoCreationLock|TestWorktreeManagers_'` passes; paste the output into the PR body.
- [ ] Remove the lock from createAgentWorkspace -> TestCreateAgentWorkspace_DaemonRepoStepsAreSerial fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The worktree path with no agent user. The removal of a workspace. The fetch itself and its fallback. The dispatcher and each config value.

---

### LEG P3 — repo: qf-studio/pilot — title: fix(executor): the cleanup of stale worktrees never removes the worktree of a different live run, and it compares with the real base branch

probe: present qf-studio/pilot func[[:space:]]\(m[[:space:]]\*WorktreeManager\)[[:space:]]cleanupStaleWorktreeForBranch\(ctx
probe: present qf-studio/pilot func[[:space:]]\(m[[:space:]]\*WorktreeManager\)[[:space:]]resolveBaseBranch\(ctx
probe: present qf-studio/pilot func[[:space:]]repoCreationLock\(repoPath
probe: absent  qf-studio/pilot func[[:space:]]isLiveWorktre[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (parallel runs, step 3). Before CreateWorktreeWithBranch in `internal/executor/worktree.go` adds a worktree, it calls cleanupStaleWorktreeForBranch for the branch. That function (a) scans the temporary directory and removes each directory whose name starts with pilot-worktree- and CONTAINS the sanitized branch name, (b) removes the worktree that git lists for the same branch, and (c) deletes the branch when `main..branch` has no commit.

A worktree directory is named pilot-worktree-, then the sanitized task ID, then a dash and a nanosecond number. The branch is pilot/ plus the task ID, so its sanitized form is pilot- plus the task ID. Three defects matter when two tickets of one repository run at the same time:

- The match in (a) is a Contains with no boundary, and it does not look at the repository. A branch pilot/GH-1 gives the text pilot-GH-1; a live directory pilot-worktree-x-pilot-GH-12-NUMBER of a different run contains it and is removed.
- No list of live worktrees exists outside the manager of one run (its active map), so the cleanup cannot know that a directory belongs to a run in flight.
- (c) uses the fixed name main. In a repository with a different default branch the command fails with no message and the stale branch is never deleted. The function resolveBaseBranch of the manager gives the real base branch; the creation path guarantees the ref origin/BASE.

What must not happen: the cleanup of one run removes a directory or a worktree that a different run of this process uses; a stale directory of the SAME task that no run uses stays (the retry case must keep to work).

## Scope

1. `internal/executor/worktree.go`: a package registry of live worktree paths (a set of cleaned paths behind a mutex) with three functions: registerLiveWorktree, unregisterLiveWorktree, isLiveWorktree. Register a path where a manager records it in its active map (CreateWorktree, CreateWorktreeWithBranch, Acquire); unregister where the manager removes it (the cleanup function of a worktree, the release of a pooled worktree).
2. cleanupStaleWorktreeForBranch: skip a directory of the scan and a worktree of the git list when isLiveWorktree says it is live. Give the function the task ID and make the scan match exact: the name starts with pilot-worktree-, then the sanitized task ID, then a dash, and the rest is only digits. Keep the git list part for the same branch (the retry case).
3. The commit count in (c) compares with origin/BASE, where BASE is resolveBaseBranch; when that ref does not exist, skip the branch deletion.
4. Tests in `internal/executor/worktree_test.go`, with temporary repositories of the test only (clear GIT_DIR and GIT_WORK_TREE for the git commands of the test):
   - TestCleanupStale_SkipsLiveWorktreeOfOtherRun (two managers of one repository; the first has a live worktree; the second creates a worktree whose branch text is contained in the name of the first directory; the first directory is still there and still a worktree).
   - TestCleanupStale_RemovesStaleDirOfSameTask (a left directory of the same task that is not registered is removed and the creation succeeds).
   - TestCleanupStale_NoPrefixCollision (task GH-1 against a not registered directory of task GH-12: it stays).
   - TestCleanupStale_BaseBranchNotMain (a repository whose default branch is not main: a stale branch with no commit of its own is deleted).
   - TestLiveWorktreeRegistry_RemovedOnCleanup.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'TestCleanupStale_|TestLiveWorktreeRegistry_|TestCreateWorktreeWithBranch|TestConcurrentWorktrees|TestCleanupOrphanedWorktrees'` passes; paste the output into the PR body.
- [ ] Remove the isLiveWorktree check from the scan of cleanupStaleWorktreeForBranch -> TestCleanupStale_SkipsLiveWorktreeOfOtherRun fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The sweep at the start of the daemon (CleanupOrphanedWorktrees). The agent workspace path. The creation lock. A second daemon process. The dispatcher.

---

### LEG P4 — repo: qf-studio/pilot — title: feat(config): a project can name its number of runs at the same time (max_concurrent_runs, default 1, at most 2) — no reader yet

probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Config\)[[:space:]]FindProjectByPath\(
probe: present qf-studio/pilot func[[:space:]]TestConfig_Validate_ProjectPlane\(
probe: present qf-studio/pilot func[[:space:]]TestConfig_Validate_OrchestratorBounds\(
probe: absent  qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Config\)[[:space:]]EffectiveMaxConcurrentRun[s]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (parallel runs, step 4). Pilot runs one ticket at a time for each project. A later ticket lets the project worker of the dispatcher run two. This ticket adds only the config value and its accessor; nothing reads the accessor yet, so the behaviour does not change.

The project entry is the type ProjectConfig in `internal/config/config.go`. A check of a project field is a method in the form of validateProjectPlane, called from Validate, with an error text that starts with the index and the name of the project; its table test is TestConfig_Validate_ProjectPlane in `internal/config/project_plane_test.go`. A range check of an integer is the check of orchestrator.max_concurrent with its test TestConfig_Validate_OrchestratorBounds in `internal/config/validation_test.go`.

The value orchestrator.max_concurrent is a different thing: it is the size of the semaphore of each poller (how many poller goroutines wait for a run, across all projects) and the worker count of the legacy orchestrator. It does not limit the runs of one project.

What must not happen: a value above 2 or below 0 passes the validation; an unset value or an unknown project path gives a number that is not 1.

## Scope

1. `internal/config/config.go`: the field MaxConcurrentRuns int of ProjectConfig with the yaml name max_concurrent_runs (omitempty). 0 means unset. A doc comment that says: runs of this project at the same time; unset is 1; at most 2; not the same as orchestrator.max_concurrent (say the difference in one sentence).
2. A method validateProjectMaxConcurrentRuns in the form of validateProjectPlane, called from Validate beside it: the values 0, 1 and 2 pass; each other value is an error that names the project by index and name and names the allowed values.
3. A method func (c *Config) EffectiveMaxConcurrentRuns(projectPath string) int beside FindProjectByPath: the value of the project found by the path; 1 for an unset value, for an unknown path and for a nil config.
4. Give orchestrator.max_concurrent a doc comment at its field that says what it limits.
5. `configs/pilot.example.yaml`: the new field under the project fields, as a comment line beside default_branch, with one sentence on the difference to orchestrator.max_concurrent; correct the comment of orchestrator.max_concurrent there to what it limits.
6. Tests in a new file in the directory of `internal/config/project_plane_test.go` (name it project_max_concurrent_runs_test.go): TestConfig_Validate_ProjectMaxConcurrentRuns (a table: unset, 1, 2, -1, 3, 5; the error names the project), TestEffectiveMaxConcurrentRuns_Default, TestEffectiveMaxConcurrentRuns_UnknownPath, TestEffectiveMaxConcurrentRuns_Set (the value 2), TestEffectiveMaxConcurrentRuns_YAMLRoundTrip.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/config/ -run 'TestConfig_Validate_ProjectMaxConcurrentRuns|TestEffectiveMaxConcurrentRuns|TestConfig_Validate_ProjectPlane|TestConfig_Validate_OrchestratorBounds'` passes; paste the output into the PR body.
- [ ] Remove the call of validateProjectMaxConcurrentRuns from Validate -> TestConfig_Validate_ProjectMaxConcurrentRuns fails
- [ ] Return 0 from EffectiveMaxConcurrentRuns for an unset value -> TestEffectiveMaxConcurrentRuns_Default fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

Each reader of the new value (the dispatcher, the dashboard, the wizard). A global default. A change of orchestrator.max_concurrent or of its readers. The docs site.

---

### LEG P5 — repo: qf-studio/pilot — title: refactor(executor): the project worker keeps its running tickets in a set — the same behaviour with one run, ready for two

probe: present qf-studio/pilot func[[:space:]]\(d[[:space:]]\*Dispatcher\)[[:space:]]GetRunningTaskIDs\(
probe: present qf-studio/pilot func[[:space:]]\(d[[:space:]]\*Dispatcher\)[[:space:]]QueuedOrRunningCount\(
probe: present qf-studio/pilot func[[:space:]]TestDispatcher_GetRunningTaskIDs\(
probe: absent  qf-studio/pilot func[[:space:]]TestRunningSet_AddRemoveSnapsho[t]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (parallel runs, step 5). The type ProjectWorker in `internal/executor/dispatcher.go` holds the ticket it runs in the field currentTaskID (one value): it is stored when a run starts and cleared with an empty text at each end of the queue function (about nine places). Its readers assume one running ticket for each project: Status gives one CurrentTaskID; GetRunningTaskIDs reads the one value; QueuedOrRunningCount adds one for a busy worker; queueBlockInfo names one ticket. A later ticket lets a worker run two tickets. This ticket only changes the storage and the readers; with one run each result stays the result of today.

What must not happen: a changed result of Status, GetRunningTaskIDs, QueuedOrRunningCount or queueBlockInfo for a worker with zero or one running ticket; a ticket that stays in the set after its run ended on any path (each place that clears the value today removes that ticket); a data race.

## Scope

1. `internal/executor/dispatcher.go`: a small type runningSet (a mutex and the task IDs in the order they were added) with add, remove, snapshot (a copy), first (the oldest, or the empty text) and len. The field currentTaskID of ProjectWorker becomes a runningSet. The store at the start of a run becomes add; each clear becomes remove of the ticket of that run (read each path of the queue function: where the clear runs with no ticket taken yet, nothing is removed).
2. The type of the worker status gets the field RunningTaskIDs (the snapshot); its field CurrentTaskID stays and holds first.
3. GetRunningTaskIDs reads the snapshot of each worker, with the guard it has today. QueuedOrRunningCount counts each running ticket of the set, not one for a busy worker. queueBlockInfo names each running ticket in the order of the set.
4. No second run: the queue function, the processing flag and ensureWorker stay as they are.
5. Tests in `internal/executor/dispatcher_test.go`: TestRunningSet_AddRemoveSnapshot (order, a double add, a remove of an absent ID, the snapshot is a copy; run with the race detector from several goroutines); TestWorkerStatus_CurrentTaskIDFirstOfSet; TestDispatcher_GetRunningTaskIDs_TwoOfOneProject (a worker whose set holds two IDs, set by the test); TestQueuedOrRunningCount_CountsEveryRunning (two running and one queued give three). The tests TestDispatcher_GetWorkerStatus, TestDispatcher_GetRunningTaskIDs, TestDispatcher_QueuedOrRunningCount and TestRecoverStaleRunning_SkipsLiveExecution pass unchanged.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'TestRunningSet_|TestWorkerStatus_|TestDispatcher_GetRunningTaskIDs|TestQueuedOrRunningCount_|TestDispatcher_QueuedOrRunningCount|TestDispatcher_GetWorkerStatus|TestRecoverStaleRunning'` passes; paste the output into the PR body.
- [ ] Make QueuedOrRunningCount add one for a set that is not empty -> TestQueuedOrRunningCount_CountsEveryRunning fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A second run of one project (the worker pool). The config value max_concurrent_runs. The recovery of stale running rows. The dashboard and the gateway.

---

### LEG P6 — repo: qf-studio/pilot — title: refactor(executor): the run of one ticket moves out of the queue function of the project worker into its own method — no change of behaviour

probe: present qf-studio/pilot func[[:space:]]\(w[[:space:]]\*ProjectWorker\)[[:space:]]processQueue\(
probe: present qf-studio/pilot func[[:space:]]TestProcessQueue_HeldTaskDoesNotStarveRunnableTasks\(
probe: present qf-studio/pilot type[[:space:]]runningSet[[:space:]]struct
probe: absent  qf-studio/pilot func[[:space:]]\(w[[:space:]]\*ProjectWorker\)[[:space:]]runOn[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (parallel runs, step 6). The queue function processQueue of ProjectWorker in `internal/executor/dispatcher.go` is one long loop. For each queued row it does two things in one body: (1) the scheduling part: the checks that can skip or hold the row (the ledger of finished work, the children of a decomposed ticket, the closed GitHub issue, the base-presence hold) and the transition of the row to running; (2) the run part, from the check for a merged pull request after the transition to the end of the loop body: the billing key, runner.Execute, the classification of the result, the events, the rate limit signal, Persist, the effort and usage writes, and the removal of the ticket from the running set.

A later ticket lets the worker start the run part of two rows at the same time. This ticket only moves the run part into a method. One row still runs at a time, in the same goroutine, and each result is the result of today.

What must not happen: a changed order of the store writes and events of a run; a changed row status on any exit path; a ticket that stays in the running set after the method returns on any path; the two local maps of the loop (the rows held in this cycle, the rows whose transition failed) used from the new method (they stay in the loop; where the run part clears them today at its normal end, the loop clears them after the method returns, with the same condition).

## Scope

1. `internal/executor/dispatcher.go`: a method of ProjectWorker (name it runOne) that takes the context, the execution row and what the run part needs from the loop, and holds the run part as it is today, from the merged pull request check after the transition to the removal from the running set. Each `continue` of the run part becomes a return. The method returns what the loop needs to keep its behaviour (for example whether the normal end was reached, when the loop clears its two maps only there).
2. processQueue calls the method at the place of the moved code. The scheduling part, the transition and the loop control do not move.
3. No goroutine, no channel, no new lock, no config read.
4. Tests: no existing test changes. Add in `internal/executor/dispatcher_test.go` one test TestProcessQueue_RunOneKeepsEventOrder: a worker with a fake backend runs two queued rows; the test records the store status of each row and the order of the calls of the backend; the order is row one to its end, then row two; each row ends completed; the running set is empty at the end.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run TestProcessQueue` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run TestDispatcher` passes; paste the output into the PR body.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A second run at the same time. The transition to running and an atomic claim of a row. The config value max_concurrent_runs. Stop, pause and drain. Each change of a log line or an event.

---

### LEG P7 — repo: qf-studio/pilot — title: fix(executor): a queued row is claimed with one conditional update — two takers of one row cannot both win

probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]UpdateExecutionStatusIfNotTerminal\(
probe: present qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]GetQueuedTasksForProject\(
probe: absent  qf-studio/pilot func[[:space:]]\(s[[:space:]]\*Store\)[[:space:]]ClaimQueuedExecutio[n]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (parallel runs, step 6). The queue function of ProjectWorker in `internal/executor/dispatcher.go` moves a picked row to running through the lifecycle transition, which ends in UpdateExecutionStatusIfNotTerminal in `internal/memory/store.go`. Its SQL condition is "the status is not a terminal one". A row that is already running also meets that condition. Today only the processing flag of the worker (one queue function at a time) keeps two takers away from one row. A later ticket lets a worker run two rows at the same time; then the move to running must itself decide who has the row.

What must not happen: two callers both told that they claimed one row; a row that is not queued or pending moved to running by the claim; a changed behaviour of the worker of today (one taker always wins its row; a row that is gone or terminal goes the way of a failed transition today).

## Scope

1. `internal/memory/store.go`, beside UpdateExecutionStatusIfNotTerminal: a method ClaimQueuedExecution(id string) (bool, error): one UPDATE that sets the status running (and the same columns that the transition to running sets today: read the lifecycle code and name them in the PR body) WHERE the id matches AND the status is queued or pending; it returns true only when one row changed.
2. `internal/executor/dispatcher.go`, the place in processQueue where the picked row moves to running: claim the row first. When the claim returns false with no error, treat the row as the code treats a failed transition today (the map of rows whose transition failed, then the next row). When the claim returns true, the rest of the transition to running runs as today (its events and its other writes); it must not fail because the row is already running by this claim. Keep the order of the events of a run.
3. Tests:
   - In the directory of `internal/memory/store.go`, in the form of the store tests there: TestClaimQueuedExecution_OnlyOneWinner (fifty goroutines claim one queued row; exactly one gets true; the row is running), TestClaimQueuedExecution_NotQueuedIsFalse (a running row, a completed row and an unknown id each give false and stay as they are), TestClaimQueuedExecution_PendingIsClaimed.
   - In `internal/executor/dispatcher_test.go`: TestProcessQueue_ClaimLostRowIsSkipped (a row that another taker moved to running between the read of the queue and the claim is not run by this worker; the next queued row runs).
   - Also there, for a gap that the review of pull request 6820 found: TestProcessQueue_EarlyReturnOfRunOneKeepsHeldRows. The loop clears its two maps (the held rows, the failed transitions) only after runOne returns true. Drive a worker with one row that base-presence holds and one row that runOne ends early (its pull request is already merged); assert that the held row is not checked a second time in the same call of processQueue. Change no production line for it.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/memory/ -run TestClaimQueuedExecution` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run TestProcessQueue` passes; paste the output into the PR body.
- [ ] Remove the status condition from the UPDATE of ClaimQueuedExecution -> TestClaimQueuedExecution_OnlyOneWinner fails
- [ ] Clear the two maps of the loop also when runOne returns false -> TestProcessQueue_EarlyReturnOfRunOneKeepsHeldRows fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

A second run at the same time. The execution_claims table and the Begin seam. The recovery of stale running rows. The lifecycle package beyond what the claim needs.

---

### LEG P8 — repo: qf-studio/pilot — title: feat(executor): the dispatcher learns the run limit of each project from the config — the worker stores it, nothing reads it yet

probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Config\)[[:space:]]EffectiveMaxConcurrentRuns\(projectPath
probe: present qf-studio/pilot func[[:space:]]\(d[[:space:]]\*Dispatcher\)[[:space:]]SetDecomposer\(
probe: present qf-studio/pilot func[[:space:]]\(d[[:space:]]\*Dispatcher\)[[:space:]]ensureWorker\(projectPath
probe: absent  qf-studio/pilot func[[:space:]]\(d[[:space:]]\*Dispatcher\)[[:space:]]SetMaxConcurrentRunsF[n]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (parallel runs, step 8). The config has the value max_concurrent_runs of a project and the accessor EffectiveMaxConcurrentRuns(projectPath) in `internal/config/config.go` (1 for unset, at most 2 by validation). The dispatcher in `internal/executor/dispatcher.go` holds no config: values reach it through setters (the model is SetDecomposer), and ensureWorker gives a new project worker its values. The dispatcher is built in `cmd/pilot/main.go` with executor.NewDispatcher at two places (the polling mode and the gateway mode).

This ticket carries the value to the worker. The queue function does not read it yet, so the behaviour does not change.

What must not happen: a worker limit below 1 or above 2, whatever the function returns; a nil function that panics; a production start path that builds a dispatcher and does not set the function.

## Scope

1. `internal/config/config.go`: EffectiveMaxConcurrentRuns never returns more than 2 (a value above 2 can exist in a config that was not validated). One test case for it beside its tests.
2. `internal/executor/dispatcher.go`: a setter SetMaxConcurrentRunsFn(fn func(projectPath string) int) of Dispatcher in the form of SetDecomposer. ensureWorker asks the function for the path of the new worker and stores the result in a new field of ProjectWorker (name it maxRuns), clamped to 1 and 2; with no function the field is 1. A method of the worker that returns the field (name it runLimit). The worker status gets the field MaxRuns.
3. `cmd/pilot/main.go`: at each place that calls executor.NewDispatcher, set the function to the EffectiveMaxConcurrentRuns of the loaded config. Name each place in the PR body.
4. Tests in `internal/executor/dispatcher_test.go`: TestDispatcher_MaxRunsDefaultIsOne (no function), TestDispatcher_MaxRunsFromFn (the function gives 2 for one path and 1 for a second path; each worker has its value), TestDispatcher_MaxRunsIsClamped (the function gives 0, -3 and 7: the workers have 1, 1 and 2).

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run TestDispatcher_MaxRuns` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/config/ -run TestEffectiveMaxConcurrentRuns` passes; paste the output into the PR body.
- [ ] Store the result of the function in ensureWorker with no clamp -> TestDispatcher_MaxRunsIsClamped fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The queue function and a second run. A change of the limit of a worker that exists (a config reload). The dashboard.

---

### LEG P9 — repo: qf-studio/pilot — title: feat(executor): a function that says whether a queued ticket can run beside the running tickets of its project — no caller yet

probe: present qf-studio/pilot func[[:space:]]ExtractDependencyRefs\(body
probe: present qf-studio/pilot func[[:space:]]\(w[[:space:]]\*ProjectWorker\)[[:space:]]runOne\(ctx
probe: absent  qf-studio/pilot func[[:space:]]conflictsWithRunnin[g]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (parallel runs, step 9). A later ticket lets a project worker run two tickets of one project at the same time. Not each pair is safe. This ticket adds only the function that decides, with its tests. Nothing calls it yet.

Why a pair can be unsafe (each reason is a rule of the function):

- The same task ID runs already (a retry of a ticket beside its own run).
- A ticket with no no-decompose label can become an epic inside its run: it then runs its child tickets inline, and the code that takes over a self-owned queued child assumes one runner for the project. The constant NoDecomposeLabel is in `internal/executor/decompose.go`; the labels of a row are its field TaskLabels.
- A row with a task branch, a continue-branch SHA or an inherited head (the fields TaskBranch, ContinueBranchSHA, InheritedHead of the execution row in `internal/memory/store.go`) continues older work on a branch that a different ticket can own.
- Only the GitHub poller holds back tickets that name the same directories. A row whose field TaskSourceAdapter is not empty and not github has no such hold.
- A ticket whose text names no file and no directory has an unknown scope. The patterns for paths in a ticket text are in `internal/executor/scope.go` (filePathPattern, dirOnlyPattern, rootConfigFilePattern, bareFilePattern, the pseudo directory RootScopeKey).
- Two tickets that name a common directory (or both name a root config file) can change the same files.
- A ticket that names the other one as a dependency must wait for it: ExtractDependencyRefs in `internal/executor/dependency_detector.go` gives the issue numbers that a text names; the issue number of a row is the number in its task ID of the form GH- plus digits.

What must not happen: the function says "no conflict" when it cannot read a fact (an unknown ID form, an empty text): each doubt is a conflict.

## Scope

1. A new file in the directory of `internal/executor/scope.go` (name it run_conflict.go): func conflictsWithRunning(candidate *memory.Execution, running []*memory.Execution) (conflict bool, reason string). With no running row there is no conflict. For each running row the rules above apply to the candidate AND, where the rule is about one ticket alone (the label, the branch fields, the source, the unknown scope, the ID form), also to the running row. The reason is a short fixed text for each rule (constants), for a log line.
2. A helper in the same file that gives the scope of a ticket text as a set of directories (the directory of each file path, each directory reference, RootScopeKey for a root config file or a bare top-level file), built on the patterns of `internal/executor/scope.go`; two scopes overlap when one directory is equal to or inside a directory of the other.
3. Only a task ID of the form GH- plus digits can run beside a different ticket; each other form is a conflict.
4. Table tests in a new file beside it (run_conflict_test.go): TestConflictsWithRunning with one case for each rule in both directions, a case with no running row, and a case of two tickets that can run together (both no-decompose, GitHub, no branch fields, the texts name different directories, no dependency); TestTicketScope (file paths, directory references, a root config file, a text with no path, a nested directory against its parent).

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run TestConflictsWithRunning` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run TestTicketScope` passes; paste the output into the PR body.
- [ ] Return no conflict for a candidate whose text names no path -> TestConflictsWithRunning fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

Each caller of the function. The queue function. The SDK poller and its hold. A change of the patterns of `internal/executor/scope.go`.

---

### LEG P10 — repo: qf-studio/pilot — title: feat(executor): a project worker with the run limit two runs two tickets at the same time — with the limit one nothing changes

probe: present qf-studio/pilot func[[:space:]]\(w[[:space:]]\*ProjectWorker\)[[:space:]]runOne\(ctx
probe: present qf-studio/pilot func[[:space:]]\(l[[:space:]]\*ExecutionLifecycle\)[[:space:]]Claim\(execID
probe: present qf-studio/pilot func[[:space:]]\(w[[:space:]]\*ProjectWorker\)[[:space:]]runLimit\(
probe: present qf-studio/pilot func[[:space:]]conflictsWithRunning\(candidate
probe: absent  qf-studio/pilot func[[:space:]]TestProcessQueue_TwoSlots_RunsTwoAtTheSameTim[e]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (parallel runs, step 10). The parts are in place: the queue function processQueue of ProjectWorker in `internal/executor/dispatcher.go` has a scheduling part (the checks that skip or hold a row, then the claim of the row with lifecycle.Claim) and calls the method runOne for the run of the claimed row; the worker knows its limit (runLimit: 1 or 2); the function conflictsWithRunning says whether a queued row can run beside the running rows; the worker keeps its running tickets in a set. Today processQueue calls runOne and waits for it, so one ticket runs at a time.

This ticket lets a worker with the limit 2 start a second runOne while the first runs. No project has the limit 2 until an operator sets max_concurrent_runs, so production does not change with this ticket alone.

Rules of the design (each one is a requirement):

- With the limit 1 the code path is the path of today: processQueue calls runOne directly, in the goroutine of processQueue, and no new goroutine starts; the order of the store writes and events of each test of today is the same.
- The scheduling part stays in one goroutine (the goroutine of processQueue). Its local maps (the rows held in this cycle, the rows whose transition failed) are never read or written from a run goroutine. Only runOne runs in a second goroutine.
- With the limit 2, after a row is claimed and its start is recorded, processQueue starts runOne for it in a new goroutine and goes on to the next pick while fewer runs than the limit are in flight.
- A pick while a run is in flight asks conflictsWithRunning with the candidate row and the rows in flight. A row with a conflict is left queued for this pass (it is not held, not failed, not changed) and the next row is looked at; write one Debug line with the reason.
- The read of the queue (GetQueuedTasksForProject) takes a row limit that today counts the held rows and the failed rows plus one. With runs in flight it must also count the rows in flight and the rows left for a conflict in this pass, so that a row behind them is seen.
- When the limit is reached, or no queued row can start, and a run is in flight, processQueue waits for the first of: a run that ended, a new signal of the worker, the stop signal, the end of the context. After a run that ended or a new signal it looks at the queue again.
- The result of runOne comes back to the scheduling goroutine over a channel. When it is true (the normal end), the scheduling goroutine clears its two maps, as the loop does today after runOne returns true.
- processQueue returns only when no run is in flight. After the stop signal or the end of the context it starts no new run and waits for the runs in flight (their context is the context of the worker).
- The admission pause is checked before each start of a run, also the second one. With the pause on and a run in flight, processQueue starts no new run and waits for the run in flight before it returns.
- Each run goroutine recovers a panic of runOne: it logs it with the task ID, removes the ticket from the running set, and reports an end that is not normal to the scheduling goroutine. The slot is free again. (The row stays running and the recovery of stale rows handles it, as after a panic today.) The deferred cleanup of the worktree inside the run still runs during the panic.
- No ticket runs two times: the claim decides; a row in flight is never picked again in the same pass.
- An operator must see that the limit arrived: when ensureWorker creates a worker with a run limit above 1, it writes one INFO line with the project path and the limit (the config finds a project by an exact match of the path text; with a different spelling the limit is 1 with no sign). When processQueue starts a second run, it writes one INFO line with both task IDs.

What must not happen: a data race on the maps of the scheduling part; a worker that returns from processQueue while a run is in flight; a second run that starts beside a row that conflictsWithRunning refuses; a changed behaviour of a worker with the limit 1.

## Scope

1. `internal/executor/dispatcher.go`: processQueue as the rules say. Keep the rows in flight in a local map of the scheduling goroutine (task ID to row), filled at the start of a run and emptied when its result arrives.
2. Tests in `internal/executor/dispatcher_test.go`, with the fake backends of the dispatcher tests that block until the test releases them (the tests of the admission pause use one):
   - TestProcessQueue_LimitOneStaysSerial (two queued rows, the limit 1: the second backend call starts only after the first ended).
   - TestProcessQueue_TwoSlots_RunsTwoAtTheSameTime (the limit 2, two rows that can run together: both backend calls are in progress at the same time; both rows end completed; the running set is empty at the end).
   - TestProcessQueue_TwoSlots_ConflictingRowWaits (the limit 2, the second row has a conflict: it starts only after the first ended, and it does run in the same call of processQueue).
   - TestProcessQueue_TwoSlots_ThirdRowStartsWhenASlotIsFree (three rows that can run together: never more than two in progress; each one runs once).
   - TestProcessQueue_TwoSlots_ReturnsOnlyWhenNoRunIsInFlight (the stop signal while two runs are in progress: processQueue returns after both ended).
   - TestProcessQueue_TwoSlots_AdmissionPauseBlocksTheSecondStart.
   - TestProcessQueue_TwoSlots_PanicFreesTheSlot (the first backend call panics: the process does not die, the ticket leaves the running set, the second row runs).
   - For a gap that the review of pull request 6833 found, in the table of TestConflictsWithRunning in the directory of `internal/executor/run_conflict.go`: one case where the RUNNING ticket names the candidate as a dependency and the two texts name different directories; it is a conflict with the reason of the dependency rule. Change no production line for it.
   Each test runs with the race detector.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run TestProcessQueue` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run TestDispatcher` passes; paste the output into the PR body.
- [ ] Start the second run with no call of conflictsWithRunning -> TestProcessQueue_TwoSlots_ConflictingRowWaits fails
- [ ] Return from processQueue after the stop signal with no wait for the runs in flight -> TestProcessQueue_TwoSlots_ReturnsOnlyWhenNoRunIsInFlight fails
- [ ] `go test -race -count=1 ./internal/executor/ -run TestConflictsWithRunning` passes; paste the output into the PR body.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The functions of the Dispatcher for stop, pause and the upgrade drain, and the status (the next ticket). A metric. A limit above 2. A change of the limit of a worker that runs. The config and its validation. The recovery of stale rows.

---

### LEG P11 — repo: qf-studio/pilot — title: test(executor): stop, the admission pause and the upgrade drain hold for a project worker with two runs — each gap that a test finds is fixed

probe: present qf-studio/pilot func[[:space:]]TestProcessQueue_TwoSlots_RunsTwoAtTheSameTime\(
probe: present qf-studio/pilot func[[:space:]]\(d[[:space:]]\*Dispatcher\)[[:space:]]SetMaxConcurrentRunsFn\(
probe: present qf-studio/pilot func[[:space:]]TestDispatcher_PauseAdmission_BlocksNewPickupButNotRunningTask\(
probe: absent  qf-studio/pilot func[[:space:]]TestDispatcher_TwoRuns_StopWaitsForBot[h]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (parallel runs, step 11). A project worker with the run limit 2 can run two tickets at the same time (the queue function of ProjectWorker in `internal/executor/dispatcher.go` starts a second runOne; it returns only when no run is in flight). The functions around the worker were written for one run. This ticket proves each of them with two runs through the public functions of the Dispatcher, and fixes what a test finds:

- Stop of the Dispatcher cancels the context and waits for the workers. It must return only after both runs ended.
- GetRunningTaskIDs gives the running tickets; the upgrade drain in `cmd/pilot/upgrade.go` (the type liveWorkerTaskChecker) polls it until it is empty. It must give both tickets while both run, one after the first ended, none after both ended.
- The admission pause (PauseAdmission, PauseAdmissionFor and their resume functions) must stop the start of each new run of each worker, also the second run of a worker that has one run in flight; the runs in flight go on.
- QueuedOrRunningCount and the worker status (GetWorkerStatus: RunningTaskIDs, CurrentTaskID, MaxRuns) must count both runs.
- The rate limit signal after a run (the usage limit pause in `internal/executor/usage_limit_pause.go`) can come from two runs close together: the pause must be armed one time and released one time.

What must not happen: a test that passes only by a sleep (wait for a condition with a time limit); a change of the behaviour of a worker with the limit 1.

## Scope

1. Tests in `internal/executor/dispatcher_test.go`, each with a Dispatcher whose limit function gives 2, a backend that blocks until the test releases it (the form of TestDispatcher_PauseAdmission_BlocksNewPickupButNotRunningTask), two queued rows that can run together (rows as production makes them: each with its default branch pilot/ plus the task ID in TaskBranch, the no-decompose label, the source github, and texts that name different directories), and the race detector:
   - TestDispatcher_TwoRuns_StopWaitsForBoth
   - TestDispatcher_TwoRuns_GetRunningTaskIDsGivesBothThenOneThenNone
   - TestDispatcher_TwoRuns_AdmissionPauseBlocksTheSecondStartAndKeepsTheFirst
   - TestDispatcher_TwoRuns_QueuedOrRunningCountAndStatus
   - TestDispatcher_TwoRuns_TwoRateLimitSignalsArmOnePause
   - For a gap that the review of pull request 6840 found, in the form of TestProcessQueue_TwoSlots_ConflictingRowWaits: TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts (three queued rows in this order: A; B, which conflicts with A; C, which can run beside A. While A runs, C starts and B waits; B runs after A ended; each row runs one time).
2. A test in the directory of `cmd/pilot/upgrade.go` in the form of the tests of the drain there: TestUpgradeDrain_WaitsForTwoRunsOfOneProject (a fake of the worker interface that gives two IDs, then one, then none: the drain returns only after none).
3. Where a test fails on the code of today, fix the production code in the smallest way and name the fix in the PR body. Where each test passes with no production change, say so in the PR body: the ticket is then tests only.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run TestDispatcher_TwoRuns` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ -run TestUpgradeDrain` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run TestProcessQueue_TwoSlots` passes; paste the output into the PR body.
- [ ] Take the rows left for a conflict out of the row limit of the queue read in processQueue -> TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The queue function beyond a fix that a test of this ticket needs. A metric. The hot restart path beyond the drain. A limit above 2.

---

### LEG P12 — repo: qf-studio/pilot — title: feat(metrics): the gauge pilot_project_inflight_runs shows the runs in flight of each project

probe: present qf-studio/pilot func[[:space:]]startQueueDepthRefresh\(ctx
probe: present qf-studio/pilot func[[:space:]]\(d[[:space:]]\*Dispatcher\)[[:space:]]GetWorkerStatus\(
probe: present qf-studio/pilot func[[:space:]]\(m[[:space:]]\*Metrics\)[[:space:]]SetQueueDepth\(
probe: absent  qf-studio/pilot func[[:space:]]\(m[[:space:]]\*Metrics\)[[:space:]]SetProjectInflightRun[s]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (parallel runs, step 12). A project worker can run two tickets at the same time when its project has max_concurrent_runs 2. Before an operator sets that value on a host, the host must show how many runs each project has in flight. Today the metrics endpoint has pilot_queue_depth (one number for the host) and no number for a project.

How a metric reaches the endpoint today: the type Metrics in `internal/autopilot/metrics.go` holds the values (a setter such as SetQueueDepth; a map for a value with a label, for example the map PollerDeferredScopeOverlap with its record function and its copy in the snapshot); `internal/gateway/prometheus.go` writes the snapshot (the block of pilot_poller_deferred_scope_overlap_total is the model for a label; pilot_queue_depth is the model for a gauge). The value pilot_queue_depth is kept fresh by startQueueDepthRefresh in `cmd/pilot/main.go`, a loop with a ticker that the daemon start calls (its test is in `cmd/pilot/queue_depth_refresh_test.go`). The Dispatcher gives the state of each worker with GetWorkerStatus (a map from the project path to a status with RunningTaskIDs).

What must not happen: a full host path in a label (use the last element of the project path as the project label; when two projects have the same last element, add their numbers); a project that keeps an old number after its runs ended (each refresh writes the whole map, a project with no run has 0 or is absent); a production start path that has a dispatcher and does not start the refresh.

## Scope

1. `internal/autopilot/metrics.go`: a map of the runs in flight by project label, a setter SetProjectInflightRuns(map[string]int) that replaces the whole map (a copy), and the copy in the snapshot.
2. `internal/gateway/prometheus.go`: the gauge pilot_project_inflight_runs with the label project, written from the snapshot in a stable order (sorted labels), with a HELP and a TYPE line.
3. `cmd/pilot/main.go`: a refresh loop in the form of startQueueDepthRefresh (name it startInflightRunsRefresh) that takes a function giving the worker statuses, the metrics and an interval; it counts the RunningTaskIDs of each worker and calls the setter. Start it at each place of the daemon start that has both the dispatcher and the metrics, with the interval of the queue depth refresh. Name each place in the PR body.
4. Tests: in the directory of `cmd/pilot/queue_depth_refresh_test.go`, in its form: TestInflightRunsRefresh_CountsRunsByProject (a fake status function: two runs for one path, none for a second), TestInflightRunsRefresh_SameLastElementIsSummed, TestInflightRunsRefresh_ProjectGoesBackToZero. In the tests of `internal/gateway/prometheus.go`: TestPrometheus_ProjectInflightRuns (the three lines of the metric for two projects, sorted).

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./cmd/pilot/ -run TestInflightRunsRefresh` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/gateway/ -run TestPrometheus_ProjectInflightRuns` passes; paste the output into the PR body.
- [ ] Add to the map in SetProjectInflightRuns in place of the replace -> TestInflightRunsRefresh_ProjectGoesBackToZero fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The dashboard and the console. An alert rule. The queue wait histogram. The dispatcher.

---

### LEG P13 — repo: qf-studio/pilot — title: fix(executor): the collision function lets the default branch of a ticket pass — only a branch of a different ticket is a conflict

probe: present qf-studio/pilot func[[:space:]]conflictsWithRunning\(candidate
probe: present qf-studio/pilot func[[:space:]]soloRunConflict\(e
probe: present qf-studio/pilot func[[:space:]]mergedPRCheckBranch\(exec
probe: absent  qf-studio/pilot func[[:space:]]TestConflictsWithRunning_DefaultBranchIsNoConflic[t]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (parallel runs). The function conflictsWithRunning in `internal/executor/run_conflict.go` says whether a queued ticket can run beside the running tickets of its project. Its helper soloRunConflict refuses a row whose field TaskBranch is not empty, with the reason "a ticket continues an existing branch".

That rule came from a wrong statement in the ticket of this function. The field TaskBranch is set for EACH row: the lifecycle writes task.Branch into it, and the branch of a normal ticket is pilot/ plus its task ID. Measured on a production database on 2026-11-30: 902 of 902 rows of the last 60 days have TaskBranch set. So the function refuses each pair, and a project worker with the run limit 2 would never start a second run.

What the rule must catch: a row whose work lands on the branch of a DIFFERENT ticket (a fix on a borrowed branch, a child of a decomposed ticket on the branch of its parent). The comment of mergedPRCheckBranch in `internal/executor/dispatcher.go` describes both cases. The default branch of a ticket is the text pilot/ plus its task ID.

What must not happen: a row with a branch of a different ticket passes; a row with a continue-branch SHA or an inherited head passes (these two fields stay a conflict as they are).

## Scope

1. `internal/executor/run_conflict.go`, soloRunConflict: the field TaskBranch is a conflict only when it is not empty AND it is not the default branch of the row (pilot/ plus the task ID of the row). The fields ContinueBranchSHA and InheritedHead stay a conflict when not empty. Correct the comment of the rule.
2. Tests in `internal/executor/run_conflict_test.go`: a new test TestConflictsWithRunning_DefaultBranchIsNoConflict (two rows that can run together, each with its default branch in TaskBranch: no conflict; the same with the branch of a different ticket in the candidate, then in the running row: a conflict with the reason of the branch rule). Change the helper of the table test so that its base rows carry their default branch in TaskBranch, as production rows do; the cases for a task branch use the branch of a different ticket.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run TestConflictsWithRunning` passes; paste the output into the PR body.
- [ ] Refuse each row whose TaskBranch is not empty -> TestConflictsWithRunning_DefaultBranchIsNoConflict fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The other rules of the function. The queue function of the worker. The field itself and its writers.

---

### LEG G1 — repo: qf-studio/pilot — title: fix(gate): the push gate gives each test package 25 minutes — the executor package under the race detector passes the default 10 minutes on a loaded laptop

probe: present qf-studio/pilot run_check[[:space:]]"go[[:space:]]test[[:space:]]-short"
probe: present qf-studio/pilot ^test-short:
probe: absent  qf-studio/pilot race[[:space:]]-timeout[[:space:]]25[m][[:space:]]\./

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (side track; found at the release of 2026-12-01). The push gate `scripts/pre-push-gate.sh` runs its test step with no timeout flag, so each package gets the default 10 minutes of the Go test tool. On the laptop that pushes release tags, the package `internal/executor` with the race detector needs about 18 minutes when the machine is loaded. A tag push of 2026-12-01 failed for that reason only: `panic: test timed out after 10m0s`, `FAIL github.com/qf-studio/pilot/internal/executor 601.459s`. No assertion failed, and the test in flight was 4 seconds old. The same push passed with the environment value `GOFLAGS=-timeout=25m` (the test step took 1094 seconds).

The CI workflow `.github/workflows/ci.yml` already gives its test step 20 minutes for the same reason (GH-5185). The gate has no such value.

What must not happen: the gate skips a test, runs fewer packages, or loses the race detector. Only the time limit of one package changes. A test that hangs still fails the gate, after 25 minutes.

## Scope

1. `scripts/pre-push-gate.sh`, step 3 (the call of run_check with the name "go test -short"): add the flag `-timeout 25m` to the test command, between the race flag and the package pattern. Write a short comment above the step: the reason (the executor package under the race detector on a loaded laptop), the measured 1094 seconds, and this issue.
2. `scripts/pre-push-gate.sh`, the header comment: the line "Full gate: 224-287s measured" is old. Correct it: the full gate takes about 15 to 20 minutes on a laptop (1148 seconds measured on 2026-12-01), and the test step has a limit of 25 minutes for each package.
3. `Makefile`, the target test-short (its comment says that it is for the push gate): the same flag in the same position, so that the two commands stay equal.

## Acceptance

- [ ] `bash -n scripts/pre-push-gate.sh` passes; paste the output into the PR body.
- [ ] `grep -c -e 'race -timeout 25m' scripts/pre-push-gate.sh` prints 1; paste the output into the PR body.
- [ ] `grep -c -e 'race -timeout 25m' Makefile` prints 1; paste the output into the PR body.
- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The CI workflow. The docs-only fast path of the gate. The other steps of the gate. The time that the executor tests need (no test is changed or removed). A new environment value for the limit.

---

### LEG G2 — repo: qf-studio/pilot — title: fix(gate): the push gate gives each test package 25 minutes — the default 10 minutes fail a tag push from a loaded laptop

probe: present qf-studio/pilot run_check[[:space:]]"go[[:space:]]test[[:space:]]-short"
probe: present qf-studio/pilot ^test-short:
probe: absent  qf-studio/pilot race[[:space:]]-timeout[[:space:]]25[m][[:space:]]\./

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (side track; found at the release of 2026-12-01). It replaces an earlier issue with the same goal that was held before a pull request: its run also changed a test of the executor package, and that was outside its scope. This issue has the same change with a strict limit: two files, no test file.

The push gate `scripts/pre-push-gate.sh` runs its test step with no timeout flag, so each package gets the default 10 minutes of the Go test tool. On the laptop that pushes release tags, the executor package with the race detector needs about 18 minutes when the machine is loaded. A tag push of 2026-12-01 failed for that reason only: `panic: test timed out after 10m0s`. No assertion failed. The same push passed with a limit of 25 minutes (the test step took 1094 seconds). The CI workflow already gives its test step 20 minutes for the same reason.

What must not happen: the gate skips a test, runs fewer packages, or loses the race detector. Only the time limit of one package changes. A test that hangs still fails the gate, after 25 minutes.

What must not happen in this run: a change of a Go file. When a test fails in your run for a reason that this change cannot cause, do not change that test and do not repair it. Name the test and its output in the PR body, and finish this change. A different issue repairs the start order in the test TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts.

## Scope

1. `scripts/pre-push-gate.sh`, step 3 (the call of run_check with the name "go test -short"): add the flag `-timeout 25m` to the test command, between the race flag and the package pattern. Write a short comment above the step: the reason (the executor package under the race detector on a loaded laptop) and the measured 1094 seconds.
2. `scripts/pre-push-gate.sh`, the header comment: the line "Full gate: 224-287s measured" is old. Correct it: the full gate takes about 15 to 20 minutes on a laptop (1148 seconds measured on 2026-12-01), and the test step has a limit of 25 minutes for each package.
3. `Makefile`, the target test-short (its comment says that it is for the push gate): the same flag in the same position, so that the two commands stay equal.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] The diff has exactly two files: `scripts/pre-push-gate.sh` and `Makefile`.
- [ ] The test command of step 3 and the command of the target test-short each have the race flag, then the flag for 25 minutes, then the package pattern.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

Each Go file, tests included. The CI workflow. The docs-only fast path of the gate. The other steps of the gate. A new environment value for the limit.

---

### LEG G3 — repo: qf-studio/pilot — title: test(executor): the test of a free row behind a conflict accepts each order of its two first starts — each run has its own goroutine

probe: present qf-studio/pilot func[[:space:]]TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts\(
probe: present qf-studio/pilot func[[:space:]]TestProcessQueue_TwoSlots_RunsTwoAtTheSameTime\(
probe: present qf-studio/pilot second[[:space:]]call[[:space:]]=[[:space:]]%s,[[:space:]]want[[:space:]]%s:[[:space:]]it[[:space:]]can[[:space:]]run[[:space:]]beside

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (parallel runs). The test TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts in `internal/executor/dispatcher_test.go` pins that a free row starts beside the run in flight while the rows between them wait for a conflict. It reads the two first starts of the backend with waitStart and wants the row A first and the row C second.

That order is not a fact of the code. With the run limit 2, the function processQueue of the project worker in `internal/executor/dispatcher.go` hands each run to startRun, which runs it in its own goroutine, and the loop goes on to the next pick. So the calls of A and C can reach the backend in each order. On 2026-12-01 a run on a loaded host saw C first, and the test failed with no defect in the code.

The test TestProcessQueue_TwoSlots_RunsTwoAtTheSameTime in the same file already reads its two starts as a set. Use the same way here.

What must not get weaker: the test still fails when C does not start beside A (only one start arrives before the conflict rows are released), and it still fails when a row with a conflict starts while A is in flight (the call of noStart after the two starts stays, and the checks of the conflict rows stay).

## Scope

1. `internal/executor/dispatcher_test.go`, the test TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts: read the two first starts, then check that the two IDs are A and C in each order. The failure text names the two IDs that arrived. No other check of the test changes.
2. Look at the other tests of the same file with the name prefix TestProcessQueue_TwoSlots_ for the same fault (two calls of waitStart with a fixed order for two runs that start side by side). Correct each one in the same way. When a fixed order is right (the second run can start only after an event of the first run), leave it and say why in the PR body.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=30 ./internal/executor/ -run TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts` passes; paste the output into the PR body.
- [ ] `go test -race -count=3 ./internal/executor/ -run TestProcessQueue_TwoSlots` passes; paste the output into the PR body.
- [ ] The diff has exactly one file: `internal/executor/dispatcher_test.go`.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

Each file that is not a test. The order in which the worker starts its runs. The helpers of the test backend. Tests of other files.

---

### LEG Q1 — repo: qf-studio/pilot — title: feat(executor): a project can run three tickets at the same time — the fixed maximum of max_concurrent_runs goes from 2 to 3

probe: present qf-studio/pilot const[[:space:]]maxWorkerRuns[[:space:]]=[[:space:]]2
probe: present qf-studio/pilot const[[:space:]]maxProjectConcurrentRuns[[:space:]]=[[:space:]]2
probe: present qf-studio/pilot func[[:space:]]TestProcessQueue_TwoSlots_RunsTwoAtTheSameTime\(
probe: absent  qf-studio/pilot func[[:space:]]TestProcessQueue_ThreeSlot[s]_

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-664 (parallel runs). The config value projects[].max_concurrent_runs says how many tickets of one project run at the same time. Two constants fix its maximum at 2: maxProjectConcurrentRuns in `internal/config/config.go` (the config check and EffectiveMaxConcurrentRuns) and maxWorkerRuns in `internal/executor/dispatcher.go` (clampRunLimit and the size of the channel runEnds in the queue function). A value of 3 fails the config check; a value of 3 from an unchecked config is cut to 2 with no message.

A test window of one week on a production host (2026-12-01 to 2026-12-08) ran with the value 2: no conflicting pull request, no failed run of that project. The founder decided on 2026-12-08: the maximum is 3.

The collision function conflictsWithRunning in `internal/executor/run_conflict.go` compares a candidate with EACH run in flight. It needs no change for a third run. Do not change it.

## Scope

1. `internal/config/config.go`: maxProjectConcurrentRuns becomes 3. The error text of validateProjectMaxConcurrentRuns names the values 1, 2 and 3. Correct each comment that says "1 or 2", "at most 2" or "above 2".
2. `internal/executor/dispatcher.go`: maxWorkerRuns becomes 3. Correct each comment that names the limit 2 or "two runs" as the maximum. The log text "Starting a second run beside a run in flight" stays for the second run; the third run logs "Starting a run beside runs in flight" with the count of runs in flight as a field.
3. `configs/pilot.example.yaml` (the comment of max_concurrent_runs) and `docs/content/features/execution-modes.mdx`: the maximum is 3.
4. Tests in `internal/config/project_max_concurrent_runs_test.go`: the value 3 passes the check; the value 4 is an error; EffectiveMaxConcurrentRuns gives 3 for the value 3 and 3 for an unchecked value 7.
5. Tests in `internal/executor/dispatcher_test.go`, beside the TestProcessQueue_TwoSlots tests and with the same helpers: TestProcessQueue_ThreeSlots_RunsThreeAtTheSameTime (three rows that can run together and a limit of 3: three runs are in flight at the same moment), TestProcessQueue_ThreeSlots_FourthRowWaitsForAFreeSlot, TestProcessQueue_ThreeSlots_RowThatConflictsWithOneOfTwoRunsWaits (a row that shares a directory with the second run in flight does not start). A clamp case: clampRunLimit of 4 gives 3.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/config/ -run 'MaxConcurrentRuns'` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'TestProcessQueue_(Two|Three)Slots|ClampRunLimit'` passes; paste the output into the PR body.
- [ ] Set maxWorkerRuns back to 2 -> TestProcessQueue_ThreeSlots_RunsThreeAtTheSameTime fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The default of a project with no value (it stays 1 in this issue). The collision function. The poller limit orchestrator.max_concurrent. A memory or CPU guard.

## Refs

- Navigator TASK-664 in this repo

---

### LEG Q2 — repo: qf-studio/pilot — title: feat(config): parallel runs are the default — a project with no max_concurrent_runs takes orchestrator.default_max_concurrent_runs, which is 3 when unset

probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Config\)[[:space:]]EffectiveMaxConcurrentRuns\(
probe: present qf-studio/pilot func[[:space:]]\(c[[:space:]]\*Config\)[[:space:]]validateProjectMaxConcurrentRuns\(
probe: absent  qf-studio/pilot DefaultMaxConcurrentRuns[[:space:]]+int

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree. It needs #{{Q1}} merged first (the maximum 3).

Navigator TASK-664 (parallel runs). EffectiveMaxConcurrentRuns in `internal/config/config.go` gives 1 for a project with no max_concurrent_runs. So a host runs the tickets of one project one after the other until an operator writes the value into each project entry. The founder decided on 2026-12-08: parallel runs are the normal behaviour and the limit is 3.

A second run starts only for a ticket that the collision function allows (a GitHub ticket with the label no-decompose whose text names directories, and no common directory with a run in flight). Each other ticket still runs alone. This is why a default above 1 is safe.

The poller limit orchestrator.max_concurrent (the field MaxConcurrent of the orchestrator config, default 2) is the number of tickets that the pollers hand to the dispatcher at the same time. With its default 2 a third run of a project cannot start.

## Scope

1. `internal/config/config.go`: a new field DefaultMaxConcurrentRuns (yaml default_max_concurrent_runs) in the orchestrator config, beside MaxConcurrent. The config check accepts 0 (unset), 1, 2 and 3; each other value is an error that names the key and the value.
2. EffectiveMaxConcurrentRuns: a project with a value of 1 or more keeps its value (cut to the maximum). A project with no value, and a path that matches no project, take orchestrator.default_max_concurrent_runs; when that is unset the result is 3. A nil config still gives 1.
3. The default of orchestrator.max_concurrent in the default config goes from 2 to 3. A config file that sets the key keeps its value.
4. `configs/pilot.example.yaml` and `docs/content/features/execution-modes.mdx`: the new key with its default, the sentence "a project runs up to three tickets at the same time; set the key to 1 for serial runs", and the rule that the project value wins.
5. Tests in `internal/config/project_max_concurrent_runs_test.go`, table-driven: no value anywhere gives 3; the global key 1 gives 1; the global key 2 with a project value 3 gives 3; a project value 1 with the global key 3 gives 1; the global key 4 is a config error; an unknown path takes the global key; a YAML round trip of the new key. Update the tests that expect 1 for an unset project.
6. Search the tests of `internal/executor/dispatcher_test.go` and of the package cmd/pilot for a config with no value that expects serial runs; give such a test the explicit value 1.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/config/` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/executor/ -run 'TestProcessQueue|TestDispatcher'` passes; paste the output into the PR body.
- [ ] EffectiveMaxConcurrentRuns returns 1 for a project with no value -> the test case "no value anywhere gives 3" fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The collision function. The dispatcher. A memory or CPU guard. The dashboard.

## Refs

- Navigator TASK-664 in this repo

---

## Out of Scope

- Lanes by complexity class and trust-tier auto-merge (roadmap milestones after this one).
- More than two runs for one project.
- A change of `orchestrator.max_concurrent` (it limits poller goroutines, not runs).
- A merge queue for pull requests of one repository: the conflict steps of autopilot handle a conflict; the window measures whether that is enough.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| How two creations of one repository are serialized | One shared WorktreeManager for each repository; one lock for each repository in a package registry | The lock registry | A manager holds the base branch of its task; a shared manager would mix the base branches of two tasks |
| Order of the program | Lanes first; parallel runs first | Parallel runs first | Baseline 2026-11-30: 93 % of runs are one class; the queue tail is the largest wait |
| First value of the limit | Two; the poller value (five) | Two for one project | The memory of the host and the conflict rate are not measured for more |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/executor/ -run 'TestRepoCreationLock|TestWorktreeManagers_|TestCreateAgentWorkspace'
```

---

## Done

- [x] Steps 1 to 12 are merged and released
- [x] The window of step 13 ran one week; its numbers are in the status line and the window log of this document (not in the throughput roadmap)
- [x] The founder decision after the window is recorded (keep two, go back to one, or widen)

---

## Refs

- `.agent/system/throughput-roadmap.md` (baseline and execution rows of 2026-11-30)
- `.agent/tasks/archive/TASK-393-throughput-acceleration.md` (the plan of July; its line numbers and its statement on `max_concurrent` are out of date)
- Code research of 2026-11-30 15:35Z (session report): the project worker, the worktree manager, the agent workspace, the scope hold of the SDK poller

---

**Last Updated**: 2026-11-30

## Refs

- P1 → https://github.com/qf-studio/pilot/issues/6804
- P4 → https://github.com/qf-studio/pilot/issues/6806
- P5 → https://github.com/qf-studio/pilot/issues/6807
- P2 → https://github.com/qf-studio/pilot/issues/6810
- P3 → https://github.com/qf-studio/pilot/issues/6811
- P6 → https://github.com/qf-studio/pilot/issues/6816
- P7 → https://github.com/qf-studio/pilot/issues/6823
- P8 → https://github.com/qf-studio/pilot/issues/6824
- P9 → https://github.com/qf-studio/pilot/issues/6825
- P12 → https://github.com/qf-studio/pilot/issues/6830
- P10 → https://github.com/qf-studio/pilot/issues/6835
- P13 → https://github.com/qf-studio/pilot/issues/6839
- P11 → https://github.com/qf-studio/pilot/issues/6843
- G1 → https://github.com/qf-studio/pilot/issues/6852
- G3 → https://github.com/qf-studio/pilot/issues/6854
- G2 → https://github.com/qf-studio/pilot/issues/6855
- Q1 → https://github.com/qf-studio/pilot/issues/6941
- Q2 → https://github.com/qf-studio/pilot/issues/6942
