# SOP: Authoring Pilot Issues for a New Project

**Category:** onboarding
**Created:** 2026-07-03
**Trigger:** Onboarding any new repo into `~/.pilot/config.yaml` `projects:`, or filing the first batch of `pilot`-labeled issues against a fresh codebase.

## Why this exists

2026-06-30 live incident (`alekspetrov/ai-coding-summit`, Next.js/pnpm): first Pilot run on a new repo failed end-to-end — issues wrongly spec-rejected, tasks self-bootstrapped conflicting scaffolds, autopilot spun a conflict close→re-execute loop through 3 PRs. Every failure mode was already documented in the knowledge graph; the issues were authored without consulting it. This SOP is the checklist that prevents the repeat.

Related memories: `learning_pilot_issue_spec_guard_headers`, `feedback_pilot_issue_section_headers`, `feedback_use_nav_task_for_issues`, `feedback_conventional_title_required`, `bug_handleconflict_no_refile`, `bug_inherited_spec_full_reimplement`.

## Rule 1 — Scaffold lands first, alone

The **first issue on any new repo is scaffold-only** (package manifest, tsconfig/go.mod, test config, lint config, base lib files). No dependencies, no features. **Wait for its PR to merge to `main` before any dependent issue is labeled `pilot`.**

Why: dependent tasks that find no scaffold self-bootstrap their own (each invents its own `package.json`/`Makefile`) → every PR conflicts with every other → autopilot close→re-execute churn.

## Rule 2 — H2 section headers, exact set

The spec validator (`internal/adapters/github/spec_validator.go`) requires at least one **H2** header from: `## Acceptance`, `## Implementation`, `## Context`, `## Background`, `## Approach`, `## Design`, `## Refs`.

- `### Acceptance criteria` (H3) **fails** the check today → issue gets `pilot-spec-incomplete` then `pilot-blocked` within two poll cycles.
- Always author `## Context` + `## Acceptance` + `## Implementation` as H2. Sub-structure below them is free.
- Escape hatch for trivial issues: `pilot-skip-spec-check` label.

## Rule 3 — Dependencies are `#N` refs, never prose

The poller's dependency gate (`ParseDependencies`, poller.go) only matches `Blocked by: #N` / `Depends on: #N` / `Requires: #N` with a **numeric issue ref**. Prose like `Blocked by: TASK-01 scaffold` is **silently ignored** — the issue dispatches immediately.

Flow: file the scaffold issue first → capture its number → every dependent body carries `Blocked by: #<that number>`.

### Rule 3b — Backtick only paths that exist on main

The dispatcher's referenced-path prerequisite gate treats backticked repo-path-like spans in the issue body as prerequisite files and holds the task ("Task held: prerequisite not on main", re-checked every poll, indefinitely) if any is missing from the default branch. 2026-08-25 incident (GH-5221): a *fabricated test-fixture path* written in backticks (`navigator/9.0.0/templates/DEVELOPMENT-README.md` — intentionally fake) held the task for 12+ cycles until the body was reworded. Describe hypothetical/fixture/to-be-created paths in prose, not backticks; the hold clears automatically on the next poll after `gh issue edit`.

The class is broader than fake fixtures — everything backticked that is not literally a file on the repo's default branch trips it:

- **Home-directory / user-config paths** (2026-08-27 incident, GH-5246 → refiled #5251): a backticked user-home config path held the task 20 cycles across TWO `pilot-needs-human` escalations; a home-dir path can never exist on main. Write "config.yaml in the pilot home directory" in prose.
- **Globs** (`docs/pages/**/name.mdx`) — not a literal path, same hold.
- **Go type refs** (`pkg.Type`) — 2026-08-27, GH-5241 held 12 cycles over a backticked type name.
- **To-be-created files in the Files section** (2026-09-30, GH-5509): a nav-task doc listed the new files the task would create in backticks (`internal/typesafe/config.go` style) plus two paths with a missing `internal/` prefix; held from the first tick. Write new files as prose ("new file internal/typesafe/config.go"). Pre-flight before `gh issue create` / `gh issue edit --body-file`: every backticked span with a `/` and an extension must pass `git cat-file -e origin/main:<path>`; the hold reason names only the FIRST missing path, so fix all of them in one edit.
- **Paths from ANOTHER repo** (2026-10-07, ui#203): a console-ui issue that quoted the producer file `internal/allowanceapi/routes.go` from pilot-console was held 20 cycles → `pilot-needs-human`. The probe checks the task's own repo only. Name cross-repo files in plain text ("pilot-console internal/allowanceapi/routes.go"), or cite the GitHub URL. **Recurred 2026-10-08 (ui#205)**: a backticked pilot-repo docs path (`content/integrations/github.mdx`) held the task 5 ticks; `gh issue edit` that inlined the content cleared it on the next tick because no execution row had escalated yet.
- **Git ranges and refs with a dot** (2026-09-30, GH-5527): `origin/main..HEAD` in backticks held the task — the extractor's rule is *backticked span, no whitespace, contains `/`, not a URL, no glob chars, and a dot after the last slash* (`ExtractReferencedPaths` in `internal/executor/dependency_detector.go`). `origin/main`, `pilot/GH-5520`, `internal/autopilot/` pass (no dot); `origin/main..HEAD`, `foo/v1.2` do not. Exact pre-flight, no guessing: drop a throwaway `_test.go` in `internal/executor/` that prints `executor.ExtractReferencedPaths(body)` for each body, then `git cat-file -e origin/main:<path>` every result.

Recovery depends on state: if no execution row exists yet, `gh issue edit` clears it next poll (GH-5216 healed live). Once the gate has escalated (label churn + `pilot-needs-human`, execution finalized `skipped`), the paths are cached on the execution row and a body edit does NOT clear it — **close + refile** (mem-175; GH-5145, GH-5246). A gate-held task also shows a done-looking `skipped` row in the queue history — that row is the hold finalization, not delivered work.

### Rule 3c — Single-fix issues with `##` headings and >200 words get epic-decomposed (2026-09-30)

`detectEpic` (`internal/executor/complexity.go`) fires on structural markers (`##`, "phase", "stage", "step") plus >200 words even with zero checkboxes; GH-5527/5529/5530 (bug reports in the Problem/Fix/Acceptance/Refs shape) were all classified `epic` and entered planning mode. For any issue meant to ship as ONE PR: add the `no-decompose` label at creation (`gh issue create --label pilot --label no-decompose`), or keep the body under 200 words. Recovery when it already fired: `pilot task cancel` refuses running rows — kill the Claude child, let the row go terminal, add `no-decompose`, then cycle the `pilot` label (a fresh label event re-arms a canceled/failed GH task; the retry reads live labels and logs `decomposition skipped: no-decompose label`).

### Rule 3d — Pin the premise with `probe:` lines (2026-10-22)

Two wave-1 legs merged with design defects because the premise was never checked against the counterpart repo: C8 added a second enforcer of `daily_ticket_cap` (the fleet reconciler already had one), C3 decoded `kind`/`mode`/`reason`/`title` that the daemon's approvals route never emits. `scripts/nav-dispatch-legs.py` now accepts probe lines inside a `### LEG` body; they are checked with `git grep -E` on that repo's `origin/main` during pre-flight and stripped from the filed body:

```
probe: absent  qf-studio/pilot-console enforceDailyTicketCap
probe: present qf-studio/pilot         json:"kind"
```

`present` needs a match, `absent` needs none; a mismatch aborts the run. **An `absent` probe is grepped over the whole repo at `origin/main`, task docs included (2026-10-28, three aborts in one day: TASK-610 `max_diff_chars`, TASK-613 `checkout: yes, files read`, TASK-616 `PILOT_CHANGED_PACKAGES`): once the task doc is committed, any prose it carries matches itself. Write `absent` probes as Go symbols that the leg will create (`func ChangedGoPackages\(`, `pmr\.MaxDiffChars`), never as config keys, log text or comment lines that the doc also quotes. git grep's ERE has no `\s`; use a literal space or `[[:space:]]`.** Write one probe per claim the leg rests on ("no enforcer exists yet", "the producer emits this field", "this helper exists"). Every probed repo needs a `--checkout`.

### Rule 3e — Say what ends each wait, lock and limit (2026-12-25)

On 12-24 a leg said that no code may stop a merge. The code did that, and a merge that hangs then held the self-upgrade with no end. A leg that changes a wait, a lock, a limit, a retry or a cancel has the section `### What ends it`, with one bullet for each of them. Each bullet answers three questions: what ends it, who waits on it, and what happens when it hangs.

```
### What ends it
- The merge of the project clone: it ends when git exits or after 30 minutes, when the daemon stops it; the self-upgrade waits on it; a merge that hangs fails at the limit with an error, and the self-upgrade continues.
```

A bullet `- none: REASON` is allowed when the words are there and no behaviour changes. `scripts/nav-dispatch-legs.py` counts the risk words in the `## Scope` of the leg (lock, mutex, timeout, time limit, deadline, SIGTERM, SIGKILL, kill, cancel, drain, hang and their listed forms; the whole body when there is no Scope). With two or more words and no such section with a bullet, the pre-flight fails. The script does not read the text of the bullets and does not count the words wait and retry: the writer answers for those. The section stays in the filed issue; put it after the Scope text, before `## Acceptance`.

## Rule 4 — Serialize anything that touches shared root files

The parallel scope-overlap guard keys on **directories** named in issue bodies; two issues that both create root files (`package.json`, `tsconfig.json`, lockfiles) are NOT detected as overlapping. Until that's fixed in code, chain such issues with `Blocked by: #N` so they run one at a time.

## Rule 5 — Conventional-commit titles

`type(scope): description` — autopilot rejects PR creation otherwise.

## Rule 5b — Write acceptance bullets in the evidence gate's dialect (2026-09-30)

The acceptance-evidence gate (`internal/executor/acceptance_evidence.go`) only
produces a `## Evidence` block for bullets it can classify. Everything else is
`other` and renders nothing — the PR body then has NO evidence section and it
looks like the gate did not run (PR #5512 on v2.276.8: gate ran, five bullets,
all `other`, zero output).

Two shapes are recognised today:

- **Paste-output** — the bullet contains one of `pasted into the PR body`,
  `paste the output`, `terminal output`, `evidence in the PR body`,
  `into the PR body`, `output line`, and the command is in backticks and on
  the allowlist (`go`, `make`, `npm`, `npx`, `bun`, `bunx`, `pnpm`, `yarn`,
  `pytest`, `cargo`):
  `- `go test -race ./internal/alerts/` passes; paste the output into the PR body.`
  **The command(s) must be the only inline code spans in the bullet.** The
  phrase branch takes every backticked span as a command, so a bullet that also
  backticks an identifier (`warning`, `pool-03`, a type name) is reported
  "command not in allowlist" and the real command never runs — seen on nine
  `bun run test …` bullets, console-ui PR#200–#202, 2026-10-05 (fix: pilot#5617).
  Put other identifiers in plain text or quotes until that ships.
- **Rule 5c — no shell-operator characters inside the command span** (2026-10-06,
  console PR#363): the evidence runner rejects a command whose span contains
  `|`, `&`, `;`, `>` or `<` ("shell operators are not allowed in evidence
  commands") — a Go `-run 'Allowance|PlatformKey'` regex alternation counts.
  Write one bullet per `-run` pattern, or use a prefix pattern
  (`-run 'TestAllowance'`), never `|` inside the span.
- **Mutation pin** — `<change description> -> <TestName> fails`, arrow
  required, positive polarity only (negated outcomes are not pins):
  `- delete the `|| mutationNegatedFailsRe.MatchString(outcome)` clause -> TestClassifyAcceptanceItem_NegatedOutcomeIsNotMutation fails`

**No shell operators in the command, even quoted.** The runner is argv-exec and
refuses `|`, `;`, `&&`, `>` anywhere in the span: `go test ./x -run 'A|B'` renders
"Not verified: shell operators are not allowed in evidence commands" (PR #5515,
PR #5510 revision, 2026-09-30). Use a prefix pattern instead: `-run Acceptance`.

Not recognised (renders nothing): `go test ./x passes`, `CI green`,
`tests pass`, `the new test fails when X is reverted` (no arrow), `state the
pin in the evidence block`. Put at least one bullet of each shape in every
issue that adds or changes a test.

## Rule 5d — No gate re-runs as evidence on repos with slow gates (2026-10-26)

The evidence runner executes every paste-output bullet as a subprocess **inside the task's own budget**, after the quality gates already ran. On the pilot repo `make build`, `make test`, `make lint` take 21–36 min on the box, so the once-standard bullet "`make build`, `make test`, `make lint` pass — paste the output into the PR body" doubles that time and blows the 60-minute complex budget: 2026-10-26 four runs (GH-5861 ×2, GH-5864, console-ui GH-280 on the 30-minute trivial budget) finished Claude and the gates, then died in evidence, and PR creation failed on the dead ctx with the branch already pushed (pitfall `evidence-rerun-of-quality-gates-blows-task-budget-pr-create-on-dead-ctx`; durable fix TASK-597).

- Never add a make build/test/lint paste-output bullet on the pilot repo (or any repo whose gates run those commands). The gates are the evidence; the PR body carries their result.
- Prefer one targeted bullet per package: `go test -race ./internal/approval/ -run TestCheckApproval` — a package-wide `./internal/executor/` run is ~10 min by itself.
- Budget check before filing a complex issue: expected Claude time + gate time + every paste-output bullet must stay under the repo's complex timeout (box: 60m). If it cannot, split the issue or ask the operator to raise `executor.timeout.complex`.

## Rule 6 — Per-project config before the first run

In `~/.pilot/config.yaml` for the new project:

1. **Quality gates**: the global `quality.gates` (typically `make build/test/lint` for the Pilot repo) applies to **every** project — a repo without a Makefile fails every gate. Until per-project overrides exist, either adjust global gates or ensure the scaffold provides matching `make` targets that map to the repo's real commands (e.g. Makefile wrapping `pnpm build/test/lint`).
2. **Execution mode**: prefer `orchestrator.execution.mode: auto` (parallel + overlap guard) over bare `parallel` once the `auto` wiring fix ships; before that, `sequential` is the safe choice for a brand-new repo's first batch.
3. **Token durability**: launch with `GITHUB_TOKEN=$(gh auth token) pilot start ...` or a fine-grained PAT in config. A dead token 401s **all** polling silently.

## Rule 7 — Actions-only repos with zero `required_checks` timed out at `waiting_ci` (fixed GH-4384)

2026-07-16 incident (`qf-studio/pointer`, first cycle): PRs #5/#6/#7 all timed out at `waiting_ci` after 30m with green checks (`gh pr checks` passing). Root cause: the new repo had no `required_checks` and `ci_checks.mode: auto` — GitHub Actions only ever writes check-runs, never legacy commit statuses, so the CI watcher's fallback to the combined-status endpoint saw a permanent `state=pending`/`total_count=0` for that repo. Fixed in `internal/autopilot/ci_monitor.go` (`checkAutoDiscoveredRuns`): once check-runs have been discovered for a SHA, completion is always evaluated from those discovered check-runs — the legacy combined-status endpoint is never consulted again for that SHA, even on a transient empty check-runs read. Established repos with a non-empty `required_checks`/`ci_checks.required` allowlist were unaffected (see GH-4333→#4342). No config action needed post-fix, but if a new repo still hits `waiting_ci` timeouts with green checks, check `daemon.log` for "CI checks discovered" vs a "using commit-status API" line for the same SHA — the latter after the former is the regression signature.

## Pre-flight checklist (before adding the `pilot` label)

- [ ] Every premise the leg rests on has a `probe:` line (Rule 3d); the dispatch dry run is clean.
- [ ] A leg that changes a wait, a lock, a limit, a retry or a cancel has `### What ends it` with one bullet for each of them (Rule 3e).
- [ ] No make build/test/lint paste-output bullet; every evidence bullet is a targeted `-run` test (Rule 5d).

- [ ] Scaffold issue merged to `main` (Rule 1) — or this IS the scaffold issue
- [ ] Body has H2 `## Context` / `## Acceptance` / `## Implementation` (Rule 2)
- [ ] All deps expressed as `Blocked by: #N` (Rule 3)
- [ ] No two open issues create the same root files (Rule 4)
- [ ] Title is `type(scope): description` (Rule 5)
- [ ] Project entry + gates + token verified in config (Rule 6)
- [ ] Issue authored as a `### LEG` block in the task doc and filed by `scripts/nav-dispatch-legs.py` (SOP `development/dispatch-task-legs-to-pilot.md`), not ad-hoc `gh issue create`

## Refs

- Plan: `.agent/tasks/TASK-378-new-project-onboarding-hardening.md`
- Code fixes tracked as `pilot` issues B0–B5 (see task doc)
