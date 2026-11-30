package main

import (
	"context"
	"errors"
	"fmt"
	"html"
	"strings"

	planeSDK "github.com/qf-studio/studio-sdk/sdk/integrations/plane"

	"github.com/qf-studio/pilot/internal/autopilot"
)

// planeCloseAPI is the slice of *planeSDK.Client the close leg needs.
type planeCloseAPI interface {
	ListLabels(ctx context.Context, workspaceSlug, projectID string) ([]planeSDK.Label, error)
	RemoveLabel(ctx context.Context, workspaceSlug, projectID, workItemID, labelID string) error
	AddCommentWithTracking(ctx context.Context, workspaceSlug, projectID, workItemID, commentHTML, externalSource, externalID string) error
}

// planeUnmarker is the slice of the processed store (autopilot.StateStore)
// the close leg needs: it clears the mark the SDK poller set before the run.
type planeUnmarker interface {
	Unmark(source, repo, issueID string) error
}

// planeCloseNotifier is autopilot's PlaneCloseNotifier (GH-6779): on a PR
// with a Plane link that closes with no merge it opens the work item for a
// second run that a person starts. The work item keeps its state.
//
// Decision: the trigger label comes off too. Since SDK v0.39.6 the poller
// runs again a listed item that has no status label and that the store no
// longer marks; with the trigger label still on, it would start the second
// run by itself at the next poll. A person adds the trigger label again.
type planeCloseNotifier struct {
	client        planeCloseAPI
	workspaceSlug string
	triggerLabel  string
	store         planeUnmarker // nil = no processed store
}

func newPlaneCloseNotifier(client planeCloseAPI, workspaceSlug, triggerLabel string, store planeUnmarker) *planeCloseNotifier {
	return &planeCloseNotifier{client: client, workspaceSlug: workspaceSlug, triggerLabel: triggerLabel, store: store}
}

// NotifyClosedWithoutMerge implements autopilot.PlaneCloseNotifier. In
// order: the done label comes off, the trigger label comes off, the mark in
// the store is cleared, and one comment is posted. A label the project or
// the work item does not have is not an error. When the trigger label cannot
// come off or the mark cannot be cleared, it stops there and posts no comment.
func (n *planeCloseNotifier) NotifyClosedWithoutMerge(ctx context.Context, projectID, workItemID, prURL string) error {
	labels, err := n.client.ListLabels(ctx, n.workspaceSlug, projectID)
	if err != nil {
		return fmt.Errorf("list labels of Plane project %s: %w", projectID, err)
	}
	doneID := planeLabelID(labels, planeSDK.LabelDone)
	triggerID := planeLabelID(labels, n.triggerLabel)

	var errs []error
	if doneID != "" {
		if err := n.client.RemoveLabel(ctx, n.workspaceSlug, projectID, workItemID, doneID); err != nil {
			errs = append(errs, fmt.Errorf("remove label %s from Plane work item %s: %w", planeSDK.LabelDone, workItemID, err))
		}
	}

	// With the trigger label still on, a cleared mark lets the poller run the
	// work item again by itself: keep the mark and stop here.
	if triggerID != "" {
		if err := n.client.RemoveLabel(ctx, n.workspaceSlug, projectID, workItemID, triggerID); err != nil {
			errs = append(errs, fmt.Errorf("remove label %s from Plane work item %s: %w", n.triggerLabel, workItemID, err))
			return errors.Join(errs...)
		}
	}

	// With the mark still in the store, the poller skips the work item when a
	// person adds the trigger label again: post no comment that says it runs.
	if n.store != nil {
		if err := n.store.Unmark("plane", "", workItemID); err != nil {
			errs = append(errs, fmt.Errorf("clear the processed mark of Plane work item %s: %w", workItemID, err))
			return errors.Join(errs...)
		}
	}

	// The external ID holds the PR URL, so a later closed PR of the same work
	// item gets its own comment, and a second attempt for this PR posts none.
	if err := n.client.AddCommentWithTracking(ctx, n.workspaceSlug, projectID, workItemID,
		n.closedComment(prURL), "pilot", "pilot-closed-"+workItemID+"-"+prURL); err != nil {
		errs = append(errs, fmt.Errorf("post close comment on Plane work item %s: %w", workItemID, err))
	}
	return errors.Join(errs...)
}

// closedComment is the HTML of the comment. With no processed store the
// poller keeps its mark in memory only, so the same process does not run the
// work item again: the comment then names a restart instead.
func (n *planeCloseNotifier) closedComment(prURL string) string {
	link := fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(prURL), html.EscapeString(prURL))
	label := html.EscapeString(n.triggerLabel)
	if n.store == nil {
		return fmt.Sprintf(`<p>🚫 Pull request closed with no merge: %s</p>`+
			`<p>To run this work item again, add the label <code>%s</code> again; the run starts after the next restart of Pilot.</p>`,
			link, label)
	}
	return fmt.Sprintf(`<p>🚫 Pull request closed with no merge: %s</p>`+
		`<p>To run this work item again, add the label <code>%s</code> again.</p>`,
		link, label)
}

// planeLabelID returns the ID of the label named name (case-insensitive, as
// the SDK poller matches), or "" when the project has no such label.
func planeLabelID(labels []planeSDK.Label, name string) string {
	for _, l := range labels {
		if strings.EqualFold(l.Name, name) {
			return l.ID
		}
	}
	return ""
}

// registerPlaneCloseNotifier wires the Plane close leg on the default
// controller and on each controller of a repository, like
// registerPlaneDoneNotifier. nil controllers are skipped.
func registerPlaneCloseNotifier(n autopilot.PlaneCloseNotifier, def *autopilot.Controller, byRepo map[string]*autopilot.Controller) {
	if def != nil {
		def.SetPlaneCloseNotifier(n)
	}
	for _, c := range byRepo {
		if c != nil {
			c.SetPlaneCloseNotifier(n)
		}
	}
}
