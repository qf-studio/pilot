package pilot

import (
	"testing"

	"github.com/qf-studio/pilot/internal/adapters/plane"
	"github.com/qf-studio/pilot/internal/config"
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
