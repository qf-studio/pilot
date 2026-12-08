package pilot

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/qf-studio/pilot/internal/adapters/plane"
	"github.com/qf-studio/pilot/internal/config"
	"github.com/qf-studio/pilot/internal/logging"
)

// GH-6945: the webhook path picks the project by the Plane project ID, as the
// poll path does; the first project is only the fallback.
func TestHandlePlaneWorkItem_RoutesByPlaneProject(t *testing.T) {
	twoProjects := &config.Config{
		Projects: []*config.ProjectConfig{
			{Name: "web", Path: "/srv/repos/web", Plane: &config.ProjectPlaneConfig{ProjectID: "plane-proj-web"}},
			{Name: "api", Path: "/srv/repos/api", Plane: &config.ProjectPlaneConfig{ProjectID: "plane-proj-api"}},
		},
	}

	tests := []struct {
		name      string
		cfg       *config.Config
		projectID string
		want      string
	}{
		{name: "first plane project", cfg: twoProjects, projectID: "plane-proj-web", want: "/srv/repos/web"},
		{name: "second plane project", cfg: twoProjects, projectID: "plane-proj-api", want: "/srv/repos/api"},
		{name: "unknown plane project gives the first project", cfg: twoProjects, projectID: "plane-proj-other", want: "/srv/repos/web"},
		{name: "empty plane project gives the first project", cfg: twoProjects, projectID: "", want: "/srv/repos/web"},
		{name: "no project gives the empty path", cfg: &config.Config{}, projectID: "plane-proj-web", want: ""},
		{name: "nil config gives the empty path", cfg: nil, projectID: "plane-proj-web", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			item := &plane.WebhookWorkItemData{ID: "item-1", Name: "Fix it", ProjectID: tt.projectID}
			if got := planeWorkItemProjectPath(tt.cfg, item); got != tt.want {
				t.Errorf("planeWorkItemProjectPath(%q) = %q, want %q", tt.projectID, got, tt.want)
			}
		})
	}
}

// twoPlaneProjects is a config with two project entries, each paired with its
// own Plane project.
func twoPlaneProjects() *config.Config {
	return &config.Config{
		Projects: []*config.ProjectConfig{
			{Name: "web", Path: "/srv/repos/web", Plane: &config.ProjectPlaneConfig{ProjectID: "plane-proj-web"}},
			{Name: "api", Path: "/srv/repos/api", Plane: &config.ProjectPlaneConfig{ProjectID: "plane-proj-api"}},
		},
	}
}

// mutation pin: handlePlaneWorkItem passes p.defaultProjectPath() instead of planeWorkItemProjectPath -> this test fails
func TestHandlePlaneWorkItem_PassesRoutedPathToOrchestrator(t *testing.T) {
	var gotPath string
	p := &Pilot{
		config: twoPlaneProjects(),
		processPlaneTicket: func(_ context.Context, _ *plane.WebhookWorkItemData, projectPath string) error {
			gotPath = projectPath
			return nil
		},
	}

	item := &plane.WebhookWorkItemData{ID: "item-1", Name: "Fix it", ProjectID: "plane-proj-api"}
	if err := p.handlePlaneWorkItem(context.Background(), item); err != nil {
		t.Fatalf("handlePlaneWorkItem: %v", err)
	}
	if gotPath != "/srv/repos/api" {
		t.Errorf("project path = %q, want %q (the entry of the second Plane project)", gotPath, "/srv/repos/api")
	}
}

// mutation pin: defaultProjectPath indexes Projects[0].Path with no nil check, apart from the Plane fallback -> this test fails
func TestDefaultProjectPath_NilFirstProjectMatchesPlaneFallback(t *testing.T) {
	cfg := &config.Config{
		Projects: []*config.ProjectConfig{
			nil,
			{Name: "api", Path: "/srv/repos/api", Plane: &config.ProjectPlaneConfig{ProjectID: "plane-proj-api"}},
		},
	}
	p := &Pilot{config: cfg}

	var got string
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("defaultProjectPath panicked with a nil first project: %v", r)
			}
		}()
		got = p.defaultProjectPath()
	}()

	item := &plane.WebhookWorkItemData{ID: "item-1", ProjectID: "plane-proj-other"}
	if fallback := planeWorkItemProjectPath(cfg, item); got != fallback {
		t.Errorf("defaultProjectPath() = %q, Plane fallback = %q; want the same default", got, fallback)
	}
	if got != "" {
		t.Errorf("defaultProjectPath() = %q, want the empty path for a nil first project", got)
	}
}

// mutation pin: "Received Plane work item" logs with component "pilot" instead of "plane" -> this test fails
func TestHandlePlaneWorkItem_ReceivedLogUsesPlaneComponent(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "pilot.log")
	if err := logging.Init(&logging.Config{Level: "info", Format: "json", Output: logPath}); err != nil {
		t.Fatalf("logging.Init: %v", err)
	}
	t.Cleanup(func() { _ = logging.Init(logging.DefaultConfig()) })

	p := &Pilot{
		config: twoPlaneProjects(),
		processPlaneTicket: func(context.Context, *plane.WebhookWorkItemData, string) error {
			return nil
		},
	}
	item := &plane.WebhookWorkItemData{ID: "item-1", Name: "Fix it", ProjectID: "plane-proj-api"}
	if err := p.handlePlaneWorkItem(context.Background(), item); err != nil {
		t.Fatalf("handlePlaneWorkItem: %v", err)
	}

	f, err := os.Open(logPath)
	if err != nil {
		t.Fatalf("open log: %v", err)
	}
	defer func() { _ = f.Close() }()

	found := false
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var rec map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &rec); err != nil {
			continue
		}
		if rec["msg"] != "Received Plane work item" {
			continue
		}
		found = true
		if rec["component"] != "plane" {
			t.Errorf("component = %v, want %q (as the routing lines and the poll path)", rec["component"], "plane")
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read log: %v", err)
	}
	if !found {
		t.Fatal("no \"Received Plane work item\" log line")
	}
}
