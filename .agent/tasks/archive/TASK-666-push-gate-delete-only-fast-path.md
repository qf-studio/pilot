# TASK-666: Push gate — a push that only deletes branches takes the fast path

**Status**: ✅ **DONE 2026-12-02 11:46Z — archived.** Proof on the laptop: a push that deleted one remote branch (`docs/records-1202d`) took the fast path, `GATE PASSED (fast path)` in 17 s; the same kind of push took about 25 minutes on 12-01. Released in v2.331.3. Before: ✅ **12-02 10:15Z: the ticket merged (#6876 → PR#6878, 10:11Z, `87cf05edc`) and is reviewed after the merge (https://github.com/qf-studio/pilot/pull/6878#issuecomment-7342128860): the test script passes with 13 cases, one mutation fails three cases, no defect.** Open: the first real delete-only push from the laptop as a proof, then the archive. Before: 🚀 **The ticket is DISPATCHED 2026-12-02 09:37Z → [pilot#6876](https://github.com/qf-studio/pilot/issues/6876) (`pilot` + `no-decompose`).** Nothing is held. Planned 2026-12-02. Founder go: 12-02 ("continue with the list of awaiting items"; the item was "a ticket so that a delete-only push skips the test set"). One ticket.
**Created**: 2026-12-02
**Assignee**: Pilot

---

## Context

**Problem**: on 2026-12-01 a push that deleted three remote branches ran the full local push gate (build, lint, the short test set, integration). It took about 25 minutes and sent no commit. The classifier `scripts/pre-push-classify.sh` prints "full" for each ref deletion. The rule came from GH-4771 ("fail toward the full gate on any doubt"). A deletion sends no content, so the gate has nothing to test.

**Facts (read on main, 12-02)**:

- The hook gives the classifier one line for each ref update. A deletion has a local SHA of zeros.
- The classifier prints "docs-only" only when no pushed ref changes a `.go`, `go.mod` or `go.sum` path. The fast path of `scripts/pre-push-gate.sh` then runs the secret check and the graph check only.
- `scripts/test-prepush-fastpath.sh` tests the classifier in a throwaway git repository. It has one case for a deletion and expects "full". `scripts/check-integration.sh` runs that test script in the full gate.
- The SOP `.agent/sops/quality/pre-push-gate.md` lists the deletion as a cause for the full gate.

**Goal**: a ref deletion adds no path to the decision. A push of deletions only takes the fast path. A push that deletes one ref and sends code on a different ref still runs the full gate.

---

## Known Pitfalls & Patterns

- **PITFALL** (mem-177): git exports GIT_DIR to a pre-push hook, and tests that use git can then write to the real repository. The classifier test builds its own repository; the new cases use the same fixture and no other git command.
- **PITFALL** (mem-363): a ticket must say what the agent does when a test fails that its change cannot cause.
- **LEARNING** (evidence allowlist): the evidence runner takes `go build` and `go test` only. This ticket changes shell scripts, so its acceptance lines are plain statements about the diff.

---

## Acceptance Criteria

- [ ] A push of one deletion classifies as "docs-only".
- [ ] A push of two deletions classifies as "docs-only".
- [ ] A push of one deletion and one ref with a Go file change classifies as "full".
- [ ] A push of one deletion and one ref with a docs change classifies as "docs-only".
- [ ] Each other case of the test script is unchanged.

---

## Route

### Phase 1: The change
- [x] 1. A ref deletion adds no path to the push decision; a delete-only push takes the fast path (#6876)

### Waits for you
- [ ] Nothing.

---

## Implementation

### LEG G1 — repo: qf-studio/pilot — title: fix(gate): a push that only deletes refs takes the fast path — a deletion sends no content to test

probe: present qf-studio/pilot ^classify_full\(\)
probe: present qf-studio/pilot ref[[:space:]]deletion[[:space:]]\(null-OID[[:space:]]local\)[[:space:]]->[[:space:]]full

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-666. The pre-push hook gives `scripts/pre-push-classify.sh` one line for each ref update: local ref, local SHA, remote ref, remote SHA. The script prints one word, "docs-only" or "full". For a ref deletion (the local SHA is all zeros) the loop calls classify_full at once, so a push that only deletes branches runs the full gate with nothing to test. On 2026-12-01 such a push took about 25 minutes.

The test script `scripts/test-prepush-fastpath.sh` builds a throwaway repository and gives the classifier fake input through assert_classification. It has one deletion case and expects "full". The SOP `.agent/sops/quality/pre-push-gate.md` names the deletion as a cause for the full gate.

Keep the change small: only the three files named in the scope.

## Scope

1. In `scripts/pre-push-classify.sh`: a ref deletion writes one diagnostic line to stderr with the text "ref deletion adds no path" and the remote ref, and the loop goes to the next line. The deletion still counts as a ref that was read, so a push of deletions only reaches the last line and prints "docs-only". The header comment of the script says the new rule. Each other rule stays (empty input, a new branch with no merge base, an errored diff, an empty diff, a code path).
2. In `scripts/test-prepush-fastpath.sh`: the deletion case expects "docs-only". Add three cases with the same fixture: two deletions in one push give "docs-only"; one deletion and one ref with a Go file change give "full"; one deletion and one ref with a docs change give "docs-only". Put the deletion line first in the mixed cases, so the test proves that the loop goes on after a deletion.
3. In `.agent/sops/quality/pre-push-gate.md`: the list of causes for the full gate and the test section say the new rule for a deletion.

When a check fails for a reason that this change cannot cause, do not change that check and do not change files outside the scope. Name the check and its output in the PR body.

## Acceptance

- [ ] The PR body holds the full output of the test script scripts/test-prepush-fastpath.sh with each case passed.
- [ ] The diff changes three files only: the classifier, its test script and the SOP.
- [ ] The mixed case with a Go file change has the deletion line before the code line.
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The gate script `scripts/pre-push-gate.sh`. The hook installer. A new classification word. A skip of the secret check or of the graph check. Any Go file.

## Refs

- Navigator TASK-666 in this repo · GH-4771 (the rule "on any doubt, the full gate")

---

## Out of Scope

- A tag push. A tag push sends commits for a release and keeps the full gate.
- A third classification word for "nothing to check". The fast path costs seconds.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Result for a delete-only push | A new word that skips each check; "docs-only" | "docs-only" | No change of the hook and the gate; the two fast checks take seconds |
| A deletion in a mixed push | Full gate; no effect | No effect | The other refs decide; a code ref still gives the full gate |

---

## Verify

```bash
./scripts/test-prepush-fastpath.sh
```

---

## Done

- [x] The ticket is merged and reviewed after the merge.
- [x] A delete-only push from this laptop takes the fast path (the hook reads the scripts of the worktree that pushes).

---

## Refs

- The push of 2026-12-01 that deleted three remote branches (marker of 12-01)
- SOP `.agent/sops/quality/pre-push-gate.md`

---

**Last Updated**: 2026-12-02

## Refs

- G1 → https://github.com/qf-studio/pilot/issues/6876
