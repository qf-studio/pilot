# Pilot Development Navigator

**Navigator plans. Pilot executes.**

## WORKFLOW: Navigator + Pilot Pipeline

**This session uses Navigator for planning, Pilot for execution.**

### The Pipeline

```
┌─────────────────┐                          ┌─────────────────┐
│   /nav-task     │  ───── plan ──────────►  │  GitHub Issue   │
│   (Navigator)   │       --label pilot      │  (with pilot)   │
└─────────────────┘                          └────────┬────────┘
        ▲                                             │
        │                                             ▼
        │ iterate                            ┌─────────────────┐
        │ if needed                          │   Pilot Bot     │
        │                                    │   (executes)    │
┌───────┴─────────┐                          └────────┬────────┘
│   Review PR     │  ◄──── creates PR ───────────────┘
│   Merge/Request │
└─────────────────┘
```

### Workflow Steps

| Step | Command | Action |
|------|---------|--------|
| 1. Plan | `/nav-task "feature description"` | Design solution, create implementation plan |
| 2. Execute | `scripts/nav-dispatch-legs.py` on the doc's `### LEG` blocks — SOP [`sops/development/dispatch-task-legs-to-pilot.md`](sops/development/dispatch-task-legs-to-pilot.md) | File each leg as a `pilot` + `no-decompose` issue after a path/probe dry run |
| 3. Review | `gh pr view <n>` | Check Pilot's PR |
| 4. Ship | `gh pr merge <n>` | Merge when approved |

### Quick Commands

```bash
# Plan a feature (Navigator does the thinking)
/nav-task "Add rate limiting to API endpoints"

# Hand off to Pilot — legs in the task doc, filed by the dispatch script
#   (SOP sops/development/dispatch-task-legs-to-pilot.md; one --label, so no-decompose first, pilot second)
python3 scripts/nav-dispatch-legs.py .agent/tasks/TASK-XX-slug.md --checkout qf-studio/pilot=. --only A1 --dry-run
python3 scripts/nav-dispatch-legs.py .agent/tasks/TASK-XX-slug.md --checkout qf-studio/pilot=. --only A1 --label no-decompose
gh issue edit <N> --add-label pilot

# Check Pilot's queue
gh issue list --label pilot --state open

# Review PR
gh pr view <number>

# Merge when ready
gh pr merge <number>
```

### Rules

| Do | Don't |
|----|-------|
| Use `/nav-task` for planning | Write code directly |
| Create issues with `pilot` label | Make commits manually |
| Review every PR before merging | Create PRs manually |
| Request changes on PR if needed | Approve without review |
| Let merged work ride the 16:00 CET release train | Cut ad-hoc releases (incidents only — see Release Cycles) |

### Release Cycles (workflow decision, 2026-07-09 — mem-104)

Work is organized in **cycles** (Linear-style), layered ON TOP of the
Navigator + Pilot pipeline above — planning/dispatch/review/merge are
unchanged; cycles govern **scope and release cadence** only:

1. **Ideate & research** — as before (`/nav-task`, navigator-research agents).
2. **Plan the cycle** — pick the updates that ship this cycle; the cycle
   **ends before the release train**, so scope what can merge by then.
3. **Execute & collect** — dispatch to Pilot; merged PRs **accumulate on
   `main` unreleased**. Merged-but-unreleased is the NORMAL state, not an
   incident (do not "fix" it — see mem-093 for what an actual release wedge
   looks like).
4. **Release** — the scheduled train tags at **16:00 Europe/Berlin**. The
   pilot repo is **daily** (`schedule: "0 16 * * *"`); the other project
   repos are Mon–Fri (`0 16 * * 1-5`). Config in `~/.pilot/config.yaml`.

**The one exception**: incidents. A production-impacting fix does NOT wait
for the train — release ASAP (out-of-band tag is safe; the releaser reads
its baseline live from git tags, mem-093).

**Cutover COMPLETE (2026-07-10)**: pilot repo flipped `on_merge → on_schedule`
after two prerequisites landed — #4150 (append ` (#N)` to squash titles so
`resolveTrainMemberPRs` can resolve members; without it `on_schedule` skips
every tick with "no resolvable member PRs") and #4174 (no-tags-repo first
release). Verified live: scheduler runs `0 16 * * *`, next_run correct, no
release cut on restart. Watch item: the train still skips a repo whose
squash commits predate #4150, or a repo with zero tags.

---

## CRITICAL: Core Architecture Constraints

### 1. Navigator Integration (runner.go)

**NEVER remove Navigator integration from `internal/executor/runner.go`**

The `BuildPrompt()` function MUST invoke `/nav-loop` mode when `.agent/` exists. This is Pilot's core value proposition:

```go
// LocalMode takes priority — checked FIRST (GH-2103, bench val10)
if task.LocalMode {
    return r.buildLocalModePrompt(task)  // problem-solving prompt, no PR constraints
}

// Navigator-aware prompt structure for medium/complex tasks
if useNavigator {
    sb.WriteString("Use /nav-loop mode for this task.\n\n")  // <- NEVER REMOVE
    // ... PILOT EXECUTION MODE override for CLAUDE.md rules
}
```

**LocalMode priority (GH-2103)**: `task.LocalMode` MUST be checked before Navigator detection. Sandbox environments (bench, CI) may have `.agent/` directories that hijack the prompt to Navigator path. LocalMode = problem-solving prompt without PR workflow constraints.

**Incident 2026-01-26**: Navigator prefix was accidentally removed during "simplification" refactor. Pilot without Navigator = just another Claude Code wrapper with zero value.

### 2. Navigator Auto-Init (v0.33.16+)

Navigator is now auto-initialized for projects without `.agent/`. In `runner.go Execute()`:

```go
// Auto-init Navigator if configured and missing
if r.config.Navigator.AutoInit && !initialized {
    r.maybeInitNavigator(task.ProjectPath)  // Creates .agent/ from templates
}
```

Disable via config: `executor.navigator.auto_init: false`

---

## Quick Navigation

| Document | When to Read |
|----------|--------------|
| CLAUDE.md | Every session (auto-loaded) |
| This file | Every session (navigator index) |
| `.agent/system/FEATURE-MATRIX.md` | What's implemented vs not |
| `.agent/system/ARCHITECTURE.md` | System design, data flow |
| `.agent/system/PR-CHECKLIST.md` | Before merging PRs in `--env=prod` mode |
| `.agent/system/jev-gates-roadmap.md` | Before adding a Jev/TypeSafe classifier to any gate: triage rule, UPGRADE vs SKIP verdict per gate, sequencing, shadow rollout protocol |
| `.agent/product/PRICING-MODEL.md` | **What we charge for and why** — $499 flat, 100 tickets included (Sonnet 5.5), own key past the cap; v3 (packs) researched 10-13, TASK-546. Canonical; read before any pricing conversation |
| `.agent/product/LEGAL-TERMS.md` | **Source of truth for `/terms`, `/refunds`, `/privacy` and the licence summary on pilotcloud.dev** — DRAFT 10-14, `[FOUNDER]` fields + lawyer review open; numbers live on the pricing page, never here |
| `.agent/product/UNIT-ECONOMICS.md` | Cost, margin, break-even and customer TCO per tenant — measured, not modelled |
| `.agent/tasks/TASK-XX.md` | Active task details |
| `.agent/sops/*.md` | Before modifying integrations |
| `.agent/sops/operations/resolve-pre-pr-review-hold.md` | A run ended `needs_human` with "pre-PR review: blocking defects not fixed": fix the branch, edit the issue, or close it |
| `.agent/system/references/reference_slack_notifications_routing.md` | Before touching Slack/alert/approval destinations on the box (which channel gets what, the 3 keys, restart rule) |
| `.agent/.context-markers/` | Resume after break |

### Research Reports (research/)

- `research/ai-coding-agent-products-price-extra/report.md` — Cost-plus 1-4% per ticket loses money; keep Pilot's flat plan (47 sources, 2026-10-13)
- `research/many-software-development-agencies-3-15/report.md` — Small software agencies: founder-bought tools, cheap seats, consent-gated agent adoption (45 sources, 2026-10-22)
- `research/should-autonomous-coding-agent-product-pilot/report.md` — Support Forgejo in the daemon as a community adapter, not Console yet (36 sources, 2026-11-25) — **replaced 12-22: Forgejo is postponed (mem-367); PR 6711 and #6512 are closed**

## Current State

**Current Version:** **v2.348.4** (12-28 15:04Z, the daily release: the retry prompt, the approval card, the title of a repair, "merged" only after GitHub reports it). Before it v2.348.3 (12-28 10:06Z, released by hand on the founder's word: a local run keeps the uncommitted changes of the user, TASK-703). Before it v2.348.2 (12-27, the daily release: the retry prompt of direct mode shows the diff of the rejected attempt, PR 7080). The history of the earlier releases is in the GitHub Releases and in `tasks/archive/`.

**PRIORITY (founder directive 2026-07-26 — supersedes 07-17):** **SaaS/platform UNPARKED — TASK-405 is active work again.** The 07-17 ordering (pointer delivery → pilot reliability → SaaS parked) held while the dispatch-reliability chain was open; that chain closed with v2.246.0 on 07-25. Pointer and pilot reliability remain live tracks but no longer gate S-milestone dispatch. Memory: `founder-priority-pointer-first-saas-parked` (superseded).

**Recent (Oct 27 – Nov 6 2026; detail lives in `system/saas-roadmap.md`, `system/side-chat-navigator.md`, `tasks/archive/`, memories and git log — do not re-grow this block, replace it):**
- **11-04 pm→11-05: BILLING-MODE COMPLETE + v2.312.0 + GATE TIMEOUTS + PADDLE VERIFICATION SUBMITTED.** [TASK-631](tasks/archive/TASK-631-switchable-claude-billing-mode.md): A2 PR#6057 (post-merge blocking → #6058 reopened by hand → PR#6065) · A3 PR#6061 · A4 #6064 → PR#6066 · **v2.312.0 auto-cut 14:47Z, box 15:11Z** · B1 usage-limit fallback #6069 → PR#6070 + minors PR#6072 + B2 #6073 → PR#6074 (fallback gates admission synchronously) — all on main, unreleased. [TASK-635](tasks/archive/TASK-635-autopilot-ci-poll-api-outage-hold-not-terminal-failed.md) H1 PR#6059 + fix PR#6062 in v2.312.0. [TASK-620](tasks/archive/TASK-620-pre-pr-reviewer-replaces-self-review-and-judge.md) L10 #6079 → PR#6087 (a "PR — body" defect never blocks or files; minors pin in the test file) — found via the console session's 3× `reject_vague` chain; severity-miss + minors-cap=1 data points for the 11-05 enforce call. [TASK-636](tasks/archive/TASK-636-quality-gate-timeout-fail-closed-process-group.md) (scrappydog #6075/#6076, both verified): G1 PR#6085 fail-closed + G2 PR#6088 `internal/procgroup`; community PRs #6077/#6078 (RyoKusnadi) closed with credit. studio-sdk#156 → PR#157: `GH-<n> in:title` search matched "$299" (ui#299 false-done → ui#302); pitfall memory updated; **pin bump v0.38.5 → v0.38.6 dispatched 11-05 16:10Z as [pilot#6106](https://github.com/qf-studio/pilot/issues/6106)**. [TASK-497](tasks/archive/PILOT-CLOUD-TASKS-MOVED.md): the infra contractor confirmed console-api prod-0.1.62 + billing live; live smoke step 1 passed, step 2 → 502 `transaction_checkout_not_enabled` → Paddle **verification submitted 12:21Z** (Chrome), domain in review, default payment link empty until approval, discount `SMOKE1105` (24 h), ui#341 → PR#344 (silent 502 fixed); step-01 audit: everything from L7 in place. paddle-sandbox MCP: plugin placeholder unfilled → user-scope server added with the Doppler key. Canary tenant still pending (does not wait on Paddle).
- **11-03 pm→11-04: BILLING-MODE DAY TWO — v2.311.0 OUT, FLEET HOLD LIFTED, ALL TASK-634 + L9 + F5 LEGS MERGED, A2/A3 + F6 + TASK-635 DISPATCHED, PADDLE FLIPPED ON.** [TASK-633](tasks/archive/TASK-633-billing-mode-post-merge-fast-follow.md): F4 PR#6036 hand-merged 16:56Z (own-PR approve refused; merge = approval) → **v2.311.0** tagged 17:21Z, box hot-upgraded 17:27Z; F5 #6038 → PR#6046; F6 #6050 (F1/F2 residue: alert text + CLI runners + reviewer alert, scaffold order, failed-delete discard, cost assertion). [TASK-634](tasks/archive/TASK-634-declined-run-repick-and-evidence-fail-false-fix-issue.md) (GH-6031 post-mortem: evidence FAIL trimmed away → reviewer blocked by contract → Pilot declined with a reason nobody saw → decline re-picked → cap): A1 PR#6039 · B1 PR#6043 · C1 PR#6044 all merged 11-03, unreleased. [TASK-620](tasks/archive/TASK-620-pre-pr-reviewer-replaces-self-review-and-judge.md): 11-03 read 6/7 criterion-2 numbers pass (42 runs, 88.6 % agreement, RC 23.8 %, median 109 s), day count 3/5 → enforce call 11-05; L9 (review runs after the evidence) #6037 → PR#6045 merged, its test-depth fix PR#6049 + minors PR#6055 (hand-merged 11-04 11:35Z after a GitHub 500 burst failed it in autopilot → [TASK-635](tasks/archive/TASK-635-autopilot-ci-poll-api-outage-hold-not-terminal-failed.md) H1 #6056: API outage = hold + backoff + redrive, not terminal). [TASK-631](tasks/archive/TASK-631-switchable-claude-billing-mode.md) A2 #6052 (runtime_overrides store, GET/POST `/api/v1/billing-mode`, billing_mode_changed alert) → **PR#6057 merged 12:19Z**, post-merge REQUEST-CHANGES → fix #6058 (queued subscription row re-resolves through a later api_key override; own review + repro agree; closed by hand, reopened) → **PR#6065 14:21Z** · A3 #6053 → **PR#6061 13:38Z** · A4 #6064 (gateway honours `set_by`, `pilot status` sends the token) → **PR#6066 14:47Z** — named billing-mode because the console's `/api/v1/billing/...` is Paddle. H1 #6056 → PR#6059 13:07Z + fix #6060 → PR#6062. **v2.312.0 auto-cut by the release pipeline 14:47Z at `9a3c7379b`, box hot-upgraded 15:11Z.** B1 usage-limit fallback (auto-switch to api_key until the reset, revert by the A2 expiry) #6069 → **PR#6070 merged 17:45Z** (`e41ca4097`, unreleased; own review APPROVE-WITH-NOTES). Redeploy-done note to the infra contractor posted 12:27Z. ui#299 false-done (SDK title search `GH-299` matched "$299" in PR#163) → refiled ui#302, [studio-sdk#156](https://github.com/qf-studio/studio-sdk/issues/156) → sdk PR#157 merged, pin bump pending. Fleet: the infra contractor re-baked the golden AMI on **2.311.0** (11-04 10:56 CET) and set `BillingEnabled` on; **console-api redeployed 11:28Z** (prod-0.1.60, task def 83): webhook rejects unsigned POST (400) ✓, `/billing/config` live check needs a signed-in session → [TASK-497](tasks/archive/PILOT-CLOUD-TASKS-MOVED.md) next = live checkout smoke + canary tenant (TASK-495 exit). False fix issues closed by hand: #6031, #6041 (go-proxy flake). Memory `declined-run-repicked-and-evidence-fail-files-false-fix-issue`.
- **11-02→11-03: WAVE 2 (RESEARCH → TICKETS) PLANNED, DISPATCHED AND CODE-COMPLETE IN 24 H; PADDLE SSM WRITTEN; TASK-630 FILED; v2.309.0 RELEASED.** [TASK-585](tasks/archive/PILOT-CLOUD-TASKS-MOVED.md): seven legs (P2 drafts + Go shippable check · P3 reject → SQLite learning + prompt injection · C5 draft store + approve → `pilot` issue · C4 reject write-through · C10 research cap 50 · C11 chat `action` relay (missed by the plan, found by the PR#291 pre-PR review) · U10 Create tickets + draft review). Console live at prod-0.1.60 = main 11-02 20:58Z; UI deployed 11-03 10:48Z after PR#293. Cost of two legs filed without `no-decompose`: three hand-filed revisions (console#474, ui#296/#297) plus a 0039 migration collision (console#465) and a GitHub stuck merge ref on PR#293 (close/reopen fixed it; autopilot had timed out → hand merge). Six memories written (parallel migrations · epic children on shared files · fix issues never close + Blocked-by deadlock · stuck merge ref + CI-timeout terminal · Slack approval cards · reviewer loops on PR-body defects). [TASK-497](tasks/archive/PILOT-CLOUD-TASKS-MOVED.md): three `BILLING_PADDLE_*` SecureStrings in SSM 11-02 12:31Z, the infra contractor pinged 13:33 + nudged 11-03 09:37 CET, flip pending. [TASK-630](tasks/archive/TASK-630-monitor-register-epic-subissues-project.md) → pilot#6014 → PR#6015 merged ("(no project)" grid rows). Docs drift sweep e6a85128d (TASK-583/546/584/466, roadmap rows, saas banners). v2.309.0 released 11:37Z, box on it by 11:52Z; the infra contractor asked 11:54 CET (ts `1793708051.345689`) for the AMI bake → fresh tenant → exit run. [TASK-631](tasks/archive/TASK-631-switchable-claude-billing-mode.md) A1 PR#6017 failed CI on one stale test key; the size guard declined the fix issue → hand-filed pilot#6019 → **PR#6017 merged 12:14Z**; post-merge minors → [TASK-633](tasks/archive/TASK-633-billing-mode-post-merge-fast-follow.md) F1 #6021 / F2 #6022. **Duplicate run found and killed:** autopilot's hold redrive stripped `pilot-needs-human` from #6016 when #6019's commit landed, the poller re-picked it 19 s later and a fresh worktree re-implemented the merged work → killed 12:37Z (`status=infra`) → [TASK-632](tasks/archive/TASK-632-restart-repick-failed-with-open-pr.md) → pilot#6020 (admission refuses an issue whose pilot branch has an open PR). Three memories (hold-redrive re-pick · running rows have no cancel, kill the Claude group not the gate · hand-filed autopilot-fix shape). **14:16Z: `post_merge_review.file_minors` flipped ON on the box (trial)** — the PR#6017 log showed the pre-PR shadow review found 8 of the 9 post-merge minors on the same lines and fixed none: the fix round needs enforce *and* a `[blocking]` tag, and the reviewer tags unmet issue promises `[minor]`; minors had no automatic path. Next APPROVE-WITH-NOTES post-merge review files one `review-minor` issue (cap 1/project/day, auto-dispatched). Severity calibration (issue requirement not met ⇒ blocking) is the open lever before the enforce flip ([TASK-620](tasks/archive/TASK-620-pre-pr-reviewer-replaces-self-review-and-judge.md)). **Billing mode (TASK-631/633, from scrappydog #5955 triage):** A1 pilot#6016 → PR#6017 merged 12:14Z in 54 min; post-merge nine minors → nav-research confirmed 8 + found 2 (retry ctx from `context.Background()` drops the credential; bootstrap has none) → F1 #6021/PR#6024, F2 #6022/PR#6025, F3 #6026/PR#6027 all merged same day, all in **v2.310.0**. Release audit found the regression my own spec introduced: unset `billing.mode` = subscription = inherited key stripped → every hosted tenant (env key, no OAuth) breaks on upgrade; none exposed (2.282.0/2.277.4) → **F4 #6032 P1** (unset = passthrough) + fleet hold. New SOP `sops/development/dispatch-task-legs-to-pilot.md` replaces the nav-pilot whole-doc flow (one `--label`: `no-decompose` first, `pilot` second). Pitfalls mem-277/280/281. **16:22Z: GH-6031 closed not-planned** — the first `review-minor` chain (#6026 → PR#6027 → #6028 → PR#6030) ended in a false fix issue: the runner's evidence paste showed `FAIL … 585s` from a loaded `-race` run (the `--- FAIL:` line trimmed away), CI was green, the reviewer blocked by contract, Pilot reproduced `ok 552s` on main and `DECLINED:` with a full reason, and the dispatcher re-picked the decline, hit the cap of 2 and posted the generic stall comment; the reason lived only in `daemon.log`. [TASK-634](tasks/archive/TASK-634-declined-run-repick-and-evidence-fail-false-fix-issue.md) A1 (decline stalls on the first run, comment quotes the reason) · B1 (evidence FAIL with green CI → minor) · C1 (trim keeps failure lines, runner logs failing test names); memory `declined-run-repicked-and-evidence-fail-files-false-fix-issue`.
- **11-02: v2.308.0 RELEASED, 18 TASK DOCS ARCHIVED (39 → 21), MAIN PROTECTED, L8 MINORS SINK SHIPPED.** TASK-628 closed: PR#6003 Navigator review APPROVE-w-notes (Opus pre-PR + post-merge had found 3 of 4 notes; the human pass added only test/mutation execution and one caller hop) → fast-follow [#6005](https://github.com/qf-studio/pilot/issues/6005) → PR#6006 merged in 23 min. TASK-620 L8: minor defects had no sink (only REQUEST-CHANGES files an issue) → [#6007](https://github.com/qf-studio/pilot/issues/6007) → PR#6008 merged 11-01 20:11Z: post-merge APPROVE-WITH-NOTES files one batched Navigator-template issue for filtered minors, `file_minors` default off, cap 1/project/day, label review-minor — **box opt-in pending**. Archive sweep (triage by navigator-research + GitHub state): 627/628 + 11 finished (502, 509, 582, 590, 591, 600, 603–606, 623) + 7 stalled (404 stale duplicate deleted; 489/490/491 shipped or obsolete; 492 step 4 → TASK-629 D; 393 plan stays in `system/throughput-roadmap.md`; 496 residue → TASK-584 § Carried). Repo settings: branch protection on main (test + lint required, no force-push, admins not enforced) → broke the release workflow's version-sync `gh pr merge --auto` → repo `allow_auto_merge` enabled; PR#6009 hand-merged 11:42Z. v2.308.0 cut 11:26Z, box hot-upgraded by 11:29Z. TASK-629: M1 PR#6004 + M2 site#28 merged 11-01 evening; 301 live by 12:11 CET, `Location` carries `:443` (deviation, unreported). Memories: `navigator-pr-review-executes-reviewer-not-verified-list-not-a-reread` · `gate-exit-2-no-rule-to-make-target-was-a-claude-fixable-failure` · `hasmakefiletarget-is-the-make-target-probe-never-make-n-or-q`. Open: file_minors opt-in · TASK-620 enforce read 11-05 / 20 runs (~13 so far) · console tag ruleset · board `RATE limit-hits=181` + stale autopilot row 577/GH-531.
- **11-01: SLACK CLICK LATENCY CLOSED, SDK + PILOT SHIPPED SAME DAY, GATE GAP FOUND ([TASK-627](tasks/archive/TASK-627-pr5990-approval-to-merge-latency-research.md) → [TASK-628](tasks/archive/TASK-628-quality-gate-absent-make-target-fallback.md)).** PR#5990's "≈2 h approval→merge" was 2m00s of daemon time after the click; the 2h16m sat before the click reached the daemon, founder cannot recall an earlier click, the Slack card shows the post time not the click → undecidable. Found on the way: the SDK Socket Mode client never handled Slack's `disconnect` (no `envelope_id` → dead branch, 4 blind ~11 s windows/day) and no click time was logged. S1 sdk#152 → PR#153 (founder approved over a pre-PR RC: the gate retry had rewritten the SDK Makefile) → post-merge RC auto-filed sdk#154 → PR#155 restored it → **studio-sdk v0.38.5 by hand** (`pilot release` from the SDK dir resolves the pilot repo — use `git tag` + `gh release create`). P1 pilot#5999 → PR#6000 merged 16:38Z → **v2.307.0 by hand** ("no Mondays"). Root cause of the Makefile damage = global `make test-changed` gate on a repo without the target → box override for studio-sdk + restart 16:01Z, product fix [TASK-628](tasks/archive/TASK-628-quality-gate-absent-make-target-fallback.md) → **#6002 dispatched** (fallback to the gate's default target / native command; "No rule to make target" = runner failure, no Claude retry). TASK-620 sample 10/20 two-pass runs, agreement 10/10.
- **10-27→10-30: REVIEWER PROGRAM — SEVEN CALIBRATION RUNS, PRE-PR REVIEW IN SHADOW, TWO PASSES MEET THE BAR.** 10-27 reviewer knob ON; scrappydog trio shipped (TASK-607/608/609). 10-28: TASK-610–617 (budget, worktree default, memories+checkout+confinement, severity contract, flake, adoption binding) and the box gates 22 → 3–5 min (TASK-616: `-short` + `-trimpath`, then `make test-changed`; its scope never applied until G3 #5952 fixed a `go list` last-line parse on 10-29). 10-29: Opus for the reviewer; runs 1–3 (recall 32–39 %); TASK-618 tolerant parse / TASK-619 caller tracing; founder "why review after CI at all?" → [TASK-620](tasks/archive/TASK-620-pre-pr-reviewer-replaces-self-review-and-judge.md): **pre-PR review in shadow mode live 15:08Z** (L1), L2 section+ledger+label, L3 fix round, L5 autopilot RC hold, L7 reason ordering — all on the box by 20:36Z (v2.299.0 train, then v2.300.0/v2.301.0 by hand). First side-by-side: pre-PR and post-merge agree on 3 of 3 PRs; one blocking miss (PR#5966, expired git ctx) caught post-merge only. [TASK-621](tasks/archive/TASK-621-evidence-gate-live-smoke-hold-on-mutation-bullets.md) false live-smoke hold on mutation bullets fixed. 10-30: run 4 44.2 % → [TASK-622](tasks/archive/TASK-622-reviewer-adjacent-code-tracing-and-met-failure-case.md) adjacent-code rule → run 5 43.3 % (flat: prompt rules move *which* defects, not how many) → [TASK-623](tasks/archive/TASK-623-reviewer-two-pass-hunk-and-adjacent-union.md) **two passes** → run 6 **51.0 %** → P2 mechanics fix → run 7 **51.0 % stable, 0 pass failures**; **box on `passes: 2` for both reviewers since 16:21Z (v2.304.0)**; calibration track closed (bench report §"Decision inputs after seven runs"). Founder: keep shadow until 20 two-pass runs or 5 working days (≈ 11-03). Box lint pinned to CI's golangci-lint v2.8.0. Lessons in the 10-29 marker: dispatch probes (receiver form, anchored `absent`), no shell operators in evidence commands, stuck check-run recurrence (job rerun), docs pushes need a foreground `git push` for the fast path. **10-31: the four daemon defects traced, dispatched and ALL MERGED same day as [TASK-624](tasks/archive/TASK-624-daemon-defects-stuck-checkrun-restart-repick-hold-binding-body-cut.md) #5983–#5986 → PR#5987–#5990; review notes → [TASK-625](tasks/archive/TASK-625-task624-review-notes-startup-label-strands-crash-orphans.md) #5991 (one D2 regression: startup label guard strands crash orphans) → PR#5993; v2.305.0 by hand 21:08Z, box 21:13Z; then reviewer residue [TASK-626](tasks/archive/TASK-626-reviewer-residue-union-tolerance-empty-claim-marker-paren-exact-lookup-nv-count.md) → #5996** (stuck check-run = `mapCheckStatus` ignores `conclusion` under `in_progress`; restart re-pick = boot reconcile has no open-PR heal + `StartupRecover` strips the label blind; hold binding = `is:pr #N` search, mention-only; body cut = claim text left in `Location`, 200-byte literal cut). Open founder items: `executor.timeout.complex` 60→90m · branch/stash purge · TASK-596 P1 · the infra contractor PR#577 + infra#23 · PR#5950's two reviewer notes · release notices since v2.298.0 · nine verified NEW-VALIDs in the bench report.
**Caveat CLEARED 2026-08-26 (was wrong since at least v2.149.4):** the long-standing claim that `gateway.Config.LinearWebhookPublicKey` has no YAML decode is **false** — nav-research verified it is fully wired: `internal/adapters/linear/types.go:20` (`yaml:"webhook_public_key"`) → `internal/pilot/linear_key.go` (PEM/PKIX/Ed25519 parse) → `internal/pilot/pilot.go:492` → `internal/gateway/server.go:126`, with the disabled-path logged at `pilot.go:495`. Ed25519 verification works when the key is configured. The real incident of this shape was **`gateway.Config.Auth` (GH-4784)** — validated + defaulted but both production constructors called the auth-less `NewServer` (memory `unwired-config-field-validated-but-dead`). This entry sat stale for months and was repeated as fact; do not reinstate it without re-grepping.

**Earlier (v2.179.0–v2.187.1, June 9–16 2026):** `pilot project add` gh wizard (TASK-282) · board-GraphQL partial-data tolerance (`ExecuteGraphQLTolerant`) · TASK-322 security audit CLOSED · decomposition-integrity waves 1+2 · hot-upgrade self-verify on boot · executor SHA-harvest fix · `safeGo` panic-recovery sweep · board-orphan defense-in-depth · ancestor-tag release dedup. Detail in `git log` + `.agent/tasks/archive/`.

### Autopilot Environments (v1.59.0+)

The `--env` flag selects a deployment pipeline:

| Flag | CI Wait | Approval | Post-Merge | Use Case |
|------|---------|----------|------------|----------|
| `dev` | Skip | No | none | Fast iteration, trust the bot |
| `stage` | Yes | No | none | CI must pass, then auto-merge |
| `prod` | Yes | Yes | tag | CI + human approval required |

```bash
pilot start --env=stage --telegram --github  # Balanced (recommended)
```

---

## 🚀 Pilot Cloud SaaS Program (TASK-405) — ACTIVE

Building the hosted Pilot SaaS using this daemon to build it (Pilot ships its own SaaS via `pilot`-labeled issues).

- **Plan of record + live status**: [`system/saas-roadmap.md`](system/saas-roadmap.md) (v9.9) — S0 ✅ · S1 ✅ · S2 ✅ (exit met 07-27) · H1–H12 ✅ · R-track ✅ · S6-lite ✅ · **S3 BUILT** (exit gated on founder staging inputs → operator deploy per infra PR#25) · **S4 board: waves 1+2 merged** (C1/C2/C7/C3/C4 + kanban UI) · **wave 3 + UI wave COMPLETE 08-05** (C5 · C6 · C8+fixes · C9 · ui#44/45 · TASK-448 metrics+PR#4739/4741 fixes) · **wave 4 in flight 08-06** (C15 PR#108 ✅ · pilot#4748 C14-pilot + #4749 events endpoint queued · C14-console + timeline legs gated on those merging · close verb dropped as already-built)
- **Positioning + roadmap of record (2026-10-21/22)**: [`system/project/project_pilot_cloud_positioning.md`](tasks/archive/PILOT-CLOUD-TASKS-MOVED.md) (decisions §1–11) · [`system/project/project_pilot_cloud_roadmap_tickets.md`](tasks/archive/PILOT-CLOUD-TASKS-MOVED.md) (71 tickets per repo, filed status) · [`tasks/TASK-584-pilot-cloud-execution-roadmap.md`](tasks/archive/PILOT-CLOUD-TASKS-MOVED.md) (phases A–H, triggers, owners) · wave docs [TASK-582](tasks/archive/PILOT-CLOUD-TASKS-MOVED.md) (site) · [TASK-583](tasks/archive/PILOT-CLOUD-TASKS-MOVED.md) (design + proof)
- **Program doc**: [`tasks/TASK-405-pilot-saas-platform.md`](tasks/archive/PILOT-CLOUD-TASKS-MOVED.md)
- **Design**: [`system/saas-architecture.md`](system/saas-architecture.md) · [`saas-kanban-sync-design.md`](system/saas-kanban-sync-design.md) · [`saas-fleet-design.md`](system/saas-fleet-design.md) · [`saas-asset-research.md`](system/saas-asset-research.md)
- **New repos** (created 2026-07-14, in `~/.pilot/config.yaml`): `qf-studio/pilot-console` (Go control plane) · `pilot-console-ui` (Vue3/Vite/Bun SPA) · ~~`pilot-cloud-infra` (Go CDK)~~ **archived 2026-09-23** (estate deleted; fleet infra = the infra contractor's `aws-infrastructure-pilot`) — each has its own `CLAUDE.md`
- **Latest handoff marker**: `.agent/.context-markers/2026-11-08_eve-v2.315.2-live-task649-gitgraph-dispatched-hook-fix-6218-6172-trimmed.md` (local, untracked; previous: `2026-11-07_pm-v2.315.1-task643-a1c1d1-shipped-l4-merged-b1-rearmed.md`, `2026-11-06_am-task508-done-l11-shipped-enforce-day1-jira-off.md`, `2026-11-05_v2.313.1-billing-fallback-enabled-prepr-enforce-live-6098-flake.md`)
- **Systemic**: TASK-407 atomic dispatch-admission claim — **proven + archived 2026-07-30** ([`tasks/archive/`](tasks/archive/TASK-407-dispatch-admission-claim.md); #4265 closed, `duplicate-pr` green since 07-24). TASK-406 shipped → archived.
- **Dispatch SOP**: [`sops/development/dispatch-task-legs-to-pilot.md`](sops/development/dispatch-task-legs-to-pilot.md) — ADOPTED 2026-11-03: legs are `### LEG` blocks filed by `scripts/nav-dispatch-legs.py` (path + probe pre-flight, `no-decompose` then `pilot`); the nav-pilot whole-doc flow is not used here
- **Ops SOP**: [`sops/operations/safe-daemon-restart.md`](sops/operations/safe-daemon-restart.md) — restart is the operator's action; never relaunch the `--dashboard` daemon from an assistant shell (no single-instance lock yet)
- **Quality SOP**: [`sops/quality/real-stack-verify-gates-ui-merges.md`](tasks/archive/PILOT-CLOUD-TASKS-MOVED.md) — ADOPTED 2026-07-30: UI-surface merges aren't DONE until operator-verified on the live local stack (daemon gates are fixture-only; 5 drift defects in one night prove it)
- **Incident**: [`system/incident-duplicate-cifix-2026-07-14.md`](system/incident-duplicate-cifix-2026-07-14.md) — the Hardening-track root cause

## Active Work

**Source of truth: GitHub Issues with `pilot` label**

```bash
gh issue list --label pilot --state open
gh issue list --label pilot-in-progress --state open
gh pr list --state open
```

### Backlog

Shipped items live in `git log` + `tasks/archive/` — this table holds **open work only**.
Do not append completed rows here.
_Pruned 11-09 after v2.316.0: TASK-649 (git graph per project) and TASK-643 (CI-fix chain) shipped and archived; TASK-620 archived, the reviewer row keeps TASK-612. Pruned 11-08: TASK-645, TASK-639, TASK-637, TASK-641 archived. Older prune notes: `git log -p .agent/DEVELOPMENT-README.md`._

| Priority | Topic | Why |
|----------|-------|-----|
| **P0** | **Founder box set-up through the infra repository — host script run for the agent user, GitHub App credentials** ([TASK-657](tasks/TASK-657-founder-box-setup-through-infra-repo.md)) | ⏸ **PARKED 12-22 08:20Z (founder decision 12-21).** The box runs with `run_as_user` for each project since 11-26. Left for a later start: the review of the infra owner, the box image (the wheel group and the sudo line, `bun` and `pnpm`, Chromium), an SOP for the agent user, and the daemon user in the `docker` group. The GitHub App steps wait for the Pilot Cloud plan. Before: 📅 **12-08: brought to the founder; no decision yet (date or park).** ⏸ **12-04: no work until the founder names a date.** ✅ **11-24 22:10Z: the agent isolation works end to end on the founder box.** One ticket ([#6698](https://github.com/qf-studio/pilot/issues/6698), PR#6699, v2.327.1) ran with `run_as_user` set: workspace, agent session, commit and the three quality gates as the agent user, then the hand-over, the push and the pull request by the daemon, in 9 minutes 28 seconds; PR#6699 merged 22:26Z after green CI. On the way: the host set-up through five workflow runs of the infra repository, one Pilot defect found and fixed (a fixed helper file name in the shared temporary directory, PR#6696, release v2.327.1 cut by a tag push). The option is OFF; a GitHub App is not a condition for it (correction of 11-25, see the task document). Open: the review by the infrastructure owner, the box image, small follow-ups. |
| **P1** | **Plane integration works with a current Plane server — text priority on the SDK path, no lost tickets, webhook label match** ([TASK-658](tasks/archive/TASK-658-plane-integration-works-with-current-plane.md)) | ✅ **COMPLETE 12-22 08:20Z, archived: the tickets are released in v2.336.0. Two rows stay in the Plane roadmap (`system/plane-integration-roadmap.md`): the webhook must not start a processed work item again (design first), and one run against a live Plane server.** |
| **P1** | **Quality gates as the agent user — tools from the daemon user's home and tests that need Docker** ([TASK-671](tasks/TASK-671-gate-tools-for-the-agent-user.md)) | ✅ **12-12 19:23Z: released in v2.337.0; the open items stay.** Before: ✅ **12-08 17:22Z: a gate that cannot reach Docker is "cannot run" (#6944 → PR#6957), reviewed; release of 12-09.** Before: 🚀 **12-08: founder decision: the box gate runs no container tests, CI runs them; dispatched [#6944](https://github.com/qf-studio/pilot/issues/6944) (a missing Docker socket is "cannot run", no retry).** Before: ✅ **12-07: the clear stop is released in v2.334.0; the daemon's follow-up (PR#6932) is released in v2.335.0.** ✅ **12-07: the clear stop merged (#6924 → PR#6925) and is reviewed; not in a release yet.** 📅 **Check date 12-08.** 🚧 **12-04: planned, no ticket yet.** Two projects could not pass their gates as the agent user on 12-01 (`bun` in the home of the daemon user; the Docker socket). First step: a table of the gate tools of each project of the box and a design choice for containers. 12-04 15:56Z: corrected — `bun` and `pnpm` are system-wide on the box since 12-01 and the agent user runs them; the open limit is container tests (auth-service proven). The eight kept workspaces are removed. The ticket for a clear stop when a gate cannot run is dispatched 15:57Z → [pilot#6924](https://github.com/qf-studio/pilot/issues/6924). |
| **P1** | **Parallel runs — two tickets of one project run at the same time, behind a config value that defaults to one** ([TASK-664](tasks/archive/TASK-664-parallel-runs-per-project.md)) | ✅ **COMPLETE 12-16 18:45Z, archived: the week with the limit 3 is at the baseline (the pilot project 57 of 57 runs completed, 0 conflicting pull requests, no stale sweep line, CPU mean below 1 of 4 cores after the first day, memory 12 GB of 15 available); the 90th percentile of the queue wait has no reading.** Before: ✅ **12-12 19:23Z: released in v2.337.0; open: the first-day read of the box.** Before: ✅ **12-08 18:08Z: each code step is merged; the default of 3 (#6958 → PR#6964) goes into the release of 12-09; open: the first-day read on the box.** Before: 🚀 **12-08 17:30Z: the maximum 3 is released in v2.336.0 (#6941); the box config has 3 since 16:34Z (active after the next daemon start); the default of 3 is [#6958](https://github.com/qf-studio/pilot/issues/6958) (it replaces #6942, see TASK-674).** Before: 🚀 **12-08: the window closed with a pass (0 conflicts, 0 failed runs of the project); founder decision: parallel is the default, limit 3; dispatched [#6941](https://github.com/qf-studio/pilot/issues/6941) (maximum 3) and [#6942](https://github.com/qf-studio/pilot/issues/6942) (default 3).** Before: 🚀 **12-01 12:05Z: the window runs (to 12-08 09:38Z); the first two runs side by side completed; the push gate change (#6855 → PR#6857) and the test order fix (#6854 → PR#6858) are merged and reviewed; no ticket is open; nothing waits for the founder.** Before: **12-01 11:26Z: the window is proven on the box (the daemon line with `max_concurrent_runs=2` at 09:40Z). The first push gate ticket was held before a pull request (it also changed an executor test); two fresh tickets replace it: [#6855](https://github.com/qf-studio/pilot/issues/6855) (the gate timeout) and [#6854](https://github.com/qf-studio/pilot/issues/6854) (a test with a start order that is not fixed).** Before: **12-01 09:39Z: the one-week window runs on the box — the pilot project has the run limit 2 since 09:38Z (the founder's word); it ends 12-08 09:38Z. The push gate ticket [#6852](https://github.com/qf-studio/pilot/issues/6852) (a 25-minute package timeout) is dispatched.** Before: **12-01 09:09Z: release v2.331.0 holds the code and runs on the box; no project has the run limit 2; the one-week window on the box waits for the founder's word.** Before: **12-01 08:31Z: each code ticket is merged and reviewed (14 pull requests); release v2.331.0 is in work (the tag push runs its local gate); then the one-week window on the box, which needs the founder's word.** Before: **12-01 01:55Z: stop, pause and drain with two runs (tests only) merged (#6843 → PR#6848), reviewed.** Before: **11-30 00:39Z: the branch rule of the collision function merged (#6839 → PR#6844), reviewed.** Before: **11-30 23:53Z: dispatched #6843.** Before: **11-30 23:47Z: the worker pool merged (#6835 → PR#6840), reviewed.** Before: **11-30 23:11Z: dispatched #6839.** Before: **11-30 23:08Z: the gauge pilot_project_inflight_runs merged (#6830 → PR#6837), reviewed.** Before: **11-30 22:00Z: dispatched #6835.** Before: **11-30 21:57Z: the function that says whether two tickets can run together (no caller yet) merged (#6825 → PR#6833), reviewed.** Before: **11-30 21:28Z: the run limit reaches the worker (nothing reads it yet) merged (#6824 → PR#6831), reviewed.** Before: **11-30 21:03Z: dispatched #6830.** Before: **11-30 20:54Z: the claim of a queued row merged (#6823 → PR#6827), reviewed.** Before: **11-30 19:25Z: dispatched #6824, #6825.** Before: **11-30 19:22Z: dispatched #6823.** Before: **11-30 19:18Z: the run of one ticket in its own method (a pure move) merged (#6816 → PR#6820), reviewed.** Before: **11-30 18:34Z: the cleanup of stale worktrees merged (#6811 → PR#6819), reviewed.** Before: **11-30 18:03Z: the agent workspace takes the creation lock merged (#6810 → PR#6817), reviewed.** Before: **11-30 17:31Z: dispatched #6816.** Before: **11-30 17:27Z: the running set of the project worker merged (#6807 → PR#6814), reviewed.** Before: **11-30 16:20Z: the config value max_concurrent_runs (no reader yet) merged (#6806 → PR#6809), reviewed.** Before: **11-30 16:16Z: dispatched #6810, #6811.** Before: **11-30 16:13Z: one creation lock for each repository merged (#6804 → PR#6808), reviewed.** Before: **11-30 15:42Z: dispatched #6806, #6807.** Before: **11-30 15:37Z: the first ticket is dispatched** ([#6804](https://github.com/qf-studio/pilot/issues/6804): one creation lock for each repository). Ten steps in four phases; the last is a one-week window on the box, which needs the founder's word. |
| **P1** | **A fix ticket keeps its pull request through the queue — and a push that fails the same way three times stops** ([TASK-674](tasks/archive/TASK-674-fix-tickets-keep-their-pull-request-through-the-queue.md)) | ✅ **COMPLETE 12-22 08:20Z, archived: the founder accepts the test evidence (12-21). The proof on the box stays open by observation: a new fix run for a CI failure did not occur up to 12-13.** |
| **P2** | **Docs read API for the console Docs page — a title on each entry of the docs tree, and a text search over the documents** ([TASK-675](tasks/TASK-675-docs-tree-title-and-docs-search.md)) | ✅ **12-12 19:23Z: released in v2.337.0; open: the box read and the console side.** Before: ✅ **12-09 00:00Z: both tickets are merged and reviewed, no defect (PR 6976 for the title, PR 6977 for the search). Open: the release of 12-09 and the console side (the proxy allow-list entry `docs/search`).** Before: 🚀 **12-08 23:04Z: two tickets dispatched ([#6972](https://github.com/qf-studio/pilot/issues/6972), [#6973](https://github.com/qf-studio/pilot/issues/6973), one after the other).** A request of the console session for its new Docs page: the field `title` on each entry of `GET /api/v1/docs/tree`, and a new read-only route `GET /api/v1/docs/search`. The research found both sound and neither present. |
| **P2** | **The size floor gate leaves out test files of other languages — spec files, test files and the directory `__tests__` count as tests** ([TASK-676](tasks/TASK-676-size-floor-leaves-out-test-files-of-other-languages.md)) | ✅ **12-12 19:23Z: released in v2.337.0; open: the box proof.** Before: ✅ **12-09 00:37Z: the ticket is merged and reviewed, no defect (PR 6978). Open: the release of 12-09 and the proof on the box.** Before: 🚀 **12-08 23:12Z: one ticket dispatched ([#6975](https://github.com/qf-studio/pilot/issues/6975)), founder go of 12-08.** Found through console pull requests that waited in `awaiting_approval`: 610 added lines, 394 of them in spec files. The threshold stays 500. |
| **P2** | **The limit of the size floor gate comes from config — a key with the default 500, and the value 1000 on the founder box** ([TASK-677](tasks/archive/TASK-677-size-floor-threshold-from-config.md)) | ✅ **COMPLETE 12-22 08:20Z, archived: the box proof is done on 12-10.** |
| **P2** | **A held ticket that a person finishes is shown as done — the `needs_human` row becomes `completed` when the pull request of its branch merges** ([TASK-678](tasks/archive/TASK-678-held-row-completes-when-its-branch-merges.md)) | ✅ **COMPLETE 12-22 08:20Z, archived: the founder accepts the test evidence (12-21). The proof on the box stays open by observation: the case did not occur up to 12-13.** |
| **P1** | **The merge gate checks the CI of the commit that it merges — a push after the CI pass sends the pull request back to the wait for CI** ([TASK-679](tasks/archive/TASK-679-merge-gate-checks-ci-of-the-current-head.md)) | ✅ **COMPLETE 12-22 08:20Z, archived: the founder accepts the test evidence (12-21). The proof on the box stays open by observation: the case did not occur up to 12-13.** |
| **P2** | **MCP server for Pilot — an agent on the operator's machine connects to a running daemon and reads its state through MCP tools; the roadmap to control tools** ([TASK-680](tasks/archive/TASK-680-mcp-server-for-pilot.md)) | ✅ **COMPLETE 12-22 08:20Z, archived: the laptop of the founder reaches the box through the MCP entry since 12-15.** |
| **P2** | **MCP control tools — an operator's agent pauses admission, starts the upgrade, retries a ticket and decides an approval, with a separate control token and an audit line** ([TASK-683](tasks/TASK-683-mcp-control-tools.md)) | ✅ **12-15 19:20Z: the token change on the founder box is done and proved (three tokens, one restart on v2.343.1); the laptop has the entries `pilot` (read) and `pilot-control`.** Before: ✅ **12-15 14:10Z: released in v2.343.0, the box runs it; the control routes are off until the token change of the founder box, which is next.** Before: ✅ **12-15 12:02Z: each review follow-up is merged (#7072, #7078, #7082). Open: the release, the token change on the founder box, the box proof.** Before: 🔎 **12-14 23:09Z: reviews of the control route base and of the `pilot mcp` control tools: 4 important points; one follow-up ticket dispatched ([#7082](https://github.com/qf-studio/pilot/issues/7082)), after #7078. The retry repair (#7072) was held on two small points; repaired on its branch by the session.** Before: 🔎 **12-14 21:37Z: session review of the approval decision pull request: 2 important points (a reject reason of an agent went into later prompts as reviewer feedback); one follow-up ticket dispatched ([#7078](https://github.com/qf-studio/pilot/issues/7078)), after #7072.** Before: 🔎 **12-14 20:59Z: session review of the retry pull request: 8 important points; one follow-up ticket dispatched ([#7072](https://github.com/qf-studio/pilot/issues/7072)). The token change on the box waits for it.** Before: ✅ **12-14 19:50Z: each of the six code tickets is merged (PR 7056, 7057, 7058, 7063, 7064, 7065). Open: a release, the token change on the box, the box proof.** Before: 🚀 **12-14 17:22Z: #7052, #7053 and #7054 are merged; dispatched one after the other: the upgrade start ([#7059](https://github.com/qf-studio/pilot/issues/7059)), the approval decision ([#7060](https://github.com/qf-studio/pilot/issues/7060)), the ticket retry ([#7061](https://github.com/qf-studio/pilot/issues/7061)).** Before: 🚀 **12-14 15:06Z: three tickets dispatched, one after the other: [#7052](https://github.com/qf-studio/pilot/issues/7052), [#7053](https://github.com/qf-studio/pilot/issues/7053), [#7054](https://github.com/qf-studio/pilot/issues/7054). Held: the upgrade start, the approval decision and the retry, until #7054 merges.** Before: 📝 **12-14 14:52Z: the founder gave the four design answers; the six leg texts are written. Not dispatched: the go for the dispatch and the go for the token change on the box are open.** Before: 📝 **12-13 13:40Z: the plan and three leg texts are written (the control token and route base, the admission pause, the control tools of `pilot mcp`). Not dispatched: four design answers of the founder are open.** |
| **P1** | **A write token for the daemon API — the routes that change state need their own token, so the read token cannot approve, change the billing mode or write a learning** ([TASK-686](tasks/archive/TASK-686-write-token-for-the-daemon-api.md)) | ✅ **COMPLETE 12-22 08:20Z, archived: released in v2.343.0; the write token is on the founder box and the answer 403 `write_token_required` is proved (12-15). The console part is console #630.** |
| **P2** | **The memory graph read test shows the real read error — a failed read as the agent user names its cause** ([TASK-692](tasks/archive/TASK-692-memory-graph-read-test-shows-the-real-error.md)) | ✅ **COMPLETE 12-22 08:20Z, archived: founder decision 12-21: no repair of the test rig for macOS. Known limit: `TestMemoryGraphBudgetCountsOnlyFailedReads` can fail at random on macOS (`exit status 4: not a regular file`, about 1 run of 10), also in the pre-push gate; push again. The product on Linux is not affected.** |
| **P1** | **A bootstrap run ends clean and has its own task id — no tripwire warning on each run, and two runs of one day are two entries** ([TASK-693](tasks/archive/TASK-693-bootstrap-run-clean-finish-and-own-task-id.md)) | ✅ **COMPLETE 12-22 16:14Z, archived: both tickets are released in v2.346.0 and the box proof passed on 12-22 (two hand runs, two task ids, no tripwire line).** |
| **P2** | **Claude 5.6 in the price table and as the default — a run on Sonnet 5.6 or Opus 5.6 has the right cost estimate, and the code default is Sonnet 5.6** ([TASK-694](tasks/archive/TASK-694-claude-5-6-price-rows-and-default-model.md)) | ✅ **COMPLETE 12-22 19:12Z, archived: #7179 is released in v2.346.0 and the cost read is done (the box, through MCP). Sonnet 5.6: the estimate equals the reported cost in two bootstrap runs. Opus 5.6: the estimate follows the list price; the reported cost is exactly half of it in 8 of 9 rows after 16:00Z (the ninth, GH-7189: 3.50 estimated, 1.98 reported), because the CLI on the box prices the model wrongly. Read the estimate for Opus 5.6. The earlier note in this doc that the cache write tokens explain the gap is wrong.** |
| **P1** | **A person can restart a stalled ticket — the trigger label starts the re-arm check, a parked ticket is not counted toward the stop, and the stop leaves true labels** ([TASK-695](tasks/archive/TASK-695-a-person-can-restart-a-stalled-ticket.md)) | ✅ **COMPLETE, archived 12-24 21:15Z: the button is proved on the canary; a second decline is blocked again after about 5 minutes.** Before: ✅ **12-24 20:47Z: the button is proved on the canary (test ticket 68). Open: no block label in 5 minutes after the restarted run; one repeat is approved.** Before: ✅ **12-23 07:18Z: all four tickets are merged (#7188, #7189, #7190, #7200 by [PR 7205](https://github.com/qf-studio/pilot/pull/7205)) and released in v2.347.0 (12-23 07:11Z, with the founder's word); the founder box runs it since 07:17Z. Open: the console session proves its button on a stalled ticket of the canary. KNOWN LIMITS (founder decisions 12-22 and 12-23, no ticket): (1) a GitHub token that can comment and cannot add labels makes Pilot repeat the escalation comment on a stalled ticket; (2) a stalled ticket with an old retry label and no `pilot-blocked` can be counted by the sweep and the poller at the same time, so the comment can come early or two times; (3) a parked ticket that is not stalled reacts up to 16 minutes or more after its reason ends; (4) the trigger label does not restart a ticket that stopped at the repick, stall or infra cap; (5) the check reads the first 100 events of an issue; (6) the stop comment does not restart a ticket that the model refused; (7) the cleaner still removes `pilot-blocked` from a stalled ticket in three rare cases (the same issue number in a different repository, one failed store read, a newer declined row).** |
| **P1** | **A chat turn answers from the newest main — the engine fetches and fast-forwards the project clone before the turn** ([TASK-697](tasks/archive/TASK-697-chat-answers-from-the-newest-main.md)) | ✅ **COMPLETE, archived 12-25 09:00Z: #7222 is merged (PR 7225) and waits for the next release.** Before: 🚧 **12-24 21:15Z: the proof on the canary passed: a chat turn quoted code 20 seconds after its merge. Open: [#7222](https://github.com/qf-studio/pilot/issues/7222).** Before: 🚧 **12-24 20:47Z: released in v2.347.1; #7216 is closed and [#7222](https://github.com/qf-studio/pilot/issues/7222) replaces it (a slow merge gets 30 minutes, the upgrade waits). Open: the proof on the canary.** Before: 🚧 **12-24 10:07Z: #7210 and the repair #7213 are merged (PR 7212, PR 7215); a second repair is dispatched as [#7216](https://github.com/qf-studio/pilot/issues/7216) (a slow merge is never stopped halfway). Open: the release and the proof on the canary.** Before: 🚧 **12-24 09:06Z: #7210 is merged ([PR 7212](https://github.com/qf-studio/pilot/pull/7212)); the session review found seven faults of the update (the merge is killed at 15 seconds, hooks run, a shared FETCH_HEAD, the configured base branch is ignored, a held lock, a slow fetch never ends, the GitHub token goes to each host). Founder decision (12-24, option A): one repair ticket, dispatched as [pilot#7213](https://github.com/qf-studio/pilot/issues/7213) (`pilot` + `no-decompose`, draft hold). It must merge BEFORE the scheduled release of this repository (each day 16:00 Berlin = 15:00Z). KNOWN LIMITS (no ticket): the files can change while a second chat reads them; the update stops when a team commits its own `.agent` folder over the copies of Pilot.** |
| **P3** | **A ticket stops asking for a person as soon as its merge conflict is resolved** ([TASK-706](tasks/TASK-706-hold-labels-leave-after-a-resolved-conflict.md)) | 🚀 **Dispatched 12-28 15:13Z → [pilot#7313](https://github.com/qf-studio/pilot/issues/7313): the hold labels leave when autopilot takes the pull request up again, and each stop that asks for a manual intervention sets the label.** |
| **P2** | **"Merged" means merged, and the delivery rate counts the work that shipped** ([TASK-705](tasks/TASK-705-merged-and-delivered-tell-the-truth.md)) | 🚀 **Dispatched 12-28 13:00Z → [pilot#7304](https://github.com/qf-studio/pilot/issues/7304), then [pilot#7305](https://github.com/qf-studio/pilot/issues/7305): the history says "merged" only after GitHub reports it (the merge scan did nothing in production, mem-378); the delivery rate also counts tickets that merged while on hold, or through another branch.** |
| **P2** | **A repair pull request keeps the title of the change, and an approval card always shows the decision** ([TASK-704](tasks/TASK-704-repair-titles-and-approval-cards.md)) | 🚀 **Dispatched 12-28 10:29Z → [pilot#7294](https://github.com/qf-studio/pilot/issues/7294) (the title; it ends a false hold of the scope gate), [pilot#7295](https://github.com/qf-studio/pilot/issues/7295) (the card after a restart and after a decision through the API). 12-28: #7294 is merged; its three gaps → [pilot#7306](https://github.com/qf-studio/pilot/issues/7306).** |
| **P1** | **A retry without a worktree — a local run keeps the files of the user, and the retry prompt tells what the reset removed** ([TASK-703](tasks/TASK-703-a-retry-keeps-user-files-and-tells-the-truth.md)) | 🚧 **12-28: the local run is released in v2.348.3 ([pilot#7285](https://github.com/qf-studio/pilot/issues/7285)); the retry prompt is merged ([pilot#7286](https://github.com/qf-studio/pilot/issues/7286)). Open: [pilot#7292](https://github.com/qf-studio/pilot/issues/7292) (a local run is never split into sub-issues), [pilot#7298](https://github.com/qf-studio/pilot/issues/7298) and [pilot#7300](https://github.com/qf-studio/pilot/issues/7300) (gaps of the retry prompt), then the release and the answer on #6902.** |
| **P2** | **The end of a run reports a final stop — a declined ticket shows its answer at once and not at the next pickup** ([TASK-702](tasks/archive/TASK-702-the-end-of-a-run-reports-a-final-stop.md)) | ✅ **COMPLETE, archived 12-26 15:18Z: the proof on the canary passed (engine 2.348.1, test ticket 85, 12-26): the first run started at 15:16:18Z and the decline comment came at 15:16:39Z; after a restart 15:17:50Z and 15:18:10Z. One comment for each run. On 12-25 the second one took about 6 minutes. Not proved on the canary, only by tests: the other three stops, the rejected title and two pickups at the same moment.** Before: ✅ **12-26 15:12Z: #7279 is merged ([PR 7281](https://github.com/qf-studio/pilot/pull/7281), 12:15Z) and reviewed; its seven mutations make a test fail. Released in v2.348.1 (12-26 15:05Z); the founder box runs it since 15:09Z. Open: the proof on the canary by the console session.** Before: 🚀 **12-26 11:15Z: #7272 is merged ([PR 7277](https://github.com/qf-studio/pilot/pull/7277), 12-25 22:22Z) and reviewed; its mutations make a test fail. The review found two side effects and one older fault; one repair is dispatched: [pilot#7279](https://github.com/qf-studio/pilot/issues/7279) (no second comment after a rejected title, a failed run of another tracker stays in the reports, a stored error holds no secret). It should merge before the release of 12-26, 15:00Z.** Before: 🚀 **12-25 21:04Z: dispatched with the founder's word as [pilot#7272](https://github.com/qf-studio/pilot/issues/7272) (`pilot` + `no-decompose`). After the release that holds it the console session repeats its test on the canary.** |
| **P3** | **The desktop app sends the token of the daemon — and says that it has no access in place of default values** ([TASK-700](tasks/archive/TASK-700-desktop-app-sends-the-gateway-token.md)) | ✅ **COMPLETE, archived 12-26 15:12Z: released in v2.348.1 (12-26 15:05Z); the founder box runs it since 15:09Z. The app of the release was run against a stub that needs a token: it sends the token on both routes, also with the host 0.0.0.0 (to 127.0.0.1), none on /health, and the token is not in its log. Not seen: the texts of the panel in the window (the tool could not read the window that day); the tests cover them.** Before: ✅ **12-26 11:15Z: #7273 is merged ([PR 7278](https://github.com/qf-studio/pilot/pull/7278), 12-25 22:39Z) and reviewed; its mutation makes a test fail. All code is on main; open: the release of 12-26 and a look at its desktop app with a stub that needs a token.** Before: 🚀 **12-25 21:04Z: #7266 is merged ([PR 7269](https://github.com/qf-studio/pilot/pull/7269), 20:51Z) and reviewed, no fault in the change. The review found the same fault in older code: `pilot billing-mode` and `pilot status` can send the token to an HTTP proxy when the host is 0.0.0.0; dispatched with the founder's word as [pilot#7273](https://github.com/qf-studio/pilot/issues/7273).** Before: 🚀 **12-25 20:09Z: #7260 is merged ([PR 7264](https://github.com/qf-studio/pilot/pull/7264), 19:10Z) and reviewed; its tests and the type check pass on macOS, and each mutation makes a test fail. One follow-up is dispatched: [pilot#7266](https://github.com/qf-studio/pilot/issues/7266) (the texts name the right command and keys, and the host 0.0.0.0 becomes 127.0.0.1).** Before: 🚀 **12-25: dispatched as [pilot#7260](https://github.com/qf-studio/pilot/issues/7260). The app of v2.348.0 was tested on macOS and works; this is its one fault.** |
| **P2** | **A fetch that hangs does not block the repository — a limit for the fetch before a run, and an end that does not wait for its children** ([TASK-701](tasks/archive/TASK-701-a-hanging-fetch-does-not-block-the-repository.md)) | ✅ **COMPLETE, archived 12-26 15:12Z: released in v2.348.1 (12-26 15:05Z); the founder box runs it since 15:09Z.** Before: ✅ **12-25 21:04Z: #7267 is merged ([PR 7270](https://github.com/qf-studio/pilot/pull/7270), 20:59Z) and reviewed; its mutation makes a test fail. All code is on main; open: the release of 12-26 (15:00Z).** Before: 🚀 **12-25 20:11Z: #7263 is merged ([PR 7265](https://github.com/qf-studio/pilot/pull/7265), 19:52Z) and reviewed; each mutation makes a test fail. One small repair is dispatched: [pilot#7267](https://github.com/qf-studio/pilot/issues/7267) (the error names a cancel by the caller again).** Before: 🚀 **12-25: dispatched with the founder's word as [pilot#7263](https://github.com/qf-studio/pilot/issues/7263) (`pilot` + `no-decompose`).** |
| **P1** | **Four user reports of December — the fix of a gate retry is in the pull request, all check runs are read, a GitHub outage is no code failure, and test files do not block parallel runs** ([TASK-699](tasks/archive/TASK-699-four-user-reports-of-december.md)) | ✅ **COMPLETE, archived 12-26 15:12Z: released in v2.348.1 (12-26 15:05Z); the founder box runs it since 15:09Z. The reporter has an answer on #7194, #7226, #7187 and #7241, and the four issues are closed.** Before: ✅ **12-25 18:10Z: all seven tickets are merged and reviewed; the repair of the retry commit is #7254 ([PR 7256](https://github.com/qf-studio/pilot/pull/7256), 17:55Z). Each mutation makes a test fail. Open: the release of 12-26 (15:00Z), and then the answer to the reporter on #7194, #7226, #7187 and #7241.** Before: 🚀 **12-25 16:38Z: all six tickets are merged and reviewed after the merge (#7245 by [PR 7252](https://github.com/qf-studio/pilot/pull/7252), #7250 by [PR 7253](https://github.com/qf-studio/pilot/pull/7253)); each mutation of the tickets makes a test fail. The review of PR 7252 found faults in the rules of its ticket: a commit that a hook refuses loses the work of the task, and the text of a hook can be read as a rate limit. One repair ticket is dispatched: [pilot#7254](https://github.com/qf-studio/pilot/issues/7254). Open: #7254, and the release of 12-26 (15:00Z), which should hold it.** Before: 🚀 **12-25 15:12Z: four of six tickets are merged and reviewed after the merge: a GitHub outage in a step (#7243, [PR 7247](https://github.com/qf-studio/pilot/pull/7247)), file names with two dots (#7244, [PR 7248](https://github.com/qf-studio/pilot/pull/7248); studio-sdk#205), all check runs (studio-sdk#204). Each mutation of these tickets makes a test fail. studio-sdk v0.41.0 holds both SDK repairs; the ticket for this version in Pilot is dispatched as [pilot#7250](https://github.com/qf-studio/pilot/issues/7250). Open: #7245 (the edits of a gate retry) and #7250. None of the merged repairs is in v2.348.0.** Before: 🚀 **12-25: five tickets dispatched with the founder's go (`pilot` + `no-decompose`): the edits of a gate retry [pilot#7245](https://github.com/qf-studio/pilot/issues/7245), a GitHub outage in a step [pilot#7243](https://github.com/qf-studio/pilot/issues/7243), file names with two dots [pilot#7244](https://github.com/qf-studio/pilot/issues/7244) and [studio-sdk#205](https://github.com/qf-studio/studio-sdk/issues/205), all check runs [studio-sdk#204](https://github.com/qf-studio/studio-sdk/issues/204). Held: the ticket for the new SDK version in Pilot (it needs a studio-sdk version with #204 and #205).** |
| **P2** | **A ticket names what ends each wait, lock and limit — a check before the dispatch, and an experiment for a ticket question in Pilot** ([TASK-698](tasks/archive/TASK-698-a-ticket-names-what-ends-each-wait-and-limit.md)) | ✅ **COMPLETE, archived 12-25 13:15Z: #7235 (PR 7238) and #7236 (PR 7239) are merged and reviewed; the limits of the script are in the task doc.** Before: 🚀 **12-25: the check before the dispatch is merged (#7232). The question is a tool of the planning, no step in the daemon (founder): the script is dispatched ([#7235](https://github.com/qf-studio/pilot/issues/7235)), and the set-up wizard fix ([#7236](https://github.com/qf-studio/pilot/issues/7236)).** |
| **P1** | **The model of chat and bootstrap is a config key, and the default model of trivial tickets works** ([TASK-696](tasks/archive/TASK-696-session-model-key-and-working-haiku-name.md)) | ✅ **COMPLETE 12-23 15:40Z, archived: released in v2.347.0, and the proof on the canary passes (report of the console session, not checked here): `executor.session_model: claude-opus-5-6` is applied since 12-23 10:46Z, and the usage row of one real chat turn (completed 14:13:23Z) names `claude-opus-5-6`; before the key the chat rows named `claude-opus-5`. Not proved on a hosted box: the bootstrap with the key (no new project there; the engine test on the founder box used the environment variable, not the key). KNOWN LIMIT (no ticket): the backend `opencode` ignores the key, and the docs say "each backend".** |
| **P1** | **The pre-PR review reads the repository on a host with run_as_user — the review checkout works for the agent user, and a review of the diff only says so** ([TASK-691](tasks/archive/TASK-691-pre-pr-review-reads-the-repository-with-run-as-user.md)) | ✅ **COMPLETE 12-22 08:20Z, archived: the box proof is brought on 12-17 (v2.345.1).** |
| **P1** | **Hosted documents, engine gates — the Navigator files stay out of a customer pull request, the status answer counts the runs in progress, and the bootstrap works on a shallow clone** ([TASK-690](tasks/archive/TASK-690-hosted-documents-engine-gates.md)) | ✅ **COMPLETE 12-22 08:20Z, archived: the goal is reached on 12-18: the clean proof passed on the canary, and Navigator documents are on for hosted boxes.** |
| **P2** | **The tests of two runs at the same time use worktree isolation — no two runs create a branch in one clone, and the pre-push gate passes on macOS** ([TASK-689](tasks/archive/TASK-689-two-run-tests-use-worktree-isolation.md)) | ✅ **COMPLETE 12-22 08:20Z, archived: the ticket is merged (#7131); the known limit stays by the founder's decision of 12-16.** |
| **P1** | **Control tools, review repairs — an operator pause holds the self-upgrade, the upgrade call gives a true answer, and the admission tools say what they did** ([TASK-688](tasks/archive/TASK-688-control-tools-review-repairs.md)) | ✅ **COMPLETE 12-22 08:20Z, archived: released in v2.344.0. The box proof of the pause PASSED on 12-17 (recorded in TASK-690): paused 08:46Z, the owner `operator` still listed at 09:41Z after the release v2.345.1, the log line of the upgrade that waits, then the resume and the upgrade. The known limits stay by the founder's decision.** |
| **P1** | **A billing refusal of GitHub Actions is read from the annotation of the check run — no fix ticket for a job that never started** ([TASK-684](tasks/TASK-684-billing-refusal-read-from-check-annotations.md)) | ✅ **12-15 14:10Z: released in v2.343.0.** Before: ✅ **12-15 12:02Z: merged (#7069); waits for a release.** Before: 🚀 **12-14 20:53Z: one ticket dispatched ([#7069](https://github.com/qf-studio/pilot/issues/7069)). Cause: on 12-14 the autopilot read a billing refusal as a code failure, closed a pull request and opened a fix ticket.** |
| **P2** | **The upgrade state of the daemon is true from its start — no "off" and no "not supported" in the first minute** ([TASK-685](tasks/archive/TASK-685-upgrade-state-true-from-daemon-start.md)) | ✅ **COMPLETE 12-22 08:20Z, archived: released in v2.343.0 and proved on the box.** |
| **P2** | **The ticket drafts of the chat carry a goal and a named phase — two optional fields of the drafts event for the roadmap of the console** ([TASK-681](tasks/TASK-681-drafts-event-goal-and-phase.md)) | ✅ **12-12 20:03Z: the follow-up ticket is merged and reviewed, no defect (PR 7030).** Open: the next release and a second live look of the console session. Before: 🚀 **12-12 19:22Z: a follow-up ticket dispatched: phases with the same name become one phase ([#7027](https://github.com/qf-studio/pilot/issues/7027)).** Before: ✅ **12-12 15:24Z: released in v2.339.0; the console session has the release number.** Before: ✅ **12-12 09:37Z: the ticket is merged and reviewed, no defect (PR 7012).** Open: the release and the release number for the console session. Before: 🚀 **12-12 08:52Z: one ticket dispatched with the founder's go of 12-11 ([#7010](https://github.com/qf-studio/pilot/issues/7010)).** The contract: `goal` on the event of the type `drafts`; `phase` with `number` and `name` on each draft; each draft has a phase or none has; a phase set that is not consistent is dropped as a whole and never changes the kind or the shippable verdict; the old reply format stays valid. |
| **P2** | **A web chat conversation keeps its context over a daemon restart — the session of each conversation is stored, and the console gets a signal when a context is new** ([TASK-682](tasks/archive/TASK-682-web-chat-context-over-a-restart.md)) | ✅ **COMPLETE 12-22 08:20Z, archived: released in v2.339.0. The proof on a box with web chat belongs to the console session.** |
| **P0** | **Secret exposure hardening — value-based redaction, leak detection, adapter canary tests, read guard, push gate, GitHub alert watcher, agent isolation** ([TASK-650](tasks/archive/TASK-650-secret-exposure-hardening.md)) | ✅ **COMPLETE 12-22 08:20Z, archived: the founder confirms on 12-21 that the Anthropic keys are rotated; each code part is released. Accepted risk: a hand push to a private repository has no secret scanning.** |
| **P1** | **Run process clean-up — the daemon stops every process that a run started; a gate that its time limit killed says so** ([TASK-656](tasks/archive/TASK-656-run-process-cleanup.md)) | ✅ **COMPLETE 12-22 08:20Z, archived: the leftover count of the box is read on 12-17; the sweep works.** |
| **—** | **Pilot Cloud docs (console, UI, site, fleet, tenants, Paddle, SaaS strategy)** | 📦 **Moved 2026-11-08 to the private repo `qf-studio/pilot-console` → `.agent/`** (TASK-646). Console sessions start from that repo. The `system/saas-*.md` files here are pointer stubs; `tasks/archive/PILOT-CLOUD-TASKS-MOVED.md` lists the moved task IDs. |
| **P1** | **Legacy repo bootstrap — real Navigator context on first attach, persisted, priced** ([TASK-549](tasks/TASK-549-legacy-repo-navigator-bootstrap.md)) | ✅ **12-16 13:30Z: correction: the orphan sweep repair (PR 7101) is first released in v2.344.0; no bootstrap run on the box has proved a result yet.** Before: ✅ **12-15 19:20Z: the bootstrap repairs #7096 and #7097 are released in v2.343.1 and on the box; one follow-up ticket from the review of PR 7101 comes next; the cost measurement waits for the founder's word.** Before: ✅ **12-15 14:10Z: #7076 and #7077 released in v2.343.0; the bootstrap repairs #7096 and #7097 are in work.** Before: 🔎 **12-15 13:35Z: the measurement found that the bootstrap does not deliver on a host with run_as_user (the agent user cannot write the project clone); two tickets dispatched ([#7096](https://github.com/qf-studio/pilot/issues/7096), [#7097](https://github.com/qf-studio/pilot/issues/7097)).** Before: ✅ **12-15 12:02Z: both tickets merged (#7076, #7077); wait for a release.** Before: 🚀 **12-14 21:32Z: two tickets dispatched: the README reaches the clone ([#7076](https://github.com/qf-studio/pilot/issues/7076)), the docs routes know a project by its name ([#7077](https://github.com/qf-studio/pilot/issues/7077)).** Before: 📝 **12-14 20:54Z: opened again by the founder for the docs of a hosted project; two leg texts written (the README reaches the clone; the docs routes know a project by its name). Not dispatched.** Before: ⏸ **PARKED 12-04 (founder).** 🚀 10-14: #5679 (bootstrap session, trigger default manual) + #5680 (copy-back) dispatched. Verified: scaffold's injected context sections are placeholders nothing fills; no copy-back from worktrees; chat turns are cold research sessions. Next: cold-start bench (Navigator job), then D1–D3 (auto trigger, console snapshot, 10-ticket price). |
| **P1** | **Bootstrap unit economics — deep-research cost per repo size, cap, degrade path** ([TASK-581](tasks/TASK-581-bootstrap-unit-economics.md)) | 🟡 **12-22 14:27Z: founder decision: a cost of up to 1 USD for the stage 0 bootstrap of a small repository is accepted; no examination of the higher token use on Sonnet 5.6.** Before: 🟡 **12-22 13:52Z: a third measurement, as a side result of the proof of TASK-693 (the founder box, v2.346.0, model `claude-sonnet-5-6`, stage 0 only, the small repository sqlx, two runs): 0.4909 USD (1 min 19 s; 12,755 output tokens, 335,689 cache read, 82,444 cache write; 11 files) and 0.5142 USD (1 min 27 s; 13,581 output, 342,987 cache read, 86,028 cache write; 10 files). This is about three times the cost of 12-16 on Sonnet 5.5 for the same repository (0.1413 USD, 37.5 s). The cause is not examined; the session passes no model flag and no effort. The values are far below the soft limit of 25 USD.** Before: 🟡 **12-22 08:20Z: the founder accepts the five decisions (12-21): the soft limit 25 USD and the hard limit 40 USD for each repository as FIRST values; the pass bar for "deep"; a very large repository is limited to its most active directories; Opus 5.5 for the deep research; the free run after the GitHub App install and the box provision, one for each organisation.** Open: a measurement of the stages 1 and 2 and of a large repository corrects the limits; a budget key for the bootstrap session does not exist (read of 12-14). Before: 🔎 **12-15 13:35Z: first measurement: 0.20 and 0.28 USD for a small repository, each with no result in the project; no valid product cost yet.** Before: 📝 **12-14 20:54Z: opened again for a written plan of one small measurement; no run, no spend.** Before: ⏸ **PARKED 12-04 (founder).** 🚀 10-21: harness dispatched → [#5788](https://github.com/qf-studio/pilot/issues/5788) (runner over 4 public repos S/M/L/XL × 3 stages, prompt files, report tool, fixture tests; no live spend in the executor). Live 30-session matrix = operator step on the box (≤ $250 guard). Provisional cap $25 soft / $40 hard per repo; degrade = scope by churn → sample → min 5 tickets. D1–D5 open for the founder. Found: `modelPricing` prices Opus 5.5/Sonnet 5.5 ~25–50% high (unfiled). |
| **P1** | **A run that just started keeps its real status — the orphan sweep and the reconcile of a daemon start read the age of the row, and a bootstrap run writes its end event** ([TASK-687](tasks/archive/TASK-687-a-run-that-just-started-keeps-its-real-status.md)) | ✅ **COMPLETE 12-22 08:20Z, archived: released in v2.344.0.** |
| P2 | **Console Docs page — live verification** ([TASK-466](tasks/archive/PILOT-CLOUD-TASKS-MOVED.md)) | Page renders through the edge (09-22 founder login) but the console DB has no tenant yet → the real `.agent`-tree proof is TASK-499 L3's acceptance (first fleet tenant). infra#51/TASK-498 closed superseded. |
| P3 | Audit §3 Wave 4+ candidates | Not yet decomposed: `RecordAPIError` wiring beyond github · `AlertTypeOOMKilled` · multi-gate scanner phase discipline · subprocess migration end-to-end validation · `autopilot` adapter coupling refactor · SQL `withTx` helper · generic `Poller[T]` extraction · `Releaser` frozen-at-startup fix. Source: `.agent/audits/AUDIT-2026-05-25.md` §3. |

**Operator-parked (not autopilotable):** TASK-576 leg D box steps (enable the opt-in Telegram PR-notice key; correct the Slack-routing reference row) — doc archived 10-26, steps still open · ~~restart the hosted daemon~~ **DONE 09-07 09:18Z** — box rebuilt from main (`v2.273.0-23-ge054b01c`, carries #5339–#5347) and restarted; `orchestrator.receipts_digest` active (scheduler started, catch-up digest for 09-06 delivered to Telegram 283716179; next 18:00 Europe/Berlin). daily_brief still on America/New_York (arrives 14:00 CEST). ~~`PILOT_DOCS_PAT` workflow scope~~ obsolete since TASK-494 (sync never writes `.github/`) · **domain pick** (`pilot.build` premium $720/yr · `pilot.engineering` $83 · `pilothq.dev` ~$15; = OIDC issuer, sticky) · branch protection on `qf-studio/pilot` main (TASK-405 founder decision 7 — main is currently unprotected) · EBS restore DRILL (runbook exists at pilot-cloud-infra `docs/RESTORE-RUNBOOK.md`; the drill itself is operator work) · tenant box `i-0a3bf271d598196ca` still on **2.259.3** (predates TASK-485 daemon legs — fleet images are immutable by invariant, rolling-upgrade machinery is console#216; operator binary swap is the interim for Phase 4) · rotate ALL box tracker/API tokens (founder-planned; Jira token exposed in a 08-26 session; **10-19: the laptop config's Slack bot+app, Telegram bot and Discord bot tokens printed into a session transcript — rotate all four**) · infra#2 Golden AMI v2 (stale claim corrected 08-26: `aws-infrastructure-pilot` IS in the box config — issue itself needs re-triage) · console#45 (`pilot-spec-incomplete`/`blocked` since 07-24 — needs rewriting into an implementable spec). NOTE 08-26: infra PR#27 `cdk deploy` DONE at some point — FleetVpc NAT verified at 1, `Environment=fleet` tag live in cost view.

---

## Project Structure

```
pilot/
├── cmd/pilot/           # CLI entrypoint
├── internal/
│   ├── gateway/         # WebSocket + HTTP server
│   ├── adapters/        # Linear, Slack, Telegram, GitHub, Jira
│   ├── executor/        # Claude Code process management + alerts bridge
│   ├── alerts/          # Alert engine + dispatcher + channels
│   ├── memory/          # SQLite + knowledge graph
│   ├── config/          # Configuration loading
│   ├── dashboard/       # Terminal UI (bubbletea)
│   └── testutil/        # Safe test token constants
├── orchestrator/        # Python LLM logic
├── configs/             # Example configs
└── .agent/              # Navigator docs
```

## Key Files

### Gateway
- `internal/gateway/server.go` - Main server with WebSocket + HTTP
- `internal/gateway/router.go` - Message and webhook routing
- `internal/gateway/sessions.go` - WebSocket session management
- `internal/gateway/auth.go` - Authentication handling

### Adapters
- `internal/adapters/linear/client.go` - Linear GraphQL client
- `internal/adapters/linear/webhook.go` - Webhook handler
- `internal/adapters/slack/notifier.go` - Slack notifications
- `internal/adapters/slack/socketmode.go` - Socket Mode client + Listen()
- `internal/adapters/slack/events.go` - Event types + envelope parsing

### Executor
- `internal/executor/runner.go` - Claude Code process spawner with stream-json parsing + slog logging
- `internal/executor/alerts.go` - AlertEventProcessor interface (avoids import cycles)
- `internal/executor/progress.go` - Visual progress bar display (lipgloss)
- `internal/executor/monitor.go` - Task state tracking

### Alerts
- `internal/alerts/engine.go` - Event processing, rule evaluation, cooldowns
- `internal/alerts/dispatcher.go` - Multi-channel alert dispatch
- `internal/alerts/channels.go` - Slack, Telegram, Email, Webhook, PagerDuty
- `internal/alerts/adapter.go` - EngineAdapter bridges executor to alerts engine

### Dashboard
- `internal/dashboard/tui.go` - Bubbletea TUI with token usage, cost, task history

### Memory / Testing
- `internal/memory/store.go` - SQLite storage
- `internal/memory/graph.go` - Knowledge graph
- `internal/testutil/tokens.go` - Safe fake tokens for all test files

## Development Workflow

**Default: release then upgrade — don't run ad-hoc local builds.**

```bash
make test
make fmt && make lint
```

**Cycle-gated exception (2026-07-10):** to run merged-but-unreleased `main`
on the daemon *without* cutting a release (release cycles hold work for the
16:00 train), build from a **detached worktree at `origin/main`** and install
to the daemon's path — NOT the root, NOT `make install` (~/go/bin), NOT brew:

```bash
git worktree add --detach /tmp/pilot-build origin/main
cd /tmp/pilot-build && make build          # bin/pilot, version stamped from git describe
cp -p ~/.local/bin/pilot ~/.local/bin/pilot.bak-<rev>   # rollback
cp bin/pilot ~/.local/bin/pilot            # daemon runs ~/.local/bin/pilot (mem: binary path)
git worktree remove --force /tmp/pilot-build
# restart daemon in the zellij `pilot` pane: pilot start --dashboard --github --telegram --tunnel --replace
```

Config is external (`~/.pilot/config.yaml`) — the new binary shares it
unchanged. Building never releases (release = tag push only). Verify the
running binary with `go version -m ~/.local/bin/pilot | grep -E 'main.version|vcs'`.

## Release Workflow

```bash
# Tag-only: GoReleaser CI handles the rest
git tag v0.X.Y && git push origin v0.X.Y

# Upgrade to new version
pilot upgrade
```

**Fresh Install:**
```bash
curl -fsSL https://raw.githubusercontent.com/qf-studio/pilot/main/install.sh | bash
```

**Known Issue (GH-204):** Install script doesn't auto-configure PATH. Users must add `~/.local/bin` to PATH or open new terminal.

## Configuration

Copy `configs/pilot.example.yaml` to `~/.pilot/config.yaml`.

Key per-adapter env vars:
- `GITHUB_TOKEN` - GitHub polling + PR creation
- `LINEAR_API_KEY` - Linear webhook adapter
- `SLACK_BOT_TOKEN` - Slack Socket Mode adapter
- `TELEGRAM_BOT_TOKEN` - Telegram adapter

## CLI Flags

### `pilot start`
- `--env=ENV` - Enable autopilot mode: `dev`, `stage`, `prod`
- `--dashboard` - Launch TUI dashboard with live task monitoring
- `--telegram` - Enable Telegram polling
- `--github` - Enable GitHub polling
- `--slack` - Enable Slack Socket Mode
- `--daemon` - Run in background
- `--sequential` - Wait for PR merge before next issue (default)

## Documentation Loading Strategy

1. **Every session**: This file
2. **Feature work**: Task doc in `.agent/tasks/`
3. **Architecture changes**: `.agent/system/ARCHITECTURE.md`
4. **Integration work**: Relevant adapter code
