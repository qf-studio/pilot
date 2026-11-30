package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	planeSDK "github.com/qf-studio/studio-sdk/sdk/integrations/plane"
)

const (
	planeCloseWorkspace = "test-workspace"
	planeCloseProject   = "plane-proj"
	planeCloseWorkItem  = "plane-wi"
	planeClosePRURL     = "https://github.com/acme/web/pull/42"
	planeCloseTrigger   = "pilot"
	planeCloseDoneID    = "label-done"
	planeCloseTriggerID = "label-trigger"
)

type fakePlaneCloseComment struct {
	ProjectID, WorkItemID, HTML, Source, ExternalID string
}

// fakePlaneCloseClient is a test double for planeCloseAPI. removeErr fails
// the RemoveLabel call of the given label ID.
type fakePlaneCloseClient struct {
	labels    []planeSDK.Label
	removeErr map[string]error

	steps    []string // the order of the calls: "remove:<id>", "comment"
	removed  []string
	comments []fakePlaneCloseComment
}

func (f *fakePlaneCloseClient) ListLabels(_ context.Context, _, _ string) ([]planeSDK.Label, error) {
	return f.labels, nil
}

func (f *fakePlaneCloseClient) RemoveLabel(_ context.Context, _, _, _, labelID string) error {
	f.steps = append(f.steps, "remove:"+labelID)
	if err := f.removeErr[labelID]; err != nil {
		return err
	}
	f.removed = append(f.removed, labelID)
	return nil
}

func (f *fakePlaneCloseClient) AddCommentWithTracking(_ context.Context, _, projectID, workItemID, commentHTML, externalSource, externalID string) error {
	f.steps = append(f.steps, "comment")
	f.comments = append(f.comments, fakePlaneCloseComment{
		ProjectID: projectID, WorkItemID: workItemID, HTML: commentHTML, Source: externalSource, ExternalID: externalID,
	})
	return nil
}

type fakeUnmarkCall struct{ Source, Repo, IssueID string }

// fakePlaneUnmarker is a test double for the processed store. steps, when
// set, gets "unmark" so a test can check the order against the client. err
// fails every Unmark call.
type fakePlaneUnmarker struct {
	calls []fakeUnmarkCall
	steps *[]string
	err   error
}

func (f *fakePlaneUnmarker) Unmark(source, repo, issueID string) error {
	f.calls = append(f.calls, fakeUnmarkCall{Source: source, Repo: repo, IssueID: issueID})
	if f.steps != nil {
		*f.steps = append(*f.steps, "unmark")
	}
	return f.err
}

func planeCloseLabels() []planeSDK.Label {
	return []planeSDK.Label{
		{ID: "label-other", Name: "bug"},
		{ID: planeCloseDoneID, Name: planeSDK.LabelDone},
		{ID: planeCloseTriggerID, Name: planeCloseTrigger},
	}
}

// TestPlaneCloseNotifier_OpensWorkItem: both labels come off by their IDs,
// the mark is cleared for the work item, and exactly one comment names the
// trigger label and holds the PR link — in that order.
func TestPlaneCloseNotifier_OpensWorkItem(t *testing.T) {
	client := &fakePlaneCloseClient{labels: planeCloseLabels()}
	store := &fakePlaneUnmarker{steps: &client.steps}
	n := newPlaneCloseNotifier(client, planeCloseWorkspace, planeCloseTrigger, store)

	if err := n.NotifyClosedWithoutMerge(context.Background(), planeCloseProject, planeCloseWorkItem, planeClosePRURL); err != nil {
		t.Fatalf("NotifyClosedWithoutMerge: %v", err)
	}

	wantSteps := []string{"remove:" + planeCloseDoneID, "remove:" + planeCloseTriggerID, "unmark", "comment"}
	if strings.Join(client.steps, ",") != strings.Join(wantSteps, ",") {
		t.Errorf("steps = %v, want %v", client.steps, wantSteps)
	}
	wantUnmark := fakeUnmarkCall{Source: "plane", Repo: "", IssueID: planeCloseWorkItem}
	if len(store.calls) != 1 || store.calls[0] != wantUnmark {
		t.Errorf("Unmark calls = %+v, want [%+v]", store.calls, wantUnmark)
	}
	if len(client.comments) != 1 {
		t.Fatalf("comments = %d, want 1", len(client.comments))
	}
	c := client.comments[0]
	if c.ProjectID != planeCloseProject || c.WorkItemID != planeCloseWorkItem {
		t.Errorf("comment on %s/%s, want %s/%s", c.ProjectID, c.WorkItemID, planeCloseProject, planeCloseWorkItem)
	}
	for _, want := range []string{planeClosePRURL, "<code>" + planeCloseTrigger + "</code>", "no merge"} {
		if !strings.Contains(c.HTML, want) {
			t.Errorf("comment %q does not contain %q", c.HTML, want)
		}
	}
	if strings.Contains(c.HTML, "restart") {
		t.Errorf("comment %q names a restart although a store is wired", c.HTML)
	}
	if c.Source != "pilot" {
		t.Errorf("external source = %q, want pilot", c.Source)
	}
	for _, want := range []string{planeCloseWorkItem, planeClosePRURL, "closed"} {
		if !strings.Contains(c.ExternalID, want) {
			t.Errorf("external ID %q does not contain %q", c.ExternalID, want)
		}
	}

	// A later closed PR of the same work item gets its own comment.
	if err := n.NotifyClosedWithoutMerge(context.Background(), planeCloseProject, planeCloseWorkItem, "https://github.com/acme/web/pull/43"); err != nil {
		t.Fatalf("second NotifyClosedWithoutMerge: %v", err)
	}
	if len(client.comments) != 2 || client.comments[1].ExternalID == c.ExternalID {
		t.Errorf("second PR external ID = %+v, want one that differs from %q", client.comments, c.ExternalID)
	}
}

// TestPlaneCloseNotifier_TriggerLabelErrorKeepsMark: when the trigger label
// cannot come off, the mark stays (else the poller runs the item again by
// itself) and the error is returned.
func TestPlaneCloseNotifier_TriggerLabelErrorKeepsMark(t *testing.T) {
	boom := errors.New("boom")
	client := &fakePlaneCloseClient{
		labels:    planeCloseLabels(),
		removeErr: map[string]error{planeCloseTriggerID: boom},
	}
	store := &fakePlaneUnmarker{}
	n := newPlaneCloseNotifier(client, planeCloseWorkspace, planeCloseTrigger, store)

	err := n.NotifyClosedWithoutMerge(context.Background(), planeCloseProject, planeCloseWorkItem, planeClosePRURL)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want it to wrap %v", err, boom)
	}
	if len(store.calls) != 0 {
		t.Errorf("Unmark calls = %+v, want none after the trigger label error", store.calls)
	}
}

// TestPlaneCloseNotifier_UnmarkErrorPostsNoComment: when the mark cannot be
// cleared, the poller skips the work item when the trigger label comes back,
// so no comment says it runs again, and the error is returned.
//
// mutation pin: an Unmark error still posts the comment that says adding the trigger label again starts a second run -> this test fails
func TestPlaneCloseNotifier_UnmarkErrorPostsNoComment(t *testing.T) {
	boom := errors.New("boom")
	client := &fakePlaneCloseClient{labels: planeCloseLabels()}
	store := &fakePlaneUnmarker{steps: &client.steps, err: boom}
	n := newPlaneCloseNotifier(client, planeCloseWorkspace, planeCloseTrigger, store)

	err := n.NotifyClosedWithoutMerge(context.Background(), planeCloseProject, planeCloseWorkItem, planeClosePRURL)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want it to wrap %v", err, boom)
	}
	wantSteps := []string{"remove:" + planeCloseDoneID, "remove:" + planeCloseTriggerID, "unmark"}
	if strings.Join(client.steps, ",") != strings.Join(wantSteps, ",") {
		t.Errorf("steps = %v, want %v", client.steps, wantSteps)
	}
	if len(client.comments) != 0 {
		t.Errorf("comments = %+v, want none after the Unmark error", client.comments)
	}
}

// TestPlaneCloseNotifier_LabelAbsentIsNoError: a label the project does not
// have is skipped, the mark is still cleared and the comment posted.
func TestPlaneCloseNotifier_LabelAbsentIsNoError(t *testing.T) {
	tests := []struct {
		name        string
		labels      []planeSDK.Label
		wantRemoved []string
	}{
		{name: "no labels in the project"},
		{
			name:        "no done label",
			labels:      []planeSDK.Label{{ID: planeCloseTriggerID, Name: planeCloseTrigger}},
			wantRemoved: []string{planeCloseTriggerID},
		},
		{
			name:        "no trigger label",
			labels:      []planeSDK.Label{{ID: planeCloseDoneID, Name: planeSDK.LabelDone}},
			wantRemoved: []string{planeCloseDoneID},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &fakePlaneCloseClient{labels: tt.labels}
			store := &fakePlaneUnmarker{}
			n := newPlaneCloseNotifier(client, planeCloseWorkspace, planeCloseTrigger, store)

			if err := n.NotifyClosedWithoutMerge(context.Background(), planeCloseProject, planeCloseWorkItem, planeClosePRURL); err != nil {
				t.Fatalf("NotifyClosedWithoutMerge: %v", err)
			}
			if strings.Join(client.removed, ",") != strings.Join(tt.wantRemoved, ",") {
				t.Errorf("removed = %v, want %v", client.removed, tt.wantRemoved)
			}
			if len(store.calls) != 1 {
				t.Errorf("Unmark calls = %d, want 1", len(store.calls))
			}
			if len(client.comments) != 1 {
				t.Errorf("comments = %d, want 1", len(client.comments))
			}
		})
	}
}

// TestPlaneCloseNotifier_NoStore: with no processed store both labels still
// come off and the comment is posted, and the comment does not promise a
// second run in the same process.
func TestPlaneCloseNotifier_NoStore(t *testing.T) {
	client := &fakePlaneCloseClient{labels: planeCloseLabels()}
	n := newPlaneCloseNotifier(client, planeCloseWorkspace, planeCloseTrigger, nil)

	if err := n.NotifyClosedWithoutMerge(context.Background(), planeCloseProject, planeCloseWorkItem, planeClosePRURL); err != nil {
		t.Fatalf("NotifyClosedWithoutMerge: %v", err)
	}
	wantRemoved := []string{planeCloseDoneID, planeCloseTriggerID}
	if strings.Join(client.removed, ",") != strings.Join(wantRemoved, ",") {
		t.Errorf("removed = %v, want %v", client.removed, wantRemoved)
	}
	if len(client.comments) != 1 {
		t.Fatalf("comments = %d, want 1", len(client.comments))
	}
	html := client.comments[0].HTML
	for _, want := range []string{planeClosePRURL, "<code>" + planeCloseTrigger + "</code>", "restart"} {
		if !strings.Contains(html, want) {
			t.Errorf("comment %q does not contain %q", html, want)
		}
	}
}
