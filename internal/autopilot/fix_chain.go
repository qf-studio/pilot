package autopilot

import (
	"context"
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

// findFixChainRoot finds the first issue of a chain of fix issues (GH-6933).
// Each fix issue names, in its autopilot-meta footer, the issue of the pull
// request that was closed (source:N) — one step back, not the first issue.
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
		if cur == start {
			iteration = parseAutopilotIteration(issue.Body)
		}
		src, ok := parseFixIssueSource(issue.Body)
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
