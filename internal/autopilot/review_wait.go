package autopilot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	ghadapter "github.com/qf-studio/pilot/internal/adapters/github"
	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// reviewWaitRetryInterval is how often a PR in the review wait tries the merge
// although the review is still missing (GH-7328): reviewDecision does not say
// if the token may pass the protection, and GitHub also answers 405 for a short
// time after another merge.
const reviewWaitRetryInterval = 30 * time.Minute

// reviewWaitCommentMarker makes the review-wait PR comment idempotent across
// restarts, like misconfigCommentMarker.
const reviewWaitCommentMarker = "<!-- pilot-review-wait -->"

// isMergeRefused reports whether GitHub itself refused the merge request with
// 405 — the answer of a branch protection. A server error, a failed CI read, a
// 403 and an error without a status are not such a refusal.
func isMergeRefused(err error) bool {
	var apiErr *ghadapter.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusMethodNotAllowed
}

// reviewMissing asks GitHub for the reviewDecision of the PR and reports
// whether the protection still waits for a person: a missing review or
// requested changes.
func (c *Controller) reviewMissing(ctx context.Context, prNumber int) (bool, error) {
	const query = `query($owner: String!, $repo: String!, $number: Int!) {
		repository(owner: $owner, name: $repo) {
			pullRequest(number: $number) { reviewDecision }
		}
	}`
	var result struct {
		Repository struct {
			PullRequest *struct {
				ReviewDecision string `json:"reviewDecision"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := c.ghClient.ExecuteGraphQL(ctx, query, map[string]interface{}{
		"owner":  c.owner,
		"repo":   c.repo,
		"number": prNumber,
	}, &result); err != nil {
		return false, fmt.Errorf("read reviewDecision of PR #%d: %w", prNumber, err)
	}
	if result.Repository.PullRequest == nil {
		return false, fmt.Errorf("read reviewDecision of PR #%d: no pull request in the answer", prNumber)
	}
	switch result.Repository.PullRequest.ReviewDecision {
	case "REVIEW_REQUIRED", "CHANGES_REQUESTED":
		return true, nil
	default:
		return false, nil
	}
}

// refusedForReview reports whether a merge error is a refusal of GitHub (405)
// for a PR that still needs a review. A failed query is "no": the refusal then
// counts as an attempt.
func (c *Controller) refusedForReview(ctx context.Context, prState *PRState, mergeErr error) bool {
	if !isMergeRefused(mergeErr) {
		return false
	}
	missing, err := c.reviewMissing(ctx, prState.PRNumber)
	if err != nil {
		c.log.Warn("handleMerging: could not read the review decision after a refused merge, counting the attempt",
			"pr", prState.PRNumber, "error", err)
		return false
	}
	return missing
}

// reviewWaitHolds reports whether a PR in the review wait stays in it. A
// failed query holds the merge for this tick; any answer other than a missing
// review ends the wait.
func (c *Controller) reviewWaitHolds(ctx context.Context, prState *PRState) bool {
	missing, err := c.reviewMissing(ctx, prState.PRNumber)
	if err != nil {
		c.log.Warn("handleMerging: could not read the review decision, holding merge for this tick",
			"pr", prState.PRNumber, "error", err)
		return true
	}
	return missing
}

// holdForReview puts the PR in the review wait, or keeps it there. ghPR is the
// PR as read in this tick (nil when the read failed).
func (c *Controller) holdForReview(ctx context.Context, prState *PRState, ghPR *github.PullRequest) {
	if !prState.ReviewWait {
		prState.ReviewWait = true
		prState.ReviewWaitTriedAt = c.ciNow()
		c.log.Info("handleMerging: PR needs a review — holding merge until it is approved",
			"pr", prState.PRNumber)
	}
	// The cap of GH-3715 is for repairs that do not work. A PR that waits with
	// no conflict had a repair that worked, and the counter resets only at a
	// merge, which a review can delay for days.
	if c.knownWithoutConflict(ghPR) {
		prState.RebaseAttempts = 0
	}
	c.postReviewWaitComment(ctx, prState)
}

// knownWithoutConflict reports whether GitHub computed the mergeability of the
// PR and found no conflict. isMergeConflict also returns false while GitHub is
// still computing it, which does not prove that a repair worked.
func (c *Controller) knownWithoutConflict(pr *github.PullRequest) bool {
	if pr == nil || c.isMergeConflict(pr) {
		return false
	}
	return pr.Mergeable != nil || (pr.MergeableState != "" && pr.MergeableState != "unknown")
}

// postReviewWaitComment posts one comment that says why the PR is not merged.
// A failed list or post leaves ReviewWaitCommented false, so the next tick of
// the wait tries again.
func (c *Controller) postReviewWaitComment(ctx context.Context, prState *PRState) {
	if prState.ReviewWaitCommented {
		return
	}
	existing, err := c.ghClient.ListIssueComments(ctx, c.owner, c.repo, prState.PRNumber)
	if err != nil {
		c.log.Warn("postReviewWaitComment: failed to list PR comments, trying again at the next tick",
			"pr", prState.PRNumber, "error", err)
		return
	}
	for _, cmt := range existing {
		if strings.Contains(cmt.Body, reviewWaitCommentMarker) {
			prState.ReviewWaitCommented = true
			return
		}
	}

	body := reviewWaitCommentMarker + `
⏳ **Waiting for a required review**

The protection of the base branch asks for a review of this pull request. Pilot waits for it with no time limit and merges after the approval, when CI is green.`
	if _, err := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, body); err != nil {
		c.log.Warn("postReviewWaitComment: failed to post PR comment",
			"pr", prState.PRNumber, "error", err)
		return
	}
	prState.ReviewWaitCommented = true
}
