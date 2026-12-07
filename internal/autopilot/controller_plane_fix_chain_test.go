package autopilot

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/testutil"
	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// openPlaneLinkTestStore opens a StateStore on the SQLite file at path and
// returns its *sql.DB so a test can close it to simulate a daemon restart.
func openPlaneLinkTestStore(t *testing.T, path string) (*StateStore, *sql.DB) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	db.SetMaxOpenConns(1)
	store, err := NewStateStore(db)
	if err != nil {
		_ = db.Close()
		t.Fatalf("NewStateStore: %v", err)
	}
	return store, db
}

// newPlaneFixChainController returns a controller for owner/repo against a
// recording GitHub server, wired to store.
func newPlaneFixChainController(t *testing.T, store *StateStore) *Controller {
	t.Helper()
	_, srv := newRecordingGHServer()
	t.Cleanup(srv.Close)

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, srv.URL)
	c := NewController(DefaultConfig(), ghClient, nil, "owner", "repo")
	if store != nil {
		c.SetStateStore(store)
	}
	return c
}

// planeLinkedPRState is a tracked Plane PR (issue number 0) with a link.
func planeLinkedPRState(prNumber int) *PRState {
	return &PRState{
		PRNumber:        prNumber,
		PRURL:           "https://github.com/owner/repo/pull/" + strconv.Itoa(prNumber),
		BranchName:      "pilot/PLANE-7",
		Stage:           StageCIFailed,
		CreatedAt:       time.Now().Add(-time.Hour),
		PlaneProjectID:  "plane-proj",
		PlaneWorkItemID: "plane-wi",
	}
}

// TestFixIssuePlaneLink_StoreRoundTrip: record then get returns the IDs; an
// empty ID writes nothing; a second record replaces the first.
func TestFixIssuePlaneLink_StoreRoundTrip(t *testing.T) {
	store, err := NewStateStoreFromPath(":memory:")
	if err != nil {
		t.Fatalf("NewStateStoreFromPath: %v", err)
	}

	if _, _, found, err := store.GetFixIssuePlaneLink("owner/repo", 100); err != nil || found {
		t.Fatalf("get before record: found=%v err=%v, want not found", found, err)
	}

	if err := store.RecordFixIssuePlaneLink("owner/repo", 100, "plane-proj", "plane-wi"); err != nil {
		t.Fatalf("record: %v", err)
	}
	proj, wi, found, err := store.GetFixIssuePlaneLink("owner/repo", 100)
	if err != nil || !found || proj != "plane-proj" || wi != "plane-wi" {
		t.Fatalf("get = (%q, %q, %v, %v), want (plane-proj, plane-wi, true, nil)", proj, wi, found, err)
	}

	// Scoped by repo.
	if _, _, found, err := store.GetFixIssuePlaneLink("other/repo", 100); err != nil || found {
		t.Errorf("get for other repo: found=%v err=%v, want not found", found, err)
	}

	// An empty ID writes nothing.
	for _, ids := range [][2]string{{"", "plane-wi"}, {"plane-proj", ""}, {"", ""}} {
		if err := store.RecordFixIssuePlaneLink("owner/repo", 101, ids[0], ids[1]); err != nil {
			t.Fatalf("record with empty ID %v: %v", ids, err)
		}
	}
	if _, _, found, err := store.GetFixIssuePlaneLink("owner/repo", 101); err != nil || found {
		t.Errorf("get after empty-ID records: found=%v err=%v, want not found", found, err)
	}
	if err := store.RecordFixIssuePlaneLink("owner/repo", 100, "", "other-wi"); err != nil {
		t.Fatalf("record empty project over existing: %v", err)
	}
	if proj, wi, _, _ := store.GetFixIssuePlaneLink("owner/repo", 100); proj != "plane-proj" || wi != "plane-wi" {
		t.Errorf("empty-ID record changed the existing row to (%q, %q)", proj, wi)
	}

	// A second record replaces.
	if err := store.RecordFixIssuePlaneLink("owner/repo", 100, "plane-proj-2", "plane-wi-2"); err != nil {
		t.Fatalf("second record: %v", err)
	}
	proj, wi, found, err = store.GetFixIssuePlaneLink("owner/repo", 100)
	if err != nil || !found || proj != "plane-proj-2" || wi != "plane-wi-2" {
		t.Fatalf("get after replace = (%q, %q, %v, %v), want (plane-proj-2, plane-wi-2, true, nil)", proj, wi, found, err)
	}
}

// TestRegisterPR_FixIssueInheritsPlaneLink: a fix issue with a recorded link
// registers its PR with both IDs.
func TestRegisterPR_FixIssueInheritsPlaneLink(t *testing.T) {
	store, err := NewStateStoreFromPath(":memory:")
	if err != nil {
		t.Fatalf("NewStateStoreFromPath: %v", err)
	}
	c := newPlaneFixChainController(t, store)
	if err := store.RecordFixIssuePlaneLink(c.repoKey(), 100, "plane-proj", "plane-wi"); err != nil {
		t.Fatalf("record: %v", err)
	}

	c.registerPR(43, "https://github.com/owner/repo/pull/43", 100, "sha43", "pilot/PLANE-7", "", true)

	pr, ok := c.GetPRState(43)
	if !ok {
		t.Fatal("PR 43 not registered")
	}
	if pr.PlaneProjectID != "plane-proj" || pr.PlaneWorkItemID != "plane-wi" {
		t.Fatalf("Plane link = (%q, %q), want (plane-proj, plane-wi)", pr.PlaneProjectID, pr.PlaneWorkItemID)
	}

	// The first persist carries the link.
	persisted, err := store.GetPRState(c.repoKey(), 43)
	if err != nil || persisted == nil {
		t.Fatalf("GetPRState: pr=%v err=%v", persisted, err)
	}
	if persisted.PlaneProjectID != "plane-proj" || persisted.PlaneWorkItemID != "plane-wi" {
		t.Errorf("persisted Plane link = (%q, %q), want (plane-proj, plane-wi)", persisted.PlaneProjectID, persisted.PlaneWorkItemID)
	}
}

// TestRegisterPR_PlainPRIgnoresPlaneLink: a PR registered not through a fix
// issue never takes a link from this store, even with a matching issue
// number.
func TestRegisterPR_PlainPRIgnoresPlaneLink(t *testing.T) {
	store, err := NewStateStoreFromPath(":memory:")
	if err != nil {
		t.Fatalf("NewStateStoreFromPath: %v", err)
	}
	c := newPlaneFixChainController(t, store)
	if err := store.RecordFixIssuePlaneLink(c.repoKey(), 100, "plane-proj", "plane-wi"); err != nil {
		t.Fatalf("record: %v", err)
	}

	c.registerPR(43, "https://github.com/owner/repo/pull/43", 100, "sha43", "pilot/GH-100", "", false)

	pr, ok := c.GetPRState(43)
	if !ok {
		t.Fatal("PR 43 not registered")
	}
	if pr.PlaneProjectID != "" || pr.PlaneWorkItemID != "" {
		t.Fatalf("Plane link = (%q, %q), want none for a plain PR", pr.PlaneProjectID, pr.PlaneWorkItemID)
	}
}

// TestPlaneLink_FixPRMergeNotifiesPlane: the helper records the link of a
// Plane PR under its fix issue; the fix PR's merge completes the work item
// of the first PR.
func TestPlaneLink_FixPRMergeNotifiesPlane(t *testing.T) {
	store, err := NewStateStoreFromPath(":memory:")
	if err != nil {
		t.Fatalf("NewStateStoreFromPath: %v", err)
	}
	c := newPlaneFixChainController(t, store)
	notifier := &fakePlaneDoneNotifier{}
	c.SetPlaneDoneNotifier(notifier)

	c.recordFixIssuePlaneLink(planeLinkedPRState(42), 100)
	c.OnPRCreatedForFixIssue(43, "https://github.com/owner/repo/pull/43", 100, 0, "sha43", "pilot/PLANE-7", "")

	fixPR, ok := c.GetPRState(43)
	if !ok {
		t.Fatal("fix PR 43 not registered")
	}
	c.notifyPlaneDone(context.Background(), fixPR)

	want := fakePlaneDoneCall{ProjectID: "plane-proj", WorkItemID: "plane-wi", PRURL: "https://github.com/owner/repo/pull/43"}
	if len(notifier.calls) != 1 || notifier.calls[0] != want {
		t.Fatalf("NotifyMerged calls = %+v, want [%+v]", notifier.calls, want)
	}
}

// TestPlaneLink_HelperNoLinkOrNoStore: the helper writes nothing for a PR
// without a Plane link and does not panic with no state store.
func TestPlaneLink_HelperNoLinkOrNoStore(t *testing.T) {
	store, err := NewStateStoreFromPath(":memory:")
	if err != nil {
		t.Fatalf("NewStateStoreFromPath: %v", err)
	}
	c := newPlaneFixChainController(t, store)
	noLink := planeLinkedPRState(42)
	noLink.PlaneProjectID, noLink.PlaneWorkItemID = "", ""
	c.recordFixIssuePlaneLink(noLink, 100)
	if _, _, found, err := store.GetFixIssuePlaneLink(c.repoKey(), 100); err != nil || found {
		t.Errorf("link recorded for a PR with no Plane link: found=%v err=%v", found, err)
	}

	unwired := newPlaneFixChainController(t, nil)
	unwired.recordFixIssuePlaneLink(planeLinkedPRState(42), 100)
	unwired.registerPR(43, "https://github.com/owner/repo/pull/43", 100, "sha43", "pilot/PLANE-7", "", true)
	if pr, ok := unwired.GetPRState(43); !ok || pr.PlaneWorkItemID != "" {
		t.Errorf("unwired controller: pr=%+v ok=%v, want registered with no link", pr, ok)
	}
}

// TestPlaneLink_SurvivesRestart: the link recorded before a daemon restart
// reaches the fix PR registered after it.
func TestPlaneLink_SurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")

	store1, db1 := openPlaneLinkTestStore(t, path)
	c1 := newPlaneFixChainController(t, store1)
	c1.recordFixIssuePlaneLink(planeLinkedPRState(42), 100)
	if err := db1.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	store2, db2 := openPlaneLinkTestStore(t, path)
	t.Cleanup(func() { _ = db2.Close() })
	c2 := newPlaneFixChainController(t, store2)
	notifier := &fakePlaneDoneNotifier{}
	c2.SetPlaneDoneNotifier(notifier)

	c2.OnPRCreatedForFixIssue(43, "https://github.com/owner/repo/pull/43", 100, 0, "sha43", "pilot/PLANE-7", "")
	fixPR, ok := c2.GetPRState(43)
	if !ok {
		t.Fatal("fix PR 43 not registered")
	}
	if fixPR.PlaneProjectID != "plane-proj" || fixPR.PlaneWorkItemID != "plane-wi" {
		t.Fatalf("Plane link after restart = (%q, %q), want (plane-proj, plane-wi)", fixPR.PlaneProjectID, fixPR.PlaneWorkItemID)
	}
	c2.notifyPlaneDone(context.Background(), fixPR)
	if len(notifier.calls) != 1 || notifier.calls[0].WorkItemID != "plane-wi" {
		t.Fatalf("NotifyMerged calls = %+v, want one for plane-wi", notifier.calls)
	}
}

// TestPlaneLink_ChainTwoHops: the fix PR gets a fix issue of its own; the
// third PR still carries the link of the first.
func TestPlaneLink_ChainTwoHops(t *testing.T) {
	store, err := NewStateStoreFromPath(":memory:")
	if err != nil {
		t.Fatalf("NewStateStoreFromPath: %v", err)
	}
	c := newPlaneFixChainController(t, store)
	notifier := &fakePlaneDoneNotifier{}
	c.SetPlaneDoneNotifier(notifier)

	// Hop 1: PR 42 → fix issue 100 → PR 43.
	c.recordFixIssuePlaneLink(planeLinkedPRState(42), 100)
	c.OnPRCreatedForFixIssue(43, "https://github.com/owner/repo/pull/43", 100, 0, "sha43", "pilot/PLANE-7", "")
	secondPR, ok := c.GetPRState(43)
	if !ok {
		t.Fatal("PR 43 not registered")
	}

	// Hop 2: PR 43 → fix issue 101 → PR 44.
	c.recordFixIssuePlaneLink(secondPR, 101)
	c.OnPRCreatedForFixIssue(44, "https://github.com/owner/repo/pull/44", 101, 100, "sha44", "pilot/PLANE-7", "")
	thirdPR, ok := c.GetPRState(44)
	if !ok {
		t.Fatal("PR 44 not registered")
	}
	if thirdPR.PlaneProjectID != "plane-proj" || thirdPR.PlaneWorkItemID != "plane-wi" {
		t.Fatalf("third PR Plane link = (%q, %q), want (plane-proj, plane-wi)", thirdPR.PlaneProjectID, thirdPR.PlaneWorkItemID)
	}

	c.notifyPlaneDone(context.Background(), thirdPR)
	want := fakePlaneDoneCall{ProjectID: "plane-proj", WorkItemID: "plane-wi", PRURL: "https://github.com/owner/repo/pull/44"}
	if len(notifier.calls) != 1 || notifier.calls[0] != want {
		t.Fatalf("NotifyMerged calls = %+v, want [%+v]", notifier.calls, want)
	}
}

// TestPlaneLink_SpawnSeamsRecordLink: spawnFailureIssue and spawnReviewIssue
// record the Plane link of the PR under the new fix issue number — also when
// the origin PR's file list cannot be read (the CI path's scope branch).
func TestPlaneLink_SpawnSeamsRecordLink(t *testing.T) {
	tests := []struct {
		name  string
		spawn func(c *Controller, pr *PRState) (int, error)
	}{
		{
			name: "CI failure",
			spawn: func(c *Controller, pr *PRState) (int, error) {
				return c.spawnFailureIssue(context.Background(), pr, FailureCIPreMerge, []string{"test"}, "FAIL", 0)
			},
		},
		{
			name: "review",
			spawn: func(c *Controller, pr *PRState) (int, error) {
				reviews := []*github.PullRequestReview{
					{ID: 1, User: github.User{Login: "alice"}, Body: "Fix this", State: "CHANGES_REQUESTED"},
				}
				return c.spawnReviewIssue(context.Background(), pr, reviews, nil, 0, nil)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// POST /issues creates fix issue 100; every other call (the
			// origin PR's file list included) is a 404.
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues" {
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(github.Issue{Number: 100})
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			t.Cleanup(srv.Close)

			store, err := NewStateStoreFromPath(":memory:")
			if err != nil {
				t.Fatalf("NewStateStoreFromPath: %v", err)
			}
			ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, srv.URL)
			c := NewController(DefaultConfig(), ghClient, nil, "owner", "repo")
			c.SetStateStore(store)

			issueNum, err := tt.spawn(c, planeLinkedPRState(42))
			if err != nil || issueNum != 100 {
				t.Fatalf("spawn = (%d, %v), want (100, nil)", issueNum, err)
			}
			proj, wi, found, err := store.GetFixIssuePlaneLink(c.repoKey(), 100)
			if err != nil || !found || proj != "plane-proj" || wi != "plane-wi" {
				t.Fatalf("recorded link = (%q, %q, %v, %v), want (plane-proj, plane-wi, true, nil)", proj, wi, found, err)
			}
		})
	}
}
