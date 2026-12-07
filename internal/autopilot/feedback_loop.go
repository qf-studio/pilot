package autopilot

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/ghissue"
	"github.com/qf-studio/pilot/internal/memory"
	"github.com/qf-studio/pilot/internal/text"
	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// failureMarkerRes are the patterns used to locate actionable failure lines
// within a raw CI log, one per category of failure (GH-4825). Each is
// checked independently against every line so a log carrying only, say,
// lint findings (no Go test failure marker at all) still gets accurate
// match-anchored windows instead of falling through to a blind tail cut.
var failureMarkerRes = []*regexp.Regexp{
	// Go test failures/panics, plus the trailing per-package summary line
	// `go test` prints (`FAIL\t<pkg>\t<duration>`) — kept as its own marker
	// because on a large panic dump it can sit far enough past the "panic:"
	// line that a single shared context window wouldn't reach it.
	//
	// GH-4844: `FAIL\t` is intentionally NOT `^`-anchored. GitHub Actions
	// prefixes every raw job-log line with an RFC3339-nanosecond timestamp
	// (see jobLogLineTimestampRe), so an anchored `^FAIL\t` never matches a
	// production log line — the summary line always has the timestamp, not
	// `FAIL`, at column 0. `--- FAIL:` covers the per-test failure lines in
	// practice; this marker exists for the trailing package summary.
	regexp.MustCompile(`--- FAIL:|panic:|FAIL\t`),
	// GitHub Actions error annotations: the runner's own `##[error]`
	// workflow command, and the `::error ...::` form tools emit when
	// configured for GitHub Actions output (e.g. golangci-lint's
	// --out-format=github-actions).
	regexp.MustCompile(`##\[error\]|::error\b`),
	// Compiler, `go vet`, and linter findings: `path/to/file.go:LINE:COL:
	// message` — the shared output shape for `go build` errors and
	// golangci-lint's default text output (errcheck, staticcheck, ...).
	// GH-4825: this marker was missing entirely, so an errcheck finding
	// with no `--- FAIL:`/`panic:`/`##[error]` anywhere near it fell
	// through to the no-marker tail fallback and was silently dropped
	// whenever it wasn't within the trailing N lines of the log.
	regexp.MustCompile(`\S+\.go:\d+:\d+:`),
}

// maxCIErrorExcerptChars caps the size of the CI Error Logs section embedded
// in fix-request issue bodies to stay well within GitHub's issue body limit.
const maxCIErrorExcerptChars = 4000

// ciFailureExcerptFallbackLines is how many trailing lines to keep when no
// failure marker is found in the log (e.g. plain build/lint output).
const ciFailureExcerptFallbackLines = 150

// failureExcerptContextLines is how many lines of surrounding context to
// keep before and after each matched failure-marker line.
const failureExcerptContextLines = 5

// extractFailureExcerpt returns the actionable slice of CI logs to embed in
// a fix-request issue body: a window of context around every line matching
// an actionable failure marker (test failure, panic, GH Actions error
// annotation, or a compiler/lint finding), merged in log order, or the last
// N lines when no marker is found anywhere in the log.
//
// GH-3958: excerpting from the head of the log only captured GitHub Actions
// runner-provisioning preamble ("Current runner version", "Runner Image
// Provisioner"...) and never the actual failure, which sits near the end of
// the log.
//
// GH-4825: a single "first marker to end of log" cut (the GH-3958 fix) still
// dropped the failing line when it sat mid-log with a long tail of
// unrelated output after it (further lint findings, teardown/cache-save
// logs) — the char-budget truncation then cut through the middle of that
// tail, discarding the failure before the resulting excerpt even reached
// it. Match-anchored windows fix this by keeping only the content around
// each actionable line, regardless of how much unrelated log follows it.
func extractFailureExcerpt(logs string, maxChars int) string {
	lines := strings.Split(logs, "\n")

	var matched []int
	for i, line := range lines {
		for _, re := range failureMarkerRes {
			if re.MatchString(line) {
				matched = append(matched, i)
				break
			}
		}
	}

	if len(matched) == 0 {
		return truncateKeepingTail(tailLines(logs, ciFailureExcerptFallbackLines), maxChars)
	}

	windows := mergeMatchWindows(matched, len(lines), failureExcerptContextLines)

	blocks := make([]string, len(windows))
	for i, w := range windows {
		blocks[i] = strings.Join(lines[w[0]:w[1]], "\n")
	}

	return truncateKeepingTail(strings.Join(blocks, "\n...\n"), maxChars)
}

// mergeMatchWindows expands each matched line index into a
// [idx-context, idx+context+1) window clamped to [0, total), then merges
// overlapping/adjacent windows so a run of nearby failure lines (e.g.
// several lint findings in the same file, or a failure marker plus its
// trailing summary line) collapses into one contiguous block instead of
// duplicating their shared context. matched must be in ascending order,
// which the single top-to-bottom scan in extractFailureExcerpt guarantees.
func mergeMatchWindows(matched []int, total, context int) [][2]int {
	windows := make([][2]int, len(matched))
	for i, idx := range matched {
		start := idx - context
		if start < 0 {
			start = 0
		}
		end := idx + context + 1
		if end > total {
			end = total
		}
		windows[i] = [2]int{start, end}
	}

	merged := windows[:1]
	for _, w := range windows[1:] {
		last := &merged[len(merged)-1]
		if w[0] <= last[1] {
			if w[1] > last[1] {
				last[1] = w[1]
			}
			continue
		}
		merged = append(merged, w)
	}
	return merged
}

// truncateKeepingTail caps s to maxChars while preserving both ends: the
// head (where the failure marker and its lead-in context live) and the tail
// (where the trailing `FAIL <pkg>` summary lives). A naive head-only cut can
// silently drop the summary line on a large panic/stack-trace dump that
// exceeds maxChars on its own.
//
// GH-4844: maxChars is a byte budget (staying under GitHub's issue-body
// limit is what matters, not rune count), so cuts still cap by bytes — but
// both cut points are snapped to the nearest UTF-8 rune boundary so a
// multi-byte rune (e.g. in a non-ASCII test failure message) is never split
// in half, which would corrupt it into replacement-character garbage. Both
// snaps only ever shrink the kept slice, so the byte cap is never exceeded.
func truncateKeepingTail(s string, maxChars int) string {
	if len(s) <= maxChars {
		return s
	}
	const marker = "\n... (truncated) ...\n"
	budget := maxChars - len(marker)
	if budget <= 0 {
		return s[:runeSafeHeadLen(s, maxChars)] + "\n... (truncated)"
	}
	headLen := runeSafeHeadLen(s, budget*7/10)
	tailStart := runeSafeTailStart(s, len(s)-(budget-headLen))
	return s[:headLen] + marker + s[tailStart:]
}

// runeSafeHeadLen returns the largest index <= n (clamped to len(s)) that
// lies on a UTF-8 rune boundary within s, so s[:idx] never splits a
// multi-byte rune.
func runeSafeHeadLen(s string, n int) int {
	if n >= len(s) {
		return len(s)
	}
	if n < 0 {
		n = 0
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return n
}

// runeSafeTailStart returns the smallest index >= n (clamped to len(s))
// that lies on a UTF-8 rune boundary within s, so s[idx:] never splits a
// multi-byte rune.
func runeSafeTailStart(s string, n int) int {
	if n <= 0 {
		return 0
	}
	if n > len(s) {
		n = len(s)
	}
	for n < len(s) && !utf8.RuneStart(s[n]) {
		n++
	}
	return n
}

// FeedbackLoop creates issues when CI fails or bugs are detected.
// It closes the autonomous loop by automatically creating fix issues
// that Pilot can pick up and execute.
type FeedbackLoop struct {
	ghClient         *github.Client
	owner            string
	repo             string
	issueLabels      []string
	learningLoop     *memory.LearningLoop // GH-1979: optional, annotates issues with known patterns
	stateStore       *StateStore          // GH-4307: optional, dedups fix-issue creation across retries/daemons
	alertsEngine     alertSink            // GH-4842: optional, observes owner-death (dead designated fix issue) events
	borrowedBranches BorrowedBranchLookup // GH-5927: optional, a dead fix issue's borrowed-branch entry is dropped
	log              *slog.Logger
}

// NewFeedbackLoop creates a feedback loop for automatic issue creation.
func NewFeedbackLoop(ghClient *github.Client, owner, repo string, cfg *Config) *FeedbackLoop {
	return &FeedbackLoop{
		ghClient:    ghClient,
		owner:       owner,
		repo:        repo,
		issueLabels: cfg.IssueLabels,
		log:         slog.Default().With("component", "feedback-loop"),
	}
}

// SetLearningLoop injects a learning loop for pattern annotation in fix issues.
func (f *FeedbackLoop) SetLearningLoop(ll *memory.LearningLoop) {
	f.learningLoop = ll
}

// SetStateStore injects the persistent state store used to dedup fix-issue
// creation. Optional: without it, CreateFailureIssue never checks for an
// existing claim and always creates a new issue (pre-GH-4307 behavior).
func (f *FeedbackLoop) SetStateStore(store *StateStore) {
	f.stateStore = store
}

// SetAlertsEngine wires an alert sink so owner-death events discovered via
// the dedup open-state check (GH-4842) are observable, not just logged.
func (f *FeedbackLoop) SetAlertsEngine(engine alertSink) {
	f.alertsEngine = engine
}

// SetBorrowedBranchLookup wires the borrowed-branch registry so a fix issue
// found dead (closed without shipping, or parked for clarification) stops
// owning its branch — GH-5927. Optional: nil keeps adoption-time cleanup as
// the only line of defence.
func (f *FeedbackLoop) SetBorrowedBranchLookup(lookup BorrowedBranchLookup) {
	f.borrowedBranches = lookup
}

// forgetBorrowedBranch drops the registry entry of fix issue n, if wired.
func (f *FeedbackLoop) forgetBorrowedBranch(n int) {
	if f.borrowedBranches == nil || n <= 0 {
		return
	}
	f.borrowedBranches.ForgetBorrowedBranch(fmt.Sprintf("GH-%d", n))
}

// spawnedFixDedupKey identifies one failure signal for idempotent fix-issue
// creation: same PR, same failure type, same set of failed checks. Checks
// are sorted before joining so check-order jitter across API calls can't
// split one real failure into two dedup keys (GH-4307).
func spawnedFixDedupKey(prNumber int, failureType FailureType, failedChecks []string) string {
	sorted := append([]string(nil), failedChecks...)
	sort.Strings(sorted)
	return fmt.Sprintf("fix:pr%d:%s:%s", prNumber, failureType, strings.Join(sorted, ","))
}

// FailureType categorizes the type of failure that occurred.
type FailureType string

const (
	// FailureCIPreMerge indicates CI failed before the PR was merged.
	FailureCIPreMerge FailureType = "ci_pre_merge"
	// FailureCIPostMerge indicates CI failed after the PR was merged to main.
	FailureCIPostMerge FailureType = "ci_post_merge"
	// FailureMerge indicates the PR could not be merged due to conflicts.
	FailureMerge FailureType = "merge_conflict"
	// FailureDeployment indicates deployment failed after merge.
	FailureDeployment FailureType = "deployment"
	// FailureReviewRequested indicates a human reviewer requested changes on the PR.
	FailureReviewRequested FailureType = "review_requested"
)

// CreateFailureIssue creates a GitHub issue for a CI/deployment failure.
// The iteration parameter tracks how many CI fix attempts have been chained
// (0 = original PR, 1 = first fix, etc.). It is embedded in autopilot-meta
// so downstream fix issues can inherit and increment the counter.
// Returns the issue number on success.
func (f *FeedbackLoop) CreateFailureIssue(ctx context.Context, prState *PRState, failureType FailureType, failedChecks []string, logs string, iteration int) (int, error) {
	// CI logs and check names are attacker-controllable (test-failure
	// output, assertion messages, diff content). Strip invisible Unicode
	// format characters before embedding into the fix-issue body so an
	// adversarial test-failure payload cannot re-enter Pilot via the
	// GitHub poller and inject instructions into the next execution.
	var logsStripped, checksStripped int
	logs, logsStripped = text.SanitizeUntrusted(logs)
	for i := range failedChecks {
		var n int
		failedChecks[i], n = text.SanitizeUntrusted(failedChecks[i])
		checksStripped += n
	}
	if logsStripped+checksStripped > 0 {
		f.log.Warn("invisible_unicode_stripped",
			slog.String("source", "feedback_loop"),
			slog.Int("logs_stripped", logsStripped),
			slog.Int("checks_stripped", checksStripped),
		)
	}

	// GH-4307: dedup guard — a re-tick, a release-scan re-discovery, or a
	// second daemon observing the same failure signal must not mint a second
	// fix issue for it. The claim lives in the shared SQLite store so it
	// holds even across process boundaries.
	var dedupRepo, dedupKey string
	var ownFailureClaim bool
	if f.stateStore != nil {
		dedupRepo = f.owner + "/" + f.repo
		dedupKey = spawnedFixDedupKey(prState.PRNumber, failureType, failedChecks)
		claimed, claimErr := f.stateStore.ClaimSpawnedFix(dedupRepo, dedupKey)
		if claimErr != nil {
			f.log.Warn("spawned-fix dedup check failed, proceeding without guard",
				"pr", prState.PRNumber, "error", claimErr)
		} else if !claimed {
			existing, lookupErr := f.stateStore.GetSpawnedFixIssue(dedupRepo, dedupKey)
			switch {
			case lookupErr != nil:
				f.log.Warn("duplicate fix-issue creation suppressed but issue lookup failed",
					"pr", prState.PRNumber, "failure", failureType, "error", lookupErr)
				return existing, nil
			case existing <= 0:
				return existing, nil
			default:
				// GH-4842: verify the previously-designated fix issue is
				// still a live owner before handing it back out. A fix
				// issue that closed without ever shipping is dead — it
				// must never be re-designated as the recovery owner via
				// dedup; fall through and mint a replacement instead.
				existingIssue, err := f.ghClient.GetIssue(ctx, f.owner, f.repo, existing)
				if err == nil {
					// GH-5937: any observation of the fix issue closed or
					// unlabeled drops its borrowed-branch entry, not only the
					// replace-it branch below.
					forgetBorrowedBranchIfDead(f.borrowedBranches, existingIssue)
				}
				health := classifyOwnerHealth(existingIssue)
				switch {
				case err != nil:
					f.log.Warn("owner-health check failed, returning existing fix issue unverified",
						"pr", prState.PRNumber, "failure", failureType, "existing_issue", existing, "error", err)
					return existing, nil
				case health != ownerDead:
					f.log.Info("duplicate fix-issue creation suppressed",
						"pr", prState.PRNumber, "failure", failureType, "existing_issue", existing)
					return existing, nil
				case existingIssue.State != github.StateClosed:
					// GH-4860 D2: open + pilot-needs-clarification reads as
					// ownerDead (it will never ship) but is NOT abandoned —
					// it's the documented-resumable preflight-decline state
					// (notifier.go, epic.go). A transient ClosePullRequest
					// failure or crash-before-close can re-enter this create
					// path while a human is mid-clarification; minting a
					// replacement here would move the claim, leave the
					// declined issue open as a zombie, and — once the human
					// removes the label — dispatch BOTH issues against the
					// same branch: meta, clobbering each other. Reuse
					// instead: hand back the existing (still-resumable)
					// owner, leave the claim row untouched, fire no alert.
					f.log.Info("existing owner open + needs-clarification (resumable) — reusing, not replacing",
						"pr", prState.PRNumber, "failure", failureType, "existing_issue", existing)
					return existing, nil
				}
				f.log.Warn("designated fix issue is dead (closed without shipping) — minting a replacement",
					"pr", prState.PRNumber, "failure", failureType, "dead_issue", existing)
				f.fireOwnerDeathAlert(existing, fmt.Sprintf("fix issue #%d closed without shipping, replacing via dedup path", existing), "replaced")
				// GH-5927: a dead fix issue must not keep its borrowed branch,
				// or a PR reopened on that branch is adopted under it.
				f.forgetBorrowedBranch(existing)
				// fall through: dedupKey stays set so RecordSpawnedFixIssue
				// below overwrites this dead issue's row with the replacement.
			}
		} else {
			ownFailureClaim = true
		}
	}

	title := f.generateTitle(prState, failureType)

	// GH-4309: belt-and-suspenders — the SQLite claim above cannot see a
	// dedup row lost to a fresh clone, a restored backup, or a wiped store.
	// Before minting a new issue, search GitHub directly for an open issue
	// with this exact title and the pilot label(s); if one already exists,
	// suppress creation and backfill the store claim so future ticks don't
	// repeat this search.
	//
	// GH-6125: a post-merge failure additionally matches by the failing
	// workflow run — two PRs merged seconds apart share one red run, and their
	// titles (which carry the PR number) never collide.
	var runIDs []string
	if failureType == FailureCIPostMerge {
		runIDs = extractWorkflowRunIDs(logs)
	}
	if existingNum, byRun, found, searchErr := f.findExistingFixIssueMatch(ctx, title, runIDs); searchErr != nil {
		f.log.Warn("existing fix-issue search failed, proceeding with creation",
			"pr", prState.PRNumber, "failure", failureType, "error", searchErr)
	} else if found {
		f.log.Info("existing fix issue found via GitHub search, suppressing duplicate creation",
			"issue", existingNum, "pr", prState.PRNumber, "failure", failureType)
		if byRun != "" {
			comment := fmt.Sprintf("also attributed to PR #%d, run %s", prState.PRNumber, byRun)
			if _, cErr := f.ghClient.AddComment(ctx, f.owner, f.repo, existingNum, comment); cErr != nil {
				f.log.Warn("failed to comment run attribution on existing fix issue",
					"issue", existingNum, "pr", prState.PRNumber, "run", byRun, "error", cErr)
			}
		}
		if dedupKey != "" {
			if recErr := f.stateStore.RecordSpawnedFixIssue(dedupRepo, dedupKey, existingNum); recErr != nil {
				f.log.Warn("failed to backfill spawned fix issue number from GitHub search",
					"issue", existingNum, "error", recErr)
			}
		}
		return existingNum, nil
	}

	// GH-1979: Surface known patterns to annotate the fix issue body.
	var knownPatterns []*memory.CrossPattern
	if f.learningLoop != nil {
		projectPath := f.owner + "/" + f.repo
		patterns, err := f.learningLoop.SurfaceHighValuePatterns(ctx, projectPath)
		if err != nil {
			f.log.Warn("failed to surface patterns for fix issue", "error", err)
		} else {
			knownPatterns = patterns
		}
	}

	body := f.generateBody(ctx, prState, failureType, failedChecks, logs, iteration, knownPatterns)

	// AllowAllIssueRepos: FeedbackLoop's owner/repo are set from explicit config at
	// construction, so they're already constrained to a configured project. The
	// explicit sentinel encodes that intent (vs a nil-means-skip default). TASK-286 / GH-3027 / TASK-347.
	issue, err := ghissue.CreatePilotIssue(ctx, f.ghClient, ghissue.AllowAllIssueRepos(), f.owner, f.repo, title, body, f.issueLabels)
	if err != nil {
		// GH-4860 N1: mirror CreateReviewIssue's claim release (GH-4856,
		// feedback_loop.go ~679) — without this, a transient create error on
		// the CI path leaves the claim row surviving with issue_number=0
		// forever (RecordSpawnedFixIssue below is only reached on the
		// success path), so every future attempt for this PR hits the
		// dedup-hit "existing <= 0: return existing, nil" branch and
		// permanently escalates per the GH-4459 guard, with no way to ever
		// record a real issue number. Only release a claim this call
		// actually took — a claim-check failure above (proceeding without
		// the guard) never took one.
		if ownFailureClaim {
			if relErr := f.stateStore.ReleaseSpawnedFix(dedupRepo, dedupKey); relErr != nil {
				f.log.Warn("failed to release spawned fix claim after create failure",
					"pr", prState.PRNumber, "failure", failureType, "error", relErr)
			}
		}
		return 0, fmt.Errorf("failed to create issue: %w", err)
	}

	if dedupKey != "" {
		if recErr := f.stateStore.RecordSpawnedFixIssue(dedupRepo, dedupKey, issue.Number); recErr != nil {
			f.log.Warn("failed to record spawned fix issue number", "issue", issue.Number, "error", recErr)
		}
	}

	f.log.Info("created fix issue",
		"issue", issue.Number,
		"pr", prState.PRNumber,
		"failure", failureType,
	)

	return issue.Number, nil
}

// postMergeReviewIssueTitle is the title of the follow-up issue for a
// REQUEST-CHANGES post-merge review of prNumber.
//
// Decision: ghissue.CreatePilotIssue rejects titles that do not match
// conventional-commits, and an issue Pilot cannot validate is parked as
// pilot-blocked (GH-2402). The type prefix therefore has to lead, so the PR
// number leads the scope instead: "fix(#5861): ...". The number keeps the
// title unique per PR, which is what the exact-title dedup in
// findExistingFixIssue needs.
//
// GH-5927: the title also names the issue the review judged the PR against, so
// a review run against the wrong issue is visible at a glance in the issue
// list instead of only in the body.
func postMergeReviewIssueTitle(prNumber, issueNumber int) string {
	return fmt.Sprintf("fix(#%d): address defects found by post-merge review against issue #%d", prNumber, issueNumber)
}

// CreatePostMergeReviewIssue files the follow-up issue for a REQUEST-CHANGES
// post-merge review (GH-5861) and returns its number. It carries the
// configured issue labels plus post-merge-review and no-decompose
// (each added once). An open issue with the same
// title already existing (a repeat for the same PR) is reused, not duplicated.
// The merged PR itself is never touched.
func (f *FeedbackLoop) CreatePostMergeReviewIssue(ctx context.Context, prNumber int, prURL string, issueNumber int, review *executor.PostMergeReview) (int, error) {
	title := postMergeReviewIssueTitle(prNumber, issueNumber)

	if existing, found, err := f.findExistingFixIssue(ctx, title); err != nil {
		f.log.Warn("existing post-merge review issue search failed, proceeding with creation",
			"pr", prNumber, "error", err)
	} else if found {
		f.log.Info("post-merge review issue already open, suppressing duplicate",
			"issue", existing, "pr", prNumber)
		return existing, nil
	}

	var head strings.Builder
	head.WriteString("## Context\n\n")
	fmt.Fprintf(&head, "A post-merge review of PR #%d (%s), which implemented issue #%d, returned REQUEST-CHANGES. The PR is already merged; fix the defects below on a new PR.\n\n", prNumber, prURL, issueNumber)
	head.WriteString("## Defects\n\n")

	var tail strings.Builder
	// Decision: Notes are backtick-free for the same reason as the defects —
	// the base-presence gate scans backtick spans over the whole issue body,
	// and a counterpart path in another repository would park the issue.
	if notes := plainPostMergeField(review.Notes, maxPostMergeNotesChars); notes != "" {
		tail.WriteString("\n## Reviewer Notes\n\n")
		tail.WriteString(notes)
		tail.WriteString("\n")
	}
	tail.WriteString("\n## Acceptance Criteria\n\n")
	tail.WriteString("- [ ] Each defect above is fixed, or shown to be a false positive with evidence in the PR body\n")
	tail.WriteString("- [ ] Tests for each fixed defect exercise the real adapter or counterpart, not a mock of it\n")
	tail.WriteString("\n## Refs\n\n")
	fmt.Fprintf(&tail, "- PR #%d: %s\n- Issue #%d\n", prNumber, prURL, issueNumber)

	// Only [blocking] defects become work: minor ones stay in the PR comment.
	// Decision (GH-5991): the Defects section is cut to what is left of the body
	// budget after the sections around it, so the cut never drops the Acceptance
	// Criteria and Refs that follow it, and never leaves a details block open.
	defects := cutPostMergeDefects(formatPostMergeIssueDefects(review.BlockingDefects()),
		maxPostMergeIssueBodyChars-head.Len()-tail.Len())
	body := head.String() + defects + tail.String()

	labels := append([]string(nil), f.issueLabels...)
	for _, extra := range []string{postMergeReviewLabel, postMergeReviewNoDecomposeLabel} {
		if !slices.Contains(labels, extra) {
			labels = append(labels, extra)
		}
	}

	// Safety net only: the sections above are bounded already, so this cut is
	// not expected to fire. GitHub's body limit is 65536.
	body = executor.CutAtBoundary(body, maxPostMergeIssueHardChars)
	issue, err := ghissue.CreatePilotIssue(ctx, f.ghClient, ghissue.AllowAllIssueRepos(), f.owner, f.repo, title, body, labels)
	if err != nil {
		return 0, fmt.Errorf("failed to create issue: %w", err)
	}
	f.log.Info("created post-merge review issue", "issue", issue.Number, "pr", prNumber)
	return issue.Number, nil
}

// postMergeMinorsIssueTitle is the title of the batched minors follow-up issue
// for a post-merge review of prNumber. It is unique per PR, so the exact-title
// dedup in findExistingFixIssue suppresses a second filing for the same PR.
func postMergeMinorsIssueTitle(prNumber, issueNumber int) string {
	return fmt.Sprintf("fix(review): post-merge minors from PR #%d for issue #%d", prNumber, issueNumber)
}

// maxPostMergeMinorAcceptanceCmds bounds the go test bullets in a minors issue.
const maxPostMergeMinorAcceptanceCmds = 4

// minorGoPackageDir returns the Go package directory with a trailing slash for
// a kept location ("internal/quality/runner.go:356" -> "./internal/quality/"),
// or "" when the location is not a .go file.
func minorGoPackageDir(location string) string {
	path, _, _ := strings.Cut(strings.TrimSpace(location), ":")
	if !strings.HasSuffix(path, ".go") {
		return ""
	}
	return "./" + path[:strings.LastIndex(path, "/")+1]
}

// minorOneLine renders a model-derived field as one backtick-free line, bounded
// and without a trailing period (the template adds its own).
func minorOneLine(s string) string {
	s = plainPostMergeField(s, maxPostMergeFieldChars)
	return strings.TrimRight(strings.Join(strings.Fields(s), " "), ".")
}

// splitMinorLocation turns a location into a plain-text path and a "line N"
// suffix; the path is never backticked and never joined to its line with a colon.
func splitMinorLocation(location string) string {
	path, line, ok := strings.Cut(strings.TrimSpace(location), ":")
	if ok && line != "" {
		return path + " line " + line
	}
	return path
}

// CreatePostMergeMinorsIssue files one batched follow-up issue for the filtered
// [minor] defects of an APPROVE-WITH-NOTES post-merge review (GH-6007) and
// returns its number. The body follows the issue-authoring SOP: H2 sections
// Context, Implementation, Acceptance, Out of scope, Refs; paths in plain text
// (a backticked path:line would be read by the dispatcher's referenced-path gate
// as a missing prerequisite); the only inline code spans are the allowlisted
// go test commands of the Acceptance bullets. An open issue with the same title
// (a repeat for the same PR) is reused, not duplicated.
func (f *FeedbackLoop) CreatePostMergeMinorsIssue(ctx context.Context, prNumber int, prURL string, issueNumber int, kept, dropped []executor.PostMergeDefect) (int, error) {
	title := postMergeMinorsIssueTitle(prNumber, issueNumber)

	if existing, found, err := f.findExistingFixIssue(ctx, title); err != nil {
		f.log.Warn("existing post-merge minors issue search failed, proceeding with creation",
			"pr", prNumber, "error", err)
	} else if found {
		f.log.Info("post-merge minors issue already open, suppressing duplicate",
			"issue", existing, "pr", prNumber)
		return existing, nil
	}

	var head strings.Builder
	head.WriteString("## Context\n\n")
	fmt.Fprintf(&head, "The post-merge review of PR #%d (merge of #%d) returned APPROVE-WITH-NOTES with %d minor defects; %d pass the filing filter and are listed under Implementation. Fix only the listed items; each names the file and line as the reviewer saw them at the merge commit. Review: %s\n\n",
		prNumber, issueNumber, len(kept)+len(dropped), len(kept), prURL)
	head.WriteString("## Implementation\n\n")

	var items strings.Builder
	for i, d := range kept {
		fmt.Fprintf(&items, "%d. %s", i+1, plainPostMergeField(splitMinorLocation(d.Location), maxPostMergeLocationChars))
		if claim := minorOneLine(d.Claim); claim != "" {
			fmt.Fprintf(&items, " — %s", claim)
		}
		items.WriteString(".")
		if ev := minorOneLine(d.Evidence); ev != "" {
			fmt.Fprintf(&items, " Evidence: %s.", ev)
		}
		items.WriteString("\n")
	}

	var tail strings.Builder
	tail.WriteString("\nAdd one test per item that fails without the change; put a comment `// mutation pin: <item summary> -> this test fails` directly above each test.\n")
	tail.WriteString("\n## Acceptance\n\n")
	var dirs []string
	for _, d := range kept {
		if dir := minorGoPackageDir(d.Location); dir != "" && !slices.Contains(dirs, dir) && len(dirs) < maxPostMergeMinorAcceptanceCmds {
			dirs = append(dirs, dir)
		}
	}
	for _, dir := range dirs {
		fmt.Fprintf(&tail, "- `go test -race %s` passes; paste the output into the PR body.\n", dir)
	}
	tail.WriteString("- Each listed item has a test with a `mutation pin:` comment above it in the test file.\n")
	tail.WriteString("\n## Out of scope\n\n")
	for i, d := range dropped {
		if i == maxPostMergeDefects {
			fmt.Fprintf(&tail, "… %d more dropped defects omitted\n", len(dropped)-maxPostMergeDefects)
			break
		}
		fmt.Fprintf(&tail, "%s — %s (dropped: %s)\n", plainPostMergeField(splitMinorLocation(d.Location), maxPostMergeLocationChars),
			minorOneLine(d.Claim), minorDropReason(d))
	}
	tail.WriteString("No change to any file not named above.\n")
	tail.WriteString("\n## Refs\n\n")
	fmt.Fprintf(&tail, "- %s\n- Issue #%d\n", prURL, issueNumber)

	// The Implementation list is cut first so the sections after it survive.
	list := cutPostMergeDefects(items.String(), maxPostMergeIssueBodyChars-head.Len()-tail.Len())
	body := head.String() + list + tail.String()

	labels := append([]string(nil), f.issueLabels...)
	for _, extra := range []string{postMergeReviewLabel, postMergeReviewNoDecomposeLabel, postMergeReviewMinorLabel} {
		if !slices.Contains(labels, extra) {
			labels = append(labels, extra)
		}
	}

	body = executor.CutAtBoundary(body, maxPostMergeIssueHardChars)
	issue, err := ghissue.CreatePilotIssue(ctx, f.ghClient, ghissue.AllowAllIssueRepos(), f.owner, f.repo, title, body, labels)
	if err != nil {
		return 0, fmt.Errorf("failed to create issue: %w", err)
	}
	f.log.Info("created post-merge minors issue", "issue", issue.Number, "pr", prNumber)
	return issue.Number, nil
}

// workflowRunIDRe captures the run id of an "actions/runs/<id>" path in a
// check-run permalink (GH-6125).
var workflowRunIDRe = regexp.MustCompile(`actions/runs/(\d+)`)

// extractWorkflowRunIDs returns the distinct workflow run ids named by the
// "Full log: <url>" permalinks in logs, in first-seen order.
func extractWorkflowRunIDs(logs string) []string {
	var ids []string
	for _, m := range workflowRunIDRe.FindAllStringSubmatch(logs, -1) {
		if !slices.Contains(ids, m[1]) {
			ids = append(ids, m[1])
		}
	}
	return ids
}

// findExistingFixIssue searches open issues carrying every configured pilot
// label for an exact title match, or (GH-6125) for a body naming the same
// "actions/runs/<id>" path as any of runIDs. It's the GitHub-side complement
// to the SQLite dedup claim in CreateFailureIssue: a store row can be lost
// (fresh clone, restored backup, wiped DB) while the issue it was tracking is
// still open on GitHub.
func (f *FeedbackLoop) findExistingFixIssue(ctx context.Context, title string, runIDs ...string) (int, bool, error) {
	num, _, found, err := f.findExistingFixIssueMatch(ctx, title, runIDs)
	return num, found, err
}

// findExistingFixIssueMatch is findExistingFixIssue that also reports the run
// id that matched when the hit came from the run-permalink match rather than
// the title (byRun == "" on a title match). A title match wins over a run
// match anywhere in the list.
func (f *FeedbackLoop) findExistingFixIssueMatch(ctx context.Context, title string, runIDs []string) (num int, byRun string, found bool, err error) {
	issues, err := f.ghClient.ListIssues(ctx, f.owner, f.repo, &github.ListIssuesOptions{
		Labels: f.issueLabels,
		State:  github.StateOpen,
	})
	if err != nil {
		return 0, "", false, err
	}
	for _, issue := range issues {
		if issue.Title == title {
			return issue.Number, "", true, nil
		}
	}
	for _, issue := range issues {
		for _, id := range runIDs {
			if bodyNamesWorkflowRun(issue.Body, id) {
				return issue.Number, id, true, nil
			}
		}
	}
	return 0, "", false, nil
}

// bodyNamesWorkflowRun reports whether body contains the path
// "actions/runs/<id>" with a non-digit (or end of text) after the id, so run
// 123 never matches run 1234.
func bodyNamesWorkflowRun(body, id string) bool {
	needle := "actions/runs/" + id
	for rest := body; ; {
		i := strings.Index(rest, needle)
		if i < 0 {
			return false
		}
		rest = rest[i+len(needle):]
		if rest == "" || rest[0] < '0' || rest[0] > '9' {
			return true
		}
	}
}

// generateTitle creates an issue title based on the failure type.
// Titles follow conventional-commits format so Pilot's title validator accepts them.
func (f *FeedbackLoop) generateTitle(prState *PRState, failureType FailureType) string {
	switch failureType {
	case FailureCIPreMerge:
		return fmt.Sprintf("fix(ci): resolve CI failure from PR #%d", prState.PRNumber)
	case FailureCIPostMerge:
		return fmt.Sprintf("fix(ci): resolve post-merge CI failure from PR #%d", prState.PRNumber)
	case FailureMerge:
		return fmt.Sprintf("fix(merge): resolve merge conflict for PR #%d", prState.PRNumber)
	case FailureDeployment:
		return fmt.Sprintf("fix(deploy): resolve deployment failure from PR #%d", prState.PRNumber)
	case FailureReviewRequested:
		return fmt.Sprintf("fix(review): address review feedback on PR #%d", prState.PRNumber)
	default:
		return fmt.Sprintf("fix(autopilot): resolve issue from PR #%d", prState.PRNumber)
	}
}

// ciFixDecisionTask is the Task text of a CI-fix issue (GH-6182): it states
// that the PR's change stands and that either side of a failing test may be
// what has to change, which the pre-flight judge otherwise reads as an
// unanswered "tests or implementation?" question (#6155, #6167).
const ciFixDecisionTask = "The PR's change is the intended one. First decide per failing test whether the test is stale " +
	"(asserts behaviour the PR removed) or the change is wrong; port stale tests, fix wrong code; say which in the PR body. " +
	"Run tests locally before committing."

// maxListedFailingTests caps the `## Failing tests` list.
const maxListedFailingTests = 60

// failingTestsFromLogs returns the failing tests carried by logs: parsed from
// the block GetFailedCheckExcerpts embeds when logs is a step-excerpt bundle,
// else extracted from the raw log text itself.
func failingTestsFromLogs(logs string) []FailingTest {
	if bundle, ok := strings.CutPrefix(logs, ciExcerptSentinel); ok {
		tests, _ := splitFailingTestsBlock(bundle)
		return tests
	}
	return extractFailingTests(logs)
}

func writeFailingTests(sb *strings.Builder, tests []FailingTest) {
	if len(tests) == 0 {
		return
	}
	sb.WriteString("## Failing tests\n\n")
	for i, t := range tests {
		if i == maxListedFailingTests {
			fmt.Fprintf(sb, "- … and %d more (see the CI log)\n", len(tests)-i)
			break
		}
		if t.Assertion != "" {
			fmt.Fprintf(sb, "- `%s` — `%s`\n", t.Name, t.Assertion)
		} else {
			fmt.Fprintf(sb, "- `%s`\n", t.Name)
		}
	}
	sb.WriteString("\n")
}

// generateBody creates a detailed issue body with context for Pilot.
func (f *FeedbackLoop) generateBody(ctx context.Context, prState *PRState, failureType FailureType, failedChecks []string, logs string, iteration int, knownPatterns []*memory.CrossPattern) string {
	var sb strings.Builder

	sb.WriteString("# Autopilot: Auto-Generated Fix Request\n\n")

	// Context section
	sb.WriteString("## Context\n\n")
	fmt.Fprintf(&sb, "- **Original PR**: #%d\n", prState.PRNumber)
	if prState.IssueNumber > 0 {
		fmt.Fprintf(&sb, "- **Original Issue**: #%d\n", prState.IssueNumber)
	}
	fmt.Fprintf(&sb, "- **Failure Type**: %s\n", failureType)
	if len(prState.HeadSHA) >= 7 {
		fmt.Fprintf(&sb, "- **SHA**: %s\n", prState.HeadSHA[:7])
	}
	if prState.BranchName != "" {
		fmt.Fprintf(&sb, "- **Branch**: %s\n", prState.BranchName)
	}
	sb.WriteString("\n")

	// Failed checks section
	if len(failedChecks) > 0 {
		sb.WriteString("## Failed Checks\n\n")
		for _, check := range failedChecks {
			fmt.Fprintf(&sb, "- [ ] %s\n", check)
		}
		sb.WriteString("\n")
	}

	// GH-6182: name every failing test from the full log, above the
	// (budget-truncated) excerpt, so the fix session sees all of them.
	if failureType == FailureCIPreMerge || failureType == FailureCIPostMerge {
		writeFailingTests(&sb, failingTestsFromLogs(logs))
	}

	// Error logs section in collapsible details block (GH-1567)
	if logs != "" {
		sb.WriteString("<details><summary>CI Error Logs</summary>\n\n")
		sb.WriteString("```\n")
		if bundle, ok := strings.CutPrefix(logs, ciExcerptSentinel); ok {
			_, bundle = splitFailingTestsBlock(bundle)
			// GH-4460: logs is already a pre-assembled, budget-capped bundle
			// of per-check failing-step excerpts (CIMonitor.GetFailedCheckExcerpts).
			// Re-running the single-blob marker search below would misfire —
			// there's no top-level --- FAIL:/panic: marker in a multi-check
			// bundle — and its last-N-lines fallback would clobber earlier
			// checks' excerpts.
			//
			// GH-4844: this cut must reuse the same failedCheckExcerptBudgetChars
			// (12000) that AssembleFailureExcerptsBody used, not the smaller
			// maxCIErrorExcerptChars (4000) meant for the single-blob path below.
			// Assembly already keeps each check's excerpt intact within that
			// 12000-char budget; re-truncating to 4000 here blind-cut straight
			// through the middle of a multi-check bundle, silently dropping
			// whichever checks' excerpts landed past that point — the exact
			// failure mode GH-4825 fixed for the single-blob path. With matching
			// budgets, this call is a true no-op except in the rare case where
			// AssembleFailureExcerptsBody's per-excerpt minimum floor
			// (minTailBudget) pushed the assembled bundle slightly over budget.
			sb.WriteString(truncateKeepingTail(bundle, failedCheckExcerptBudgetChars))
		} else {
			sb.WriteString(extractFailureExcerpt(logs, maxCIErrorExcerptChars))
		}
		sb.WriteString("\n```\n\n")
		sb.WriteString("</details>\n\n")
	}

	// GH-1979: Known patterns section — helps Pilot avoid past mistakes.
	if len(knownPatterns) > 0 {
		sb.WriteString("## Known Patterns\n\n")
		sb.WriteString("These patterns have been learned from previous failures in this project:\n\n")
		for _, p := range knownPatterns {
			fmt.Fprintf(&sb, "- **%s** (confidence: %.0f%%): %s\n", p.Title, p.Confidence*100, p.Description)
		}
		sb.WriteString("\n")
	}

	// Task instructions for Pilot
	sb.WriteString("## Task\n\n")
	switch failureType {
	case FailureCIPreMerge:
		sb.WriteString(ciFixDecisionTask + "\n")
	case FailureCIPostMerge:
		sb.WriteString("The PR was merged but CI failed afterward. Investigate and fix.\n\n")
		sb.WriteString(ciFixDecisionTask + "\n")
	case FailureMerge:
		sb.WriteString("Resolve the merge conflicts and ensure the changes integrate properly.\n")
	case FailureDeployment:
		sb.WriteString("The deployment failed. Check logs and fix the deployment issue.\n")
	case FailureReviewRequested:
		sb.WriteString("A reviewer requested changes on this PR. Address the feedback in the review comments above.\n")
	default:
		sb.WriteString("Investigate and fix the issue described above.\n")
	}

	// GH-5336: do NOT emit "Depends on: #<original>" here. The original issue
	// stays OPEN (labeled pilot-superseded, never closed — see
	// notifyExternalClose around controller.go:3402) once this fix issue
	// takes over, and the SDK poller's hasPendingDependencies treats any
	// "Depends on:" line as an unmet-dependency gate against whatever it
	// names, open or not. That combination permanently blocked this very fix
	// issue from ever dispatching (#5321→#5322, #5324→#5325, silent for 2+
	// hours on 2026-09-06 until the originals were closed by hand). The
	// source issue number is instead carried in the autopilot-meta comment
	// below (source:N), which the poller does not parse as a dependency —
	// owner_death.go's parseFixIssueSource reads it from there.

	writeClosesOriginal(&sb, prState, failureType, f.chainRootToClose(ctx, prState, failureType))

	sb.WriteString("\n---\n*This issue was auto-generated by Pilot autopilot.*\n")

	// Machine-readable metadata for poller to parse original branch and PR number.
	// GH-1267: Include pr:N so fix sessions can use --from-pr for context resumption.
	// GH-1566: Include iteration:N to track CI fix cascade depth and enforce limits.
	// GH-5336: Include source:N (the original issue this fix supersedes) so
	// owner-death tracking can still trace this fix issue back to its source
	// without a "Depends on:" line.
	//
	// GH-5564: a post-merge failure's PR is by definition already merged and
	// its branch deleted, so the footer carries ONLY iteration:N (cascade
	// cap) and source:M (owner-death tracing) — never branch:/pr:/sha:.
	// resolveAutopilotFixBranch keys purely on branch: and cannot tell
	// post-merge from pre-merge, so emitting it here made the fix task
	// borrow the merged branch and short-circuit as "already merged"
	// without Claude ever running. A footer without branch: yields the
	// default pilot/GH-<fix> branch from main. Emitted regardless of
	// BranchName because the cascade cap reads iteration: from the body.
	if failureType == FailureCIPostMerge {
		fmt.Fprintf(&sb, "\n<!-- autopilot-meta %s -->\n", postMergeMetaFields(prState, iteration))
	} else if prState.BranchName != "" {
		fmt.Fprintf(&sb, "\n<!-- autopilot-meta %s -->\n", autopilotMetaFields(prState, iteration))
	}

	return sb.String()
}

// writeClosesOriginal appends a bare "Closes #<original issue>" line to a
// pre-merge fix/revision issue body. GH-5741: the fix issue takes over the
// original task's work, so the fix PR must close the original on merge too —
// otherwise the original stays open and re-pickable. The executor lifts a
// bare line-anchored "Closes #N" from the task description into the PR body
// (extraFixesKeyword), which makes GitHub close both issues on merge.
// Post-merge CI and deployment failures are excluded: their origin already
// shipped and was closed by its own merged PR.
//
// GH-6933: the original issue is only one step back. When the original is
// itself a fix issue, chainRoot is the first issue of the chain (see
// chainRootToClose) and gets a second "Closes #N" line, so the merge of a
// later round closes the first ticket too. chainRoot <= 0 writes only the
// line of the original.
func writeClosesOriginal(sb *strings.Builder, prState *PRState, failureType FailureType, chainRoot int) {
	if prState.IssueNumber <= 0 || failureType == FailureCIPostMerge || failureType == FailureDeployment {
		return
	}
	fmt.Fprintf(sb, "\nCloses #%d\n", prState.IssueNumber)
	if chainRoot > 0 && chainRoot != prState.IssueNumber {
		fmt.Fprintf(sb, "Closes #%d\n", chainRoot)
	}
}

// chainRootToClose returns the first issue of the fix chain of the PR's
// issue (GH-6933), or 0 when there is none to add: the failure type writes
// no Closes line, the PR's issue is no fix issue, or the walk failed (logged;
// the body then carries only the line of today).
func (f *FeedbackLoop) chainRootToClose(ctx context.Context, prState *PRState, failureType FailureType) int {
	if prState.IssueNumber <= 0 || failureType == FailureCIPostMerge || failureType == FailureDeployment {
		return 0
	}
	chain := lookupFixChainRoot(ctx, prState.IssueNumber, ghIssueReader(f.ghClient, f.owner, f.repo))
	if !chain.Known {
		if f.ghClient != nil && f.log != nil {
			f.log.Warn("first issue of the fix chain not known — fix issue closes only the direct source",
				"pr", prState.PRNumber, "issue", prState.IssueNumber)
		}
		return 0
	}
	if chain.Root == prState.IssueNumber {
		return 0
	}
	return chain.Root
}

// postMergeMetaFields renders the autopilot-meta field list for post-merge CI
// fix issues: iteration always, source only when the origin issue is known.
// See the GH-5564 note in generateBody for why branch/pr/sha are omitted.
func postMergeMetaFields(prState *PRState, iteration int) string {
	meta := fmt.Sprintf("iteration:%d", iteration)
	if prState.IssueNumber > 0 {
		meta += fmt.Sprintf(" source:%d", prState.IssueNumber)
	}
	return meta
}

// autopilotMetaFields renders the space-separated field list embedded in a
// `<!-- autopilot-meta ... -->` comment, shared by CreateFailureIssue and
// CreateReviewIssue so both fix-issue flavors carry the same recovery
// metadata. branch/pr/iteration are always present (callers only invoke this
// once BranchName is confirmed non-empty); source and sha are included only
// when the corresponding PRState field is populated.
//
// GH-5348: sha:<full commit SHA> is the fix's own belt-and-suspenders on top
// of branch: — pilot-console #275 showed that reusing just the branch name is
// not enough. When the original PR's branch is deleted (e.g. on PR close),
// the executor has no way to recover the original diff from the branch name
// alone; it silently rebuilt the "fix" from main, discarding the real
// commits. The full SHA (not the 7-char prefix already in the human-readable
// Context section above) lets the worktree be recreated from the exact
// original commit — `git fetch origin <sha>` — even with the branch gone.
func autopilotMetaFields(prState *PRState, iteration int) string {
	meta := fmt.Sprintf("branch:%s pr:%d iteration:%d", prState.BranchName, prState.PRNumber, iteration)
	if prState.IssueNumber > 0 {
		meta += fmt.Sprintf(" source:%d", prState.IssueNumber)
	}
	if prState.HeadSHA != "" {
		meta += fmt.Sprintf(" sha:%s", prState.HeadSHA)
	}
	return meta
}

// ApprovalChangeRequest is a "request changes" decision a person made on a
// held pull request in the approval console (GH-6926): By names the person,
// Text is their instruction for the fix run.
type ApprovalChangeRequest struct {
	By   string
	Text string
}

// CreateReviewIssue creates a GitHub issue for review feedback (changes requested).
// reviews are top-level review bodies, comments are line-level code annotations.
// iteration tracks how many review-fix attempts have been chained.
// changes, when non-nil, is a console "request changes" decision (GH-6926):
// its whole text goes into its own section of the body, outside the
// formatReviewFeedback cut, and it names the person who asked.
// Returns the issue number on success.
func (f *FeedbackLoop) CreateReviewIssue(ctx context.Context, prState *PRState, reviews []*github.PullRequestReview, comments []*github.PRReviewComment, iteration int, changes *ApprovalChangeRequest) (int, error) {
	// GH-4852: claim the durable dedup row BEFORE creating the issue, not
	// after (the ordering CreateFailureIssue already uses for the same
	// reason, GH-4307). The old after-create ordering left a window where a
	// crash between CreatePilotIssue succeeding and this claim landing loses
	// the claim entirely — a restart re-enters handleReviewRequested for the
	// same still-open PR, finds no claim, and mints a second revision issue
	// for the same review round (PR#4846 pre-merge review, D4). Claiming
	// first closes that window: a retry after any crash finds the claim
	// already taken and reuses whatever issue number (if any) was recorded,
	// instead of creating a duplicate.
	//
	// GH-4856: the "existing owner might be dead" question DOES arise here
	// too, despite dedupKey being PR-scoped — a crash between claim and
	// record (existing == 0, handled below) isn't the only poisoned shape; a
	// *recorded* existing issue can also die (closed without shipping) while
	// the daemon is down, and dedup would otherwise hand it straight back to
	// spawnReviewIssue, which sets TerminalLabel pointing at a corpse. Mirror
	// CreateFailureIssue's GH-4842 dedup-path re-check below.
	var dedupRepo, dedupKey string
	var ownReviewClaim bool
	if f.stateStore != nil {
		dedupRepo = f.owner + "/" + f.repo
		dedupKey = spawnedFixDedupKey(prState.PRNumber, FailureReviewRequested, nil)
		claimed, claimErr := f.stateStore.ClaimSpawnedFix(dedupRepo, dedupKey)
		if claimErr != nil {
			f.log.Warn("review-issue durable claim check failed, proceeding without guard",
				"pr", prState.PRNumber, "error", claimErr)
		} else if !claimed {
			existing, lookupErr := f.stateStore.GetSpawnedFixIssue(dedupRepo, dedupKey)
			switch {
			case lookupErr != nil:
				f.log.Warn("duplicate review-issue creation suppressed but issue lookup failed",
					"pr", prState.PRNumber, "error", lookupErr)
				return existing, nil
			case existing <= 0:
				// The claim landed but the prior attempt crashed before
				// recording an issue number (create failed, or crashed
				// between create and record) — narrow, accepted window,
				// mirrors CreateFailureIssue's identical "existing <= 0:
				// return existing, nil" branch. handleReviewRequested's
				// issueNum<=0 guard (GH-4856) escalates-and-holds instead of
				// closing the PR on this shape.
				return existing, nil
			default:
				// GH-4856: verify the previously-designated review issue is
				// still a live owner before handing it back out, mirroring
				// CreateFailureIssue's GH-4842 dedup-path re-check
				// (:317-338). A revision issue that closed without shipping
				// (human closed it during a crash/downtime window) must
				// never be re-designated as the recovery owner via dedup —
				// spawnReviewIssue would set TerminalLabel pointing at a
				// corpse.
				existingIssue, err := f.ghClient.GetIssue(ctx, f.owner, f.repo, existing)
				if err == nil {
					forgetBorrowedBranchIfDead(f.borrowedBranches, existingIssue) // GH-5937
				}
				health := classifyOwnerHealth(existingIssue)
				switch {
				case err != nil:
					f.log.Warn("owner-health check failed, returning existing review issue unverified",
						"pr", prState.PRNumber, "existing_issue", existing, "error", err)
					return existing, nil
				case health != ownerDead:
					f.log.Info("duplicate review-issue creation suppressed", "pr", prState.PRNumber, "existing_issue", existing)
					return existing, nil
				case existingIssue.State != github.StateClosed:
					// GH-4860 D2: mirror CreateFailureIssue's reuse-don't-
					// replace for an open + pilot-needs-clarification owner
					// (see the matching comment there). Minting a
					// replacement here while a human is mid-clarification
					// would move the claim and leave a zombie review issue
					// open — review issues additionally share `branch:`
					// meta with the source PR, so a later duplicate
					// dispatch clobbers the same branch.
					f.log.Info("existing review owner open + needs-clarification (resumable) — reusing, not replacing",
						"pr", prState.PRNumber, "existing_issue", existing)
					return existing, nil
				}
				f.log.Warn("designated review issue is dead (closed without shipping) — minting a replacement",
					"pr", prState.PRNumber, "dead_issue", existing)
				f.fireOwnerDeathAlert(existing, fmt.Sprintf("review issue #%d closed without shipping, replacing via dedup path", existing), "replaced")
				// fall through: dedupKey stays set so RecordSpawnedFixIssue
				// below overwrites this dead issue's row with the replacement.
			}
		} else {
			ownReviewClaim = true
		}
	}

	title := f.generateTitle(prState, FailureReviewRequested)

	var sb strings.Builder
	sb.WriteString("# Autopilot: Review Feedback\n\n")

	// Context section
	sb.WriteString("## Context\n\n")
	fmt.Fprintf(&sb, "- **Original PR**: #%d\n", prState.PRNumber)
	if prState.IssueNumber > 0 {
		fmt.Fprintf(&sb, "- **Original Issue**: #%d\n", prState.IssueNumber)
	}
	fmt.Fprintf(&sb, "- **Failure Type**: %s\n", FailureReviewRequested)
	if prState.BranchName != "" {
		fmt.Fprintf(&sb, "- **Branch**: %s\n", prState.BranchName)
	}
	sb.WriteString("\n")

	// GH-6926: the text of a console decision is written whole — it is the
	// instruction of the run, so it must never go through the 4000-character
	// cut of formatReviewFeedback.
	if changes != nil {
		sb.WriteString("## Requested Changes\n\n")
		fmt.Fprintf(&sb, "Requested by **%s** in the merge approval of this PR:\n\n", changes.By)
		sb.WriteString(changes.Text)
		sb.WriteString("\n\n")
	}

	// Review feedback section
	feedback := formatReviewFeedback(reviews, comments)
	if feedback != "" {
		sb.WriteString("## Review Comments\n\n")
		sb.WriteString(feedback)
		sb.WriteString("\n")
	}

	// Task instructions
	sb.WriteString("## Task\n\n")
	if changes != nil {
		fmt.Fprintf(&sb, "%s held this PR for approval and requested changes instead of a merge. Make the requested changes above on the same branch.\n", changes.By)
	} else {
		sb.WriteString("A reviewer requested changes on this PR. Address the feedback in the review comments above.\n")
	}

	// GH-5336: no "Depends on: #<original>" here either — see the matching
	// comment in generateBody for why that deadlocks the SDK poller against
	// the open, pilot-superseded original. source:N in the meta comment below
	// carries the same information without tripping hasPendingDependencies.

	writeClosesOriginal(&sb, prState, FailureReviewRequested, f.chainRootToClose(ctx, prState, FailureReviewRequested))

	sb.WriteString("\n---\n*This issue was auto-generated by Pilot autopilot.*\n")

	if prState.BranchName != "" {
		fmt.Fprintf(&sb, "\n<!-- autopilot-meta %s -->\n", autopilotMetaFields(prState, iteration))
	}

	body := sb.String()

	// AllowAllIssueRepos: owner/repo set from explicit config at construction; explicit
	// sentinel encodes intent vs a nil-means-skip default (TASK-286 / GH-3027 / TASK-347).
	issue, err := ghissue.CreatePilotIssue(ctx, f.ghClient, ghissue.AllowAllIssueRepos(), f.owner, f.repo, title, body, f.issueLabels)
	if err != nil {
		// GH-4856: release the claim row taken above so a transient create
		// failure doesn't poison the dedup key forever. Without this, the
		// row survives with issue_number=0 (RecordSpawnedFixIssue below is
		// only ever reached on the success path) and every future attempt
		// for this PR hits the dedup-hit branch above, permanently getting
		// back (0, nil) with no way to ever record a real issue number.
		// Only release a claim this call actually took — a claim-check
		// failure above (proceeding without the guard) never took one.
		if ownReviewClaim {
			if relErr := f.stateStore.ReleaseSpawnedFix(dedupRepo, dedupKey); relErr != nil {
				f.log.Warn("failed to release spawned review-issue claim after create failure",
					"pr", prState.PRNumber, "error", relErr)
			}
		}
		return 0, fmt.Errorf("failed to create review issue: %w", err)
	}

	// GH-4841/GH-4852: backfill the issue number onto the claim taken above
	// (or, if stateStore is nil, this is a no-op). A durable row naming this
	// issue must exist before handleReviewRequested's caller (spawnReviewIssue)
	// ever closes the PR, so notifyExternalClose's HasSpawnedFixForPR fallback
	// can find it even if a daemon restart loses prState.TerminalLabel.
	if f.stateStore != nil && dedupKey != "" {
		if recErr := f.stateStore.RecordSpawnedFixIssue(dedupRepo, dedupKey, issue.Number); recErr != nil {
			f.log.Warn("failed to record spawned review issue number", "issue", issue.Number, "pr", prState.PRNumber, "error", recErr)
		}
	}

	f.log.Info("created review issue",
		"issue", issue.Number,
		"pr", prState.PRNumber,
	)

	return issue.Number, nil
}

// formatReviewFeedback formats review comments into collapsible <details> blocks per file.
// Top-level review bodies are grouped under "General", line-level comments are grouped by file path.
// Output is truncated to 4000 characters to avoid GitHub issue body limits.
func formatReviewFeedback(reviews []*github.PullRequestReview, comments []*github.PRReviewComment) string {
	var sb strings.Builder

	// Group top-level review bodies
	for _, r := range reviews {
		if r.Body == "" {
			continue
		}
		fmt.Fprintf(&sb, "<details><summary>Review by %s (%s)</summary>\n\n", r.User.Login, r.State)
		sb.WriteString(r.Body)
		sb.WriteString("\n\n</details>\n\n")
	}

	// Group line-level comments by file
	fileComments := make(map[string][]*github.PRReviewComment)
	var fileOrder []string
	for _, c := range comments {
		if _, seen := fileComments[c.Path]; !seen {
			fileOrder = append(fileOrder, c.Path)
		}
		fileComments[c.Path] = append(fileComments[c.Path], c)
	}

	for _, path := range fileOrder {
		fmt.Fprintf(&sb, "<details><summary>%s</summary>\n\n", path)
		for _, c := range fileComments[path] {
			if c.Line > 0 {
				fmt.Fprintf(&sb, "**Line %d** (%s):\n", c.Line, c.User.Login)
			} else {
				fmt.Fprintf(&sb, "**Comment** (%s):\n", c.User.Login)
			}
			sb.WriteString(c.Body)
			sb.WriteString("\n\n")
		}
		sb.WriteString("</details>\n\n")
	}

	result := sb.String()
	if len(result) > 4000 {
		result = result[:4000] + "\n... (truncated)\n"
	}
	return result
}
