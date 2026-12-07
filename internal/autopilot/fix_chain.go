package autopilot

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"

	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// maxFixChainSteps caps how many source links findFixChainRoot follows
// (GH-6933). A chain this deep is far past every iteration limit; the cap
// only guards against a corrupt or hand-edited footer.
const maxFixChainSteps = 10

// fixChainLookupTimeout bounds the whole walk, so a slow GitHub never holds
// up an approval request or a fix issue.
const fixChainLookupTimeout = 15 * time.Second

// issueReader reads one issue of the repository by number.
type issueReader func(ctx context.Context, number int) (*github.Issue, error)

// fixChainRoot is the result of findFixChainRoot. Known is false when the
// walk could not finish (read error, loop, more than maxFixChainSteps
// links). Root equals the start issue when that issue is no fix issue of a
// chain. Iteration is the autopilot iteration of the start issue.
type fixChainRoot struct {
	Root      int
	Iteration int
	Known     bool
}

// continuesShippedWork reports whether a fix issue body is of a kind whose
// source already shipped (post-merge CI, deployment): such an issue is the
// first ticket of its own chain, the same rule writeClosesOriginal applies.
func continuesShippedWork(body string) bool {
	m := fixIssueFailureTypeRe.FindStringSubmatch(body)
	return len(m) >= 2 && (m[1] == string(FailureCIPostMerge) || m[1] == string(FailureDeployment))
}

// fixMetaSourceRe reads the source field of the footer text that
// fixMetaFooter returns.
var fixMetaSourceRe = regexp.MustCompile(`\bsource:(\d+)`)

// trustedFixSource returns the source issue and the iteration of a fix issue,
// but only when the engine made the issue: it has the label autopilot-fix
// (labelAutopilotFix, which a person with no triage right cannot add) AND
// its footer is the last line of the body (fixMetaFooter, the placement the
// dispatcher trusts since GH-5390). The body of a fix issue holds text of
// persons above the footer (the note of a request for changes, review
// comments, CI logs), and a normal issue is written by a person. An
// autopilot-meta comment in such text must never move a review to another
// ticket or close another issue, so parseFixIssueSource (first match
// anywhere) is not used here.
func trustedFixSource(issue *github.Issue) (source, iteration int, ok bool) {
	if issue == nil {
		return 0, 0, false
	}
	labelled := false
	for _, l := range issue.Labels {
		if strings.EqualFold(l.Name, labelAutopilotFix) {
			labelled = true
			break
		}
	}
	if !labelled {
		return 0, 0, false
	}
	fields, found := fixMetaFooter(issue.Body)
	if !found {
		return 0, 0, false
	}
	m := fixMetaSourceRe.FindStringSubmatch(fields)
	if len(m) < 2 {
		return 0, 0, false
	}
	source, err := strconv.Atoi(m[1])
	if err != nil || source <= 0 {
		return 0, 0, false
	}
	if im := fixMetaIterationRe.FindStringSubmatch(fields); len(im) >= 2 {
		iteration, _ = strconv.Atoi(im[1])
	}
	return source, iteration, true
}

// findFixChainRoot finds the first issue of a chain of fix issues (GH-6933).
// Each fix issue names, in its autopilot-meta footer, the issue of the pull
// request that was closed (source:N) — one step back, not the first issue.
// Only an issue that the engine made counts as a fix issue (trustedFixSource).
// The walk follows those links until an issue with no source, and stops
// before it leaves a fix issue that continues shipped work. A read error, a
// number seen twice or more than maxFixChainSteps links give Known=false.
func findFixChainRoot(ctx context.Context, start int, read issueReader) fixChainRoot {
	if start <= 0 || read == nil {
		return fixChainRoot{}
	}
	seen := make(map[int]bool)
	cur, iteration := start, 0
	for step := 0; ; step++ {
		if seen[cur] {
			return fixChainRoot{}
		}
		seen[cur] = true
		issue, err := read(ctx, cur)
		if err != nil || issue == nil {
			return fixChainRoot{}
		}
		src, iter, ok := trustedFixSource(issue)
		if cur == start && ok {
			iteration = iter
		}
		if !ok || continuesShippedWork(issue.Body) {
			return fixChainRoot{Root: cur, Iteration: iteration, Known: true}
		}
		if step == maxFixChainSteps {
			return fixChainRoot{}
		}
		cur = src
	}
}

// ghIssueReader adapts a GitHub client to issueReader; a nil client gives a
// nil reader, which findFixChainRoot treats as "not known".
func ghIssueReader(gh *github.Client, owner, repo string) issueReader {
	if gh == nil {
		return nil
	}
	return func(ctx context.Context, number int) (*github.Issue, error) {
		return gh.GetIssue(ctx, owner, repo, number)
	}
}

// lookupFixChainRoot runs findFixChainRoot with fixChainLookupTimeout.
func lookupFixChainRoot(ctx context.Context, start int, read issueReader) fixChainRoot {
	ctx, cancel := context.WithTimeout(ctx, fixChainLookupTimeout)
	defer cancel()
	return findFixChainRoot(ctx, start, read)
}
