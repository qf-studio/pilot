package autopilot

import (
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/qf-studio/pilot/internal/executor"
	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// Born from OAuth cascade #2 (2026-05-04). Two structural rails to ensure that
// a runaway executor cannot land code unsupervised even if env config drops
// require_approval. Both gates only ESCALATE — they force human approval, they
// never silently merge. They never relax an already-required approval.
//
// #2584 ScopeDriftReason: PR title type/scope must match the linked issue's.
//   - Issue 'fix(upgrade): X' producing PR 'feat(auth): Y'  → blocked.
//   - Same gate would have blocked PR #2572 (cascade #2 entry point).
// #2585 SizeFloorReason: any PR > 200 net added lines escalates regardless of
// env config. Cascade #2's contaminating PR was 512 LoC.

var convCommitRE = regexp.MustCompile(`^([a-z]+)\(([a-z0-9_./-]+)\)\s*[!:]`)

// issueRefPrefixRE matches a leading issue-reference tag such as "GH-3785: ",
// "JIRA-123: ", or "TASK-12: " that Pilot workers prepend to PR titles.
// GH-3827: these prefixes shifted the conventional-commit type off string
// start, so convCommitRE silently failed to match and the scope-drift gate
// abstained on every prefixed worker PR (observed on #3796, #3816).
var issueRefPrefixRE = regexp.MustCompile(`(?i)^[a-z]+-\d+:\s*`)

// stripIssueRefPrefix removes leading issue-reference tags (e.g. "GH-3785: ")
// so the conventional-commit type/scope can be matched at the new start.
// Strips repeatedly in case more than one tag is stacked.
func stripIssueRefPrefix(title string) string {
	for {
		stripped := issueRefPrefixRE.ReplaceAllString(title, "")
		if stripped == title {
			return title
		}
		title = stripped
	}
}

// extractTypeScope returns the conventional-commit type and scope from a title.
// Returns ("", "") if the title doesn't match the conventional-commit prefix,
// after stripping any leading issue-reference tag (e.g. "GH-3785: ").
// Example: "feat(auth): add OAuth" -> ("feat", "auth").
// Example: "GH-3785: fix(executor): X" -> ("fix", "executor").
func extractTypeScope(title string) (string, string) {
	m := convCommitRE.FindStringSubmatch(stripIssueRefPrefix(title))
	if m == nil {
		return "", ""
	}
	return m[1], m[2]
}

// ScopeDriftReason returns a non-empty reason if the PR's conventional-commit
// type or scope diverges from the linked issue's. Empty string = no drift
// (or insufficient signal — both titles must have a conventional prefix).
// logger may be nil (e.g. in tests); when non-nil, abstentions are logged at
// INFO so a silently-bypassed gate is visible (GH-3827 — a genuinely
// unparseable title used to abstain without a trace).
//
// Closes the cascade-2 attack surface where a `fix(upgrade)` issue produced a
// `feat(auth)` PR. We only escalate (force human approval), never block.
func ScopeDriftReason(logger *slog.Logger, prTitle, issueTitle string) string {
	if prTitle == "" || issueTitle == "" {
		if logger != nil {
			logger.Info("scope-drift gate abstained: empty PR or issue title",
				"pr_title", prTitle, "issue_title", issueTitle)
		}
		return ""
	}
	prType, prScope := extractTypeScope(prTitle)
	issueType, issueScope := extractTypeScope(issueTitle)
	// If either side has no conventional prefix, we can't compare — abstain.
	if prType == "" || issueType == "" {
		if logger != nil {
			logger.Info("scope-drift gate abstained: no conventional-commit shape found",
				"pr_title", prTitle, "issue_title", issueTitle,
				"pr_parsed", prType != "", "issue_parsed", issueType != "")
		}
		return ""
	}
	if prType != issueType {
		return fmt.Sprintf("PR title type %q diverges from issue title type %q", prType, issueType)
	}
	if prScope != "" && issueScope != "" && prScope != issueScope {
		return fmt.Sprintf("PR title scope %q diverges from issue title scope %q", prScope, issueScope)
	}
	return ""
}

// pilotBranchPrefix is the branch-name convention Pilot worker branches use
// for issue-scoped PRs (e.g. "pilot/GH-4599").
const pilotBranchPrefix = "pilot/GH-"

// issueNumberFromBranch extracts the issue number from a "pilot/GH-N" branch
// name, using the same fmt.Sscanf convention as resolveIssueNumFromPR
// (controller.go). Returns 0, false if branchName doesn't carry the prefix or
// no digits follow it — e.g. a scope-release carrier's empty BranchName, or a
// human-authored branch.
func issueNumberFromBranch(branchName string) (int, bool) {
	if !strings.HasPrefix(branchName, pilotBranchPrefix) {
		return 0, false
	}
	var n int
	if _, err := fmt.Sscanf(branchName, pilotBranchPrefix+"%d", &n); err != nil || n == 0 {
		return 0, false
	}
	return n, true
}

// scopeDriftIssueNumber resolves which issue number handleCIPassed should
// fetch for ScopeDriftReason's comparison against the PR title. GH-4599: the
// caller used to pass prState.IssueNumber straight through, but for a
// scope-release carrier PR (see epicParentFromScopeKey in scope_release.go)
// that value is the EPIC PARENT's issue number, not the PR's own originating
// issue — walking to the epic parent compared the carrier's title against
// the epic's title, the wrong signal for scope drift. Deriving the number
// from the "pilot/GH-N" branch-name convention instead targets the PR's own
// issue. Falls back to fallbackIssueNumber (the walk-to-epic-parent value)
// with an INFO log line when branchName doesn't match the convention —
// carrier PRs have no BranchName set, and human-authored PRs use arbitrary
// branch names, so the fallback preserves prior behavior there. The reason
// string ScopeDriftReason returns is unaffected: only the issue we compare
// against changes, not the format of the drift message.
func scopeDriftIssueNumber(logger *slog.Logger, branchName string, fallbackIssueNumber int) int {
	if n, ok := issueNumberFromBranch(branchName); ok {
		return n
	}
	if logger != nil {
		logger.Info("scope-drift issue resolution: branch has no pilot/GH-N pattern, falling back to linked issue number",
			"branch", branchName, "fallback_issue", fallbackIssueNumber)
	}
	return fallbackIssueNumber
}

// DefaultSizeFloorThreshold is the net-additions threshold above which a PR
// escalates to human approval regardless of env config. Cascade #2's bad PR
// was 512 LoC. GH-3570: raised from 200 to 500 — routine well-scoped Pilot
// PRs with tests (e.g. #3559 at +656) tripped the old floor; 500 still
// catches the cascade-2 class while sparing ordinary multi-file fixes.
// GH-6980: it is the default of the config key size_floor_threshold
// (Config.SizeFloorThreshold, see Config.EffectiveSizeFloorThreshold).
const DefaultSizeFloorThreshold = 500

// isBookkeepingPath reports whether path is Navigator bookkeeping/generated
// content (`.agent/**`, e.g. task docs, the knowledge graph) rather than
// shipped code. GH-4055: these files inflate PR additions with no bearing on
// the risk the size-floor gate exists to catch — a large `.agent/` diff
// (task docs, graph.json regen) should never itself trigger escalation.
func isBookkeepingPath(path string) bool {
	return path == ".agent" || strings.HasPrefix(path, ".agent/")
}

// isTestPath reports whether path is a test file: a Go test file
// (`_test.go`), a file whose base name has `spec` or `test` as an inner
// dot-separated part (`Button.spec.ts`, `api.test.tsx`; case-insensitive), or
// a file below a `__tests__` directory. Test additions inflate PR size without
// adding production surface area — the same rationale isBookkeepingPath
// already applies to `.agent/**`. GH-6975: TypeScript `.spec.ts` files counted
// as production and held a 216-production-line PR at the size floor.
func isTestPath(path string) bool {
	if strings.HasSuffix(path, "_test.go") {
		return true
	}
	parts := strings.Split(path, "/")
	for _, dir := range parts[:len(parts)-1] {
		if dir == "__tests__" {
			return true
		}
	}
	// Only inner parts: `test.ts` (first part) and `foo.spec` (last part)
	// are not test files.
	nameParts := strings.Split(parts[len(parts)-1], ".")
	for i := 1; i < len(nameParts)-1; i++ {
		if strings.EqualFold(nameParts[i], "spec") || strings.EqualFold(nameParts[i], "test") {
			return true
		}
	}
	return false
}

// productionAdditions splits a PR's file list into production additions
// (shipped code) versus bookkeeping (isBookkeepingPath, e.g. `.agent/**`) and
// test (isTestPath, test files) additions. Both the CI-fix size guard
// (controller.go) and SizeFloorReason use this so they can never drift apart
// on what counts as "real" size again — GH-4284: the CI-fix guard summed raw
// additions with no exclusions at all, auto-closing a well-tested PR (#4279)
// whose 421 additions were ~290 test + 28 bookkeeping and only ~90 production.
func productionAdditions(files []*github.PRFile) (production, bookkeeping, test int) {
	for _, f := range files {
		switch {
		case isBookkeepingPath(f.Filename):
			bookkeeping += f.Additions
		case isTestPath(f.Filename):
			test += f.Additions
		default:
			production += f.Additions
		}
	}
	return production, bookkeeping, test
}

// excludedAdditionsSuffix renders the "excluded" parenthetical shared by
// SizeFloorReason and the CI-fix size guard, e.g. "; 28 bookkeeping
// additions excluded, 290 test additions excluded" (test = isTestPath's
// test files). Returns "" if nothing was excluded, so callers can fall back
// to a plain "no exclusions" message.
func excludedAdditionsSuffix(bookkeeping, test int) string {
	switch {
	case bookkeeping > 0 && test > 0:
		return fmt.Sprintf("; %d bookkeeping additions excluded, %d test additions excluded", bookkeeping, test)
	case bookkeeping > 0:
		return fmt.Sprintf("; %d bookkeeping additions excluded", bookkeeping)
	case test > 0:
		return fmt.Sprintf("; %d test additions excluded", test)
	default:
		return ""
	}
}

// SizeFloorReason returns a non-empty reason if the PR's production
// additions (excluding Navigator bookkeeping paths and test files, see
// productionAdditions) exceed limit (the caller passes
// Config.EffectiveSizeFloorThreshold, GH-6980). Pilot's median PR is well
// under 100 additions — anything over the floor is large enough that
// auto-merge is too aggressive even on a passing CI signal. GH-4055: PR
// #4047 (586 total additions, 281 of them `.agent/**`, 305 code) wrongly
// escalated under the old net-additions count — bookkeeping additions are
// tracked separately and excluded from the gate, while still surfaced in the
// reason string for visibility. GH-4284: test additions are now excluded
// the same way, for the test files of other languages too (GH-6975).
func SizeFloorReason(files []*github.PRFile, limit int) string {
	production, bookkeeping, test := productionAdditions(files)
	if production > limit {
		if suffix := excludedAdditionsSuffix(bookkeeping, test); suffix != "" {
			return fmt.Sprintf("PR adds %d code additions (> %d threshold%s)", production, limit, suffix)
		}
		return fmt.Sprintf("PR adds %d net lines (> %d threshold)", production, limit)
	}
	return ""
}

// preReviewReasonPrefix starts the EscalationReason segment for a Pre-PR review
// that ended REQUEST-CHANGES (TASK-620 L5).
const preReviewReasonPrefix = "Pre-PR review requested changes:"

// PreReviewReason returns a non-empty escalation reason when the PR body's
// "Pre-PR review" section (executor.ParsePrePRReviewSection) says
// REQUEST-CHANGES and its Fix line does not say fixed — a human must decide
// before the merge. Like the other gates it only escalates. It fails open: a
// missing section, a parse failure, any other verdict or a fixed outcome all
// return "". Decision: a clean fix round merges on green (GH-5962); the
// post-merge audit always reviews it, because postMergeForcedReason forces
// every pre-PR verdict that is not an approve (GH-6232, founder decision
// 2026-11-09).
func PreReviewReason(logger *slog.Logger, prBody string) string {
	mode, verdict, fix, ok := executor.ParsePrePRReviewSection(prBody)
	if !ok {
		return ""
	}
	if verdict != executor.PostMergeRequestChanges {
		return ""
	}
	if f := strings.Fields(strings.ToLower(fix)); len(f) > 0 && f[0] == "fixed" {
		return ""
	}
	if fix == "" {
		fix = executor.PrePRFixNone
	}
	if logger != nil {
		logger.Info("pre-PR review gate: REQUEST-CHANGES without a fix, escalating",
			"mode", mode, "fix", fix)
	}
	return fmt.Sprintf("%s verdict REQUEST-CHANGES, fix outcome %q (review mode %s)", preReviewReasonPrefix, fix, mode)
}

// ciFixSizeGuardAnnotationExemptionMax caps how many real compiler/lint
// annotation lines the GH-5360 exemption below tolerates before deferring to
// the CI-fix size guard as usual. GH-5360's incident (PR #5356, 387
// production additions) failed on exactly one golangci-lint `unused`
// finding — a single-annotation lint failure is cheap to auto-fix and not
// the cascade-contamination shape the guard exists to catch; a handful more
// (proposed ceiling: 3) is still cheap, but an unbounded count would let a
// genuinely broken PR slip through disguised as "just lint".
const ciFixSizeGuardAnnotationExemptionMax = 3

// lintClassCheckNameRe matches a CI check name that looks like a lint/vet/fmt
// job (this repo's own checks are literally named "lint"/"build"/"test", and
// golangci-lint's default config runs `go vet` as one of its analyzers under
// that same "lint" job — see `.golangci.yml`), as opposed to a "test" or
// "build" job whose failure could carry a `.go:LINE:COL:` shaped annotation
// for an entirely different, non-lint reason (e.g. a compile error blocking
// the test binary). GH-5360's exemption must never fire for those.
var lintClassCheckNameRe = regexp.MustCompile(`(?i)lint|vet|fmt`)

// isLintClassCheckName reports whether name names a lint/vet/fmt-shaped CI
// check, per lintClassCheckNameRe.
func isLintClassCheckName(name string) bool {
	return lintClassCheckNameRe.MatchString(name)
}

// sizeGuardAnnotationExemption reports whether checks collectively qualify
// for GH-5360's small-lint-annotation exemption from the CI-fix size guard:
// every gathered failed check must (a) classify as FailureClassCode via the
// signalRealAnnotation tier specifically — never an ambiguous/prose/
// structural signal, and never any other check classifying differently
// (e.g. a failing `test` job alongside the lint failure) — and (b) run on a
// check whose name looks like lint/vet/fmt (isLintClassCheckName). The
// total count of real annotation lines across every qualifying check must
// also stay at or under ciFixSizeGuardAnnotationExemptionMax. Returns
// (false, 0) — never exempt — the moment any single check fails either
// condition, and when checks is empty (nothing to exempt on).
//
// annotationCount is returned alongside the bool purely for the caller's
// diagnostic log line, so an operator can see exactly why the guard was
// skipped without re-deriving the count by hand.
func sizeGuardAnnotationExemption(checks []FailedCheckLog) (exempt bool, annotationCount int) {
	if len(checks) == 0 {
		return false, 0
	}
	total := 0
	for _, chk := range checks {
		class, signal := classifyCheckFailureFull(chk)
		if class != FailureClassCode || signal != signalRealAnnotation {
			return false, 0
		}
		if !isLintClassCheckName(chk.CheckName) {
			return false, 0
		}
		total += len(realAnnotationRe.FindAllString(chk.Logs, -1))
	}
	if total > ciFixSizeGuardAnnotationExemptionMax {
		return false, total
	}
	return true, total
}
