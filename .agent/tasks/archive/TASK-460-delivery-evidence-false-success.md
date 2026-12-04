# TASK-460: Delivery-evidence audit — green CI is not proof the requested change shipped (false-success class)

**Status**: ✅ **2026-12-04 13:15Z: CLOSED AND ARCHIVED (founder: "archive for now").** Done: the top fix (SDK v0.38.6 and v0.38.7, pins #6106 and #6158, closed); the diff-coverage check stays report-only (founder call 11-08). Not planned, no ticket, kept here as a list for a later task: (1) a check of the diff surface against the ticket; (2) acceptance lines that a machine can observe; (3) a guard against a collapsed scope; (4) a consumer for the evidence record; (5) acceptance lines for prose deliverables; (6) scope completeness (GH-5032). Also not verified: the config key `contract_dependencies` for the UI project on the box (an operator step of 08-20). Before: **Founder call 11-08: the diff-coverage check stays report-only** (the enforce-mode pre-PR reviewer covers unmet scope; a hold would fire on files an issue names only for context). 🔎 **RESEARCH READ 2026-11-06 (navigator-research over code + memories + markers; § Research 2026-11-06 below).** The top recommendation — an ownership gate on the poller's "Issue already has merged PRs, marking as done" path — is already shipped upstream (sdk#156 → sdk PR#157 → v0.38.6, pinned by pilot#6106/PR#6113 in v2.313.x); its post-merge defect fix (sdk PR#159 → v0.38.7) is filed as [pilot#6158](https://github.com/qf-studio/pilot/issues/6158). Uncovered shapes remain: scaffold-only collapse (mem-151), reachability/dead code (PR#4992), partial scope (GH-5032), prose-deliverable ACs, success finalization without an evidence read, fake/mock evidence (mem-195/211/267). **Next-leg candidate (founder call): diff-coverage becomes a hold, not a report, when pre_pr_review.mode is enforce** (acceptance_evidence_run.go line 761 → pre_pr_hold.go). Was: 🚀 First leg DISPATCHED 2026-08-20 — doc-vs-wire (see § Dispatched legs). Other directions still 📋 planned. Split out of TASK-459 by scope decision 2026-08-08 (founder call: separate track); not gated on TASK-459 Phases 2–4, but Phase 4's inventory hook feeds this task its site rows
**Created**: 2026-08-08
**Assignee**: Pilot (multi-leg once planned; dispatch one leg at a time)

---

## Context

**Problem**:

TASK-459 covers *false failure* — the daemon destroying correct work on misread failure signals. This task covers the mirror: **false success** — the daemon finalizing (merge, `pilot-done`, parent auto-close) on evidence that doesn't support the delivery claim. Green CI proves the diff broke nothing it tested; it does not prove the requested change shipped.

Concrete incident (`mem-151`, TASK-398/#4199, 2026-07-11): a 4-phase epic auto-collapsed to one sub-issue; the executor scoped itself to scaffolding, deferring wiring to "a subsequent subtask" the collapse never created. PR merged +840/−0 across only NEW files — helpers correct and unit-tested, `tui.go` (the stated rework target) untouched. New-file tests are trivially green, so CI passed, the PR merged, the parent auto-closed. Zero requirements shipped; every signal said success. Detection was manual (a "rework" PR with 0 deletions never editing its target file).

Structurally the same class as TASK-459's outage bugs: an irreversible action taken on decorative evidence. Mechanically different, which is why it's a separate track: TASK-459 *plumbs existing evidence* (check runs, logs, ledger status) through a typed contract in the autopilot ladder; this task must *generate new evidence* (does the diff touch the target surface? do ACs fail when the code is unwired?) and its fix territory is upstream — decomposition, executor scoping, spec quality — not `controller.go` gating.

**Second and third confirmed incidents (2026-08-19, both caught only by post-merge review agents):**
- **PR#4978** (GH-4965): merged fix was a functional no-op — `$teamId: String!` in a GraphQL `ID` position; live Linear API rejects the exact merged document pre-auth. Mock-transport tests validate no GraphQL, so all gates green. Pitfall `graphql-mock-tests-cannot-catch-schema-validation`. Fixed same day (#4985 → PR#4991, review mutation-tested the pin).
- **PR#4992** (GH-4987): merged feature is dead code — the Jira done leg hangs off autopilot PR tracking, but no path registers `pilot/JIRA-*` PRs (sdk adapter drops `OnPRCreated`; reconciler adoption filters `pilot/GH-`; external-merge path never calls it). The PR's own FEATURE-MATRIX entry claimed reachability that was checkable and false. Pitfall `merged-feature-dead-callback-not-bridged-onprcreated`. Follow-ups: pilot#4999, sdk#123/#124.
- New candidate leg from these: **reachability evidence** — for a PR whose spec says "call X when Y happens", delivery verification names the concrete production event path that invokes the new code (or an integration test that drives it end-to-end); "new code + green unit tests" is exactly the evidence shape both incidents defeated.

**Fourth confirmed incident (2026-08-19, caught by post-merge review 08-20):**
- **ui PR#113** (ui GH-112): the fix trusted a client-side `types.ts` docblock claiming `specVersion` = applied generation, over both the server DTO (`pilot-console instances/handlers.go:141` — it is the TARGET, `inst.ConfigGeneration`) and the incident evidence quoted in the issue itself ("v2 applied" at ledger GEN 2 / APPLIED 1 — only possible if the field is the target). It shipped only the `v0 → "none applied"` edge, rewrote comments AND tests to enshrine the wrong field semantics, and left the incident case reproducing. Every gate green: the tests assert self-consistent-but-wrong fixtures. New evidence shape defeated: **doc-vs-wire verification** — a fix whose correctness hinges on a field's semantics must cite the producing server code, not a consumer-side docblock. Supersession chain: console#193 (expose `appliedSpecVersion`) → ui#115 (render from it, gated).

**Fifth confirmed incident (found 2026-08-20 during operator dashboard test, shipped in UI-6/PR#61 on 08-14 — predates the class discovery):**
- **Dashboard chart empty with data on the wire**: `types.ts:383` docblock claims `byProject` keys are project *names*; producer (`dashboardapi/dto.go:46`, pinned by its own test `handlers_test.go:273`) keys by `projectDTO.Key` (connection UUID). `DashboardShippedChart.vue:76` follows the false docblock → all lookups miss → zero bars; fixtures/mockAdapter enshrine name-keys, suite green. Invisible through the 08-15 real-stack verify because the seed had zero shipped cards — first real ships (08-19) exposed it. Fix: [ui#118](https://github.com/qf-studio/pilot-console-ui/issues/118). Confirms the doc-vs-wire leg (pilot#5009) and that ui's `contract_files` must include `src/lib/api/types.ts`.

**Goal**:

Success-side finalization actions (merge, `pilot-done` label, parent/epic auto-close) require positive delivery evidence, not just green CI. Uncertainty routes to human review, not auto-close.

## Candidate directions (to be planned, not yet committed)

- **Diff-surface check**: a spec that names a target file/surface fails delivery verification if the diff never touches it (the mem-151 red flag: +N/−0 with target untouched). Cheapest first leg; pure heuristic, no AC parsing.
- **ACs observable**: spec-authoring rule + verifier — acceptance criteria must be phrased as checks that FAIL when the change is unwired (integration-seam tests, not new-helper unit tests). Builds on the spec-guard epic (2026-07-30) and the decomposition-integrity waves.
- **Collapse guard**: when an epic decomposes to a single sub-issue, verify the inherited spec still covers the whole scope; any "wire later" deferral in a collapsed epic is a hard stop (the mem-151 mechanism).
- **Evidence consumer**: whether the success-side sites consume TASK-459's `Verdict` (a delivery-verdict variant) or a separate contract — decide when planning; do not force-fit.
- **Doc-vs-wire verification** *(committed → dispatched, see below)*: a fix whose correctness hinges on a wire field's semantics must cite the code that PRODUCES the value (server handler/serializer), machine-verified — never a consumer-side docblock. Orthogonal to the four directions above: incident #4's diff touched the right files and its tests failed-when-unwired; only the semantics were inverted.
- **Prose-deliverable ACs evaporate** *(data point 2026-08-30, console PR#238)*: an acceptance item of the form "state X in the PR description" (there: paste the mutation-kill evidence) shipped with the PR body a verbatim issue copy and zero evidence — the code property held (reviewer re-verified independently) but the demanded self-verification was silently skipped; nothing in the close path checks description content. Same family as `close-rationale-cites-mode-the-component-cannot-see`. Candidate fix: executor-side description-template slot or a close-path check for description-deliverable ACs; until then, spec-authoring rule = never put load-bearing evidence requirements in prose-only ACs.

## Dispatched legs

**Doc-vs-wire (2026-08-20, founder call: full structural fix, prompt-only rejected as cosmetic). Reviewed same-day:**

- **[pilot#5009](https://github.com/qf-studio/pilot/issues/5009)** — Contract Evidence enforcement gate. Decomposed by daemon: #5010→PR#5014 config type (merged, **APPROVE-w-DEFECTS**: `ContractFiles` docblock describes producer-repo paths but executor matches CONSUMER-diff paths — silent-no-op misconfiguration trap) · #5011→PR#5015 Contents API (merged, **APPROVE-w-notes**: fail-closed on >1MB; raw path interpolation nit) · #5012→PR#5016 executor gate (**OPEN, APPROVE — ready to release**: verified genuine hard block, byte-identical to quality-gate failure path; all 4 anti-gaming rules with fetch-count-zero assertions; dedicated `--json-schema` call; ui-PR#113 synthetic fixture; one crack: diff-error skips gate fail-open) · #5013→PR#5017 wiring (**OPEN, APPROVE conditional**: 5/5 sites + grep-parity tripwire; merge AFTER #5016 — branch contains #5016's whole diff).
- **✅ ACTIVATION COMPLETE + LIVE (08-20 late)**: all #5019 legs merged (docblock PR#5023 · crack fixes PR#5026 · fetcher wiring PR#5041, reviewed APPROVE with mutation-tested tripwire) and the operator rebuild put the full gate on the box (v2.264.0-16-gd9244a40). **Remaining = operator step only**: add `contract_dependencies` to the ui project config (producer `qf-studio/pilot-console`, `contract_files` incl. `src/lib/api/types.ts`) + example block in `configs/pilot.example.yaml`. Gate no-ops until configured.
- **New candidate leg from GH-5032/PR#5043 (08-20 night): scope-completeness** — an issue closed as delivered while 3 of 4 body-required items were undelivered (review caught it; residual re-filed as #5049). Delivery evidence today checks the diff against the surface, not the diff against the FULL requirement list.
- **15:2xZ autopilot wedge + recovery**: autopilot merged **#5017 BEFORE #5016** (its stacked superset — the exact order the review forbade), stranding #5016 CONFLICTING/failed with #5012 flagged needs-manual-rebase. Parity verified (empty diff 512c40bd↔main for executor+memory) → **gate content fully live via #5017's merge `3d901e00`**; #5012 closed completed, #5016 closed superseded-by-merge (explicit do-not-retry note). #5019's decomposition: #5020→PR#5023 docblock fix MERGED · #5021 crack-fix PR#5024 was mis-based → closed-to-rearm (designed recovery) · #5022 fetcher wiring running. **New order-violation variant for the daemon-rule candidate list: stacked-SUPERSET PR merged before its base** (3rd sequencing incident today; family: sequential-gates-on-execution-not-merge + PR#76 stacked-base).
- **[console#195](https://github.com/qf-studio/pilot-console/issues/195)** → PR#196 merged, **APPROVE-w-notes** (reviewer ran the gate empirically: `--self-test` 4/4, counterfactual on PR#203's diff fails correctly — gate PROVEN live on the first post-merge DTO change; note: `--self-test` itself not in CI).
- Detection tradeoff (recorded): no auto-classification of "DTO-consuming diff" — `contract_files` is an explicit allowlist grown per incident, trading recall for zero false positives.
- Incident memory: `.agent/knowledge/memories/pitfalls/consumer-docblock-trusted-over-producer-wire-source.md`

## Inputs owed by TASK-459 Phase 4

Phase 4's inventory pass records the success-side sites (`AutoMerger.MergePR`, `pilot-done`/`LabelDone` writes, decomposed-epic parent close at `controller.go` ~:3702) with their evidence column honestly labeled **"green CI — decorative for the delivery claim"**. Those rows are this task's starting inventory; do not re-derive them.

## Out of Scope

- Everything TASK-459 owns: false-failure gating, `Verdict` plumbing in the CI-failure path, status-vocabulary parity, the destructive-calls grep gate.
- Re-litigating merged mitigations: spec-guard epic, decomposition-integrity waves 1+2.

## Refs

- Scope decision: 2026-08-08 founder call — separate track, not TASK-459 Phase 5 (recorded in `TASK-459` § Technical Decisions)
- Incident memory: `.agent/knowledge/memories/pitfalls/mem-151.md` (TASK-398/#4199 scaffold-only false completion)
- Sibling: `.agent/tasks/TASK-459-irreversible-action-audit.md` (false-failure side; Phase 4 feeds this task's inventory rows)
- Prior art: spec-guard epic (2026-07-30) · decomposition-integrity waves · re-dispatch fix TASK-399/#4203

**Last Updated**: 2026-08-20

## Research 2026-11-06 (verified at main 38a945b10)

| Guard | Runs | Checks | Misses |
|---|---|---|---|
| Acceptance evidence (`acceptance_evidence_run.go` 512/539; classifier `acceptance_classifier.go` 82, jev `acceptance_classifier_jev.go` 50) | pre-PR, `runner.go` 6771 | command- and mutation-shaped ACs | non-command ACs; output is PR-body prose, not a block |
| Diff-coverage (`acceptance_evidence_diff_coverage.go` 139, from `acceptance_evidence_run.go` 761) | pre-PR | files named in Change/Fix/Acceptance appear in the diff | report only (lines 24–30); wrong content in a touched file passes |
| Contract evidence (`contract_evidence.go` 327; hard block `runner.go` 6943–6990) | pre-PR | producer-code citations for wire fields | only repos with `contract_files` configured |
| Pre-PR review (`pre_pr_review.go` 118; evidence `pre_pr_evidence.go` 54; hold `pre_pr_hold.go` 32) | after gates + evidence | model review; enforce holds on an unfixed blocking defect | skipped on a borrowed branch (`pre_pr_hold.go` 49); proceeds without evidence when not ready (`pre_pr_evidence.go` 68) |
| GH-5351 guard (`autopilot/owner_death.go` 206; skips 318/324) | CI-fix PR merge | fix PR shares files with the original | fix/revision issues only; fails open on read errors |
| Post-merge reviewer (`post_merge_reviewer.go` 18; `post_merge_passes.go` 89) | after merge | model pass over the merged diff | detective only; cannot undo `pilot-done` or the parent close |
| TASK-508 post-merge CI (`controller.go` 6569–6590, dedup 4899) | post-merge CI | attribution to the merge commit; run dedup | CI attribution only |
| Poller `hasMergedWork` (studio-sdk `poller.go` 1420; title search `client.go` 1224) | admission | merged PR must reference the issue (sdk PR#157/#159) | — (fixed 11-04; v0.38.7 pin = pilot#6158) |

Directions already covered by other tasks: doc-vs-wire (this task, pilot#5009), diff-surface in report form (GH-5466), the reviewer reading evidence (TASK-620 L9), hold-on-unfixed (TASK-641), GH-5351 fix (TASK-642), CI attribution (TASK-508). Still open: collapse guard, ACs-observable, reachability, scope-completeness, prose-AC check, the evidence consumer at the `pilot-done` write. Memories: mem-151, mem-195, mem-196, mem-202, mem-211, mem-267, `merged-feature-dead-callback-not-bridged-onprcreated`, `consumer-docblock-trusted-over-producer-wire-source`, `poller-branch-lookup-marks-issue-done-from-another-issues-pr`, `ci-post-merge-fix-issue-borrows-merged-branch-short-circuits`. Not verified by the research: whether the ui project has `contract_dependencies` configured; TASK-583 U22 false-delivery details.
