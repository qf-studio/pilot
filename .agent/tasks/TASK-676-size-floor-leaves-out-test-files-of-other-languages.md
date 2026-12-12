# TASK-676: The size floor gate leaves out test files of other languages — spec files, test files and the directory `__tests__` count as tests, as Go test files do

**Status**: ✅ **12-12 19:23Z: released in v2.337.0 (12-09 15:03Z). The box runs v2.339.0 since 12-12 15:21Z. Open: the box proof with a console pull request of more than the limit in added lines, most of them in spec files, that merges alone.** Before: ✅ **12-09 00:37Z: the ticket is merged and reviewed, no defect (PR 6978). Open: the release of 12-09 and the proof on the box.** Before: 🚀 **12-08 23:12Z: one ticket dispatched with the founder's go (`pilot` + `no-decompose`): [#6975](https://github.com/qf-studio/pilot/issues/6975).**
**Created**: 2026-12-08
**Assignee**: Navigator session (research), then Pilot

---

## Context

**Problem**: a green pull request with more than 500 counted added lines waits for a person in `awaiting_approval` (the size floor gate: `SizeFloorReason` in `internal/autopilot/scope_guard.go`, the constant `SizeFloorThreshold`). The count leaves out two classes: paths below `.agent/` and Go test files (`isTestPath`: the ending `_test.go`). Test files of other languages count in full.

Seen on 2026-12-08 on a TypeScript repository with the same labels and a green CI:

| Pull request | Added lines | Of them in spec files | Result |
|---|---|---|---|
| A | 1318 | 700 | waits for a person |
| B | 610 | 394 | waits for a person |
| C | 267 | 114 | merges alone |
| D | 278 | 171 | merges alone |

Pull request B has 216 added lines outside its tests. With the rule for Go tests it merges alone. A plan of many UI tickets with good tests gives the founder one approval for each larger ticket.

**Goal**: the gate counts production lines in each language. A file with `.spec.` or `.test.` in its name, and a file below a directory `__tests__`, is a test file. The threshold stays 500.

**Facts from the code (2026-12-08, origin/main)**:

- `productionAdditions` puts each file of a pull request in one of three classes (production, bookkeeping, test) and uses `isTestPath` for the third.
- Four places use `productionAdditions`: the size floor gate, the size guard of a CI fix (two places in `internal/autopilot/controller.go`, against `MaxCIFixPRSize`), and the test evidence gate in `internal/autopilot/test_evidence.go` (it does nothing for a pull request with zero production lines). One rule for all four is the reason for the common function (GH-4284), so all four change together.
- The founder decision of 2026-07-20 keeps the size floor gate as one of the rails for a person, with approvals off. This task keeps the gate and its threshold; it changes only what counts as a test.

---

## Known Pitfalls & Patterns

- **DECISION** (90%, approvals-off-stage-auto-merge): the size floor, scope drift and test evidence gates are the rails for a person. The ticket changes no threshold and no gate order; a large production change still waits.
- **PATTERN** (GH-4284): the size floor gate and the CI-fix size guard must use one rule for "test". The ticket changes `isTestPath` only, so the two cannot drift.

---

## Acceptance Criteria

- [ ] A pull request with 216 added production lines and 394 added lines in `.spec.ts` files does not go to `awaiting_approval` by the size floor gate.
- [ ] A pull request with 618 added production lines and 700 added lines in spec files still goes to `awaiting_approval`, and the reason text names the test lines that were left out.
- [ ] A file with "test" or "spec" as a part of a word (`latest.ts`, `inspect.ts`, `contest.spec-helper/x.ts`) still counts as production.
- [ ] Go test files and paths below `.agent/` count as before.

---

## Route

### Phase 1: The rule
- [x] 1. The size floor gate and the CI-fix size guard count spec files, test files and files below `__tests__` as tests (#6975)

### Side tracks
- (none)

### Waits for you
- (nothing)

---

## Legs

### LEG S1 — repo: qf-studio/pilot — title: fix(autopilot): the size floor gate leaves out test files of other languages — spec files, test files and the directory __tests__ count as tests, as Go test files do

probe: present qf-studio/pilot func[[:space:]]isTestPath\(path[[:space:]]string\)[[:space:]]bool
probe: present qf-studio/pilot func[[:space:]]productionAdditions\(files
probe: present qf-studio/pilot const[[:space:]]SizeFloorThreshold[[:space:]]=[[:space:]]500
probe: absent  qf-studio/pilot func[[:space:]]TestIsTestPath_OtherLanguage[s]\(

## Context

This issue is for this repository (qf-studio/pilot); the code is in the working tree.

Navigator TASK-676. A green pull request with more than 500 counted added lines waits for a person (the size floor gate: SizeFloorReason in `internal/autopilot/scope_guard.go`). The function productionAdditions in the same file puts each file of the pull request in one class: bookkeeping (a path below the directory .agent), test (the function isTestPath: the ending _test.go), or production. Only production lines count against the threshold. The same function serves the size guard of a CI fix in `internal/autopilot/controller.go` and the test evidence gate in `internal/autopilot/test_evidence.go`.

Test files of other languages count as production today. Seen on 2026-12-08 on a TypeScript repository: a pull request with 610 added lines, 394 of them in files with the ending .spec.ts, waited for a person; with the rule that Go tests get, its 216 production lines pass.

A founder decision (2026-12-08): files with .spec. or .test. in the name and files below a directory with the name __tests__ are tests for this count. The threshold and the gates stay as they are.

## Scope

1. `internal/autopilot/scope_guard.go`, the function isTestPath. It returns true when one of these is true (the path uses forward slashes, as the GitHub API gives it):
   - the path ends in _test.go (the rule of today);
   - the base name of the file has the part spec or the part test between two dots, compared with no difference between capital and small letters: the base name is split at each dot, and one of the parts that is not the first part and not the last part is exactly spec or test. Examples that are tests: Button.spec.ts, api.test.tsx, util.test.js, model.spec.mjs, view.Spec.vue. Examples that are not tests: latest.ts, inspect.ts, test.ts, spec.md, contest.config.ts, my.testing.ts;
   - one directory part of the path (not the base name) is exactly __tests__.
2. The comment of isTestPath and the comments of productionAdditions, excludedAdditionsSuffix and SizeFloorReason say "test files" in place of "Go test files" where they describe the rule, and name the three shapes one time.
3. No change of productionAdditions, of SizeFloorThreshold, of the reason texts, of the order of the gates, or of a caller.
4. Tests in `internal/autopilot/scope_guard_test.go`, table-driven:
   - a new test with the name TestIsTestPath_OtherLanguages with each example of item 1, and with: a file below src/components/__tests__ with a plain name (test); a file with the name __tests__.ts (not a test); a path below a directory with the name tests or test (not a test by this rule); a path below .agent with .spec. in its name (isTestPath is true; productionAdditions still puts it in the class bookkeeping, pin that in the next test);
   - a new case in TestProductionAdditions: a mix of a Go test file, a .spec.ts file, a file below __tests__, a path below .agent and two production files gives the right three sums;
   - two new cases for SizeFloorReason with the real numbers: 216 production lines with 394 lines in .spec.ts files gives the empty text; 618 production lines with 700 lines in .spec.ts files gives a reason that holds "618" and "700 test additions excluded".
5. `.agent/system/FEATURE-MATRIX.md`: where a row describes the size floor gate and names the classes that are left out, add the new test shapes in a few words. When no row names them, change nothing there.

## Acceptance

- [ ] `go build ./...` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ -run 'IsTestPath'` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ -run 'SizeFloor'` passes; paste the output into the PR body.
- [ ] `go test -race -count=1 ./internal/autopilot/ -run 'ProductionAdditions'` passes; paste the output into the PR body.
- [ ] Match the word test at each place of the base name -> the case latest.ts fails
- [ ] Do not re-run make build, make test or make lint as evidence.

## Out of scope

The value of the threshold. A config value for the threshold or for the test shapes. Directories with the name tests, test, e2e or spec. Python, Ruby, Java or C# test names. Snapshot files and fixture directories. The scope drift gate, the test evidence rules and the order of the gates.

## Refs

- Navigator TASK-676 in this repo

---

## Out of Scope

- A threshold for each project in the config. The founder asked for the test rule only.
- Test shapes of more languages (a prefix `test_` for Python, a directory `tests`). They wait for a real case.

---

## Technical Decisions

| Decision | Options Considered | Chosen | Reasoning |
|----------|-------------------|--------|-----------|
| Where the rule changes | In `SizeFloorReason` only; in `isTestPath` | `isTestPath` | The size floor gate and the CI-fix size guard keep one rule (GH-4284) |
| How a name matches | The words anywhere in the name; a full part between two dots | A full part between two dots | `latest.ts` and `inspect.ts` stay production; the gate does not get a hole |
| Directories | `__tests__` only; also `tests` and `test` | `__tests__` only | The name `__tests__` has one meaning; a directory `test` can hold production code of a test tool |
| The threshold | Raise it; keep it | Keep 500 | The decision of the founder is about what counts, not about the limit |

---

## Verify

```bash
go build ./...
go test -race -count=1 ./internal/autopilot/ -run 'IsTestPath|SizeFloor|ProductionAdditions'
```

---

## Done

- [x] The ticket is merged and reviewed
- [ ] A release holds it and the box runs it
- [ ] A pull request of a TypeScript repository with more than 500 added lines, most of them in spec files, merges alone on the box

---

## Refs

- Founder decision of 2026-12-08 ("yes" to the proposal of the session)
- Question of the console session of 2026-12-08 about green pull requests in `awaiting_approval`
- GH-4284 (test lines left out for Go), GH-4055 (bookkeeping lines left out), GH-3570 (the threshold 500)

---

**Last Updated**: 2026-12-08

## Refs

- S1 → https://github.com/qf-studio/pilot/issues/6975
