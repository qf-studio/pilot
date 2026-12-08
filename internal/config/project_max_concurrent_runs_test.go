package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestConfig_Validate_ProjectMaxConcurrentRuns covers the GH-6806 range
// check: 0 (unset), 1, 2 and 3 pass (3 since GH-6941); every other value
// names the project.
func TestConfig_Validate_ProjectMaxConcurrentRuns(t *testing.T) {
	tests := []struct {
		name        string
		runs        int
		errContains []string // nil = valid
	}{
		{name: "unset", runs: 0},
		{name: "one", runs: 1},
		{name: "two", runs: 2},
		{name: "three", runs: 3},
		{name: "negative", runs: -1, errContains: []string{"projects[1] (api)", "max_concurrent_runs", "0 (unset), 1, 2 or 3", "got -1"}},
		{name: "four", runs: 4, errContains: []string{"projects[1] (api)", "max_concurrent_runs", "0 (unset), 1, 2 or 3", "got 4"}},
		{name: "five", runs: 5, errContains: []string{"projects[1] (api)", "max_concurrent_runs", "0 (unset), 1, 2 or 3", "got 5"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := planeProjectCfg(
				&ProjectConfig{Name: "web", Path: "/srv/web"},
				&ProjectConfig{Name: "api", Path: "/srv/api", MaxConcurrentRuns: tt.runs},
			)
			err := cfg.Validate()
			if tt.errContains == nil {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate() = nil, want error containing %q", tt.errContains)
			}
			for _, want := range tt.errContains {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Validate() = %v, want error containing %q", err, want)
				}
			}
		})
	}
}

// TestEffectiveMaxConcurrentRuns_OrchestratorDefault covers GH-6942: a
// project value of 1 or more wins; a project with no value and a path that
// matches no project take orchestrator.default_max_concurrent_runs, which is 3
// when unset.
func TestEffectiveMaxConcurrentRuns_OrchestratorDefault(t *testing.T) {
	tests := []struct {
		name    string
		global  int // orchestrator.default_max_concurrent_runs; 0 = unset
		nilOrch bool
		project int // projects[].max_concurrent_runs of /srv/api; 0 = unset
		path    string
		want    int
	}{
		{name: "no value anywhere gives 3", path: "/srv/api", want: 3},
		{name: "no orchestrator block gives 3", nilOrch: true, path: "/srv/api", want: 3},
		{name: "global 1 gives 1", global: 1, path: "/srv/api", want: 1},
		{name: "global 2 gives 2", global: 2, path: "/srv/api", want: 2},
		{name: "global 2 with project 3 gives 3", global: 2, project: 3, path: "/srv/api", want: 3},
		{name: "project 1 with global 3 gives 1", global: 3, project: 1, path: "/srv/api", want: 1},
		{name: "project 2 with global unset gives 2", project: 2, path: "/srv/api", want: 2},
		{name: "unknown path takes the global key", global: 2, project: 1, path: "/srv/other", want: 2},
		{name: "empty path takes the global key", global: 1, project: 3, path: "", want: 1},
		{name: "unknown path with no global gives 3", project: 1, path: "/srv/other", want: 3},
		{name: "global above max gives 3", global: 7, path: "/srv/api", want: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := planeProjectCfg(
				&ProjectConfig{Name: "web", Path: "/srv/web"},
				&ProjectConfig{Name: "api", Path: "/srv/api", MaxConcurrentRuns: tt.project},
			)
			if tt.nilOrch {
				cfg.Orchestrator = nil
			} else {
				cfg.Orchestrator.DefaultMaxConcurrentRuns = tt.global
			}
			if got := cfg.EffectiveMaxConcurrentRuns(tt.path); got != tt.want {
				t.Errorf("EffectiveMaxConcurrentRuns(%q) = %d, want %d", tt.path, got, tt.want)
			}
		})
	}
}

func TestEffectiveMaxConcurrentRuns_NilConfig(t *testing.T) {
	var nilCfg *Config
	if got := nilCfg.EffectiveMaxConcurrentRuns("/srv/web"); got != 1 {
		t.Errorf("nil config EffectiveMaxConcurrentRuns = %d, want 1", got)
	}
}

// TestConfig_Validate_DefaultMaxConcurrentRuns covers the GH-6942 range check
// of orchestrator.default_max_concurrent_runs: 0 (unset), 1, 2 and 3 pass;
// every other value is an error that names the key and the value.
func TestConfig_Validate_DefaultMaxConcurrentRuns(t *testing.T) {
	tests := []struct {
		name        string
		runs        int
		errContains []string // nil = valid
	}{
		{name: "unset", runs: 0},
		{name: "one", runs: 1},
		{name: "two", runs: 2},
		{name: "three", runs: 3},
		{name: "negative", runs: -1, errContains: []string{"orchestrator.default_max_concurrent_runs", "0 (unset), 1, 2 or 3", "got -1"}},
		{name: "four", runs: 4, errContains: []string{"orchestrator.default_max_concurrent_runs", "0 (unset), 1, 2 or 3", "got 4"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := planeProjectCfg(&ProjectConfig{Name: "web", Path: "/srv/web"})
			cfg.Orchestrator.DefaultMaxConcurrentRuns = tt.runs
			err := cfg.Validate()
			if tt.errContains == nil {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate() = nil, want error containing %q", tt.errContains)
			}
			for _, want := range tt.errContains {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Validate() = %v, want error containing %q", err, want)
				}
			}
		})
	}
}

// TestLoad_MaxConcurrentDefaults covers GH-6942 through Load: a file with no
// orchestrator.max_concurrent gets 3, a file that sets it keeps its value.
func TestLoad_MaxConcurrentDefaults(t *testing.T) {
	tests := []struct {
		name string
		doc  string
		want int
	}{
		{name: "unset gives 3", doc: "orchestrator:\n  model: claude-sonnet-5-5\n", want: 3},
		{name: "set keeps value", doc: "orchestrator:\n  max_concurrent: 2\n", want: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(tt.doc), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := cfg.Orchestrator.MaxConcurrent; got != tt.want {
				t.Errorf("Orchestrator.MaxConcurrent = %d, want %d", got, tt.want)
			}
		})
	}
}

// TestEffectiveMaxConcurrentRuns_Three pins GH-6941: the value 3 is used as is.
func TestEffectiveMaxConcurrentRuns_Three(t *testing.T) {
	cfg := planeProjectCfg(&ProjectConfig{Name: "api", Path: "/srv/api", MaxConcurrentRuns: 3})
	if got := cfg.EffectiveMaxConcurrentRuns("/srv/api"); got != 3 {
		t.Errorf("EffectiveMaxConcurrentRuns(3) = %d, want 3", got)
	}
}

// TestEffectiveMaxConcurrentRuns_AboveMax covers a config that was not
// validated (GH-6824): a value above 3 gives 3 (GH-6941).
func TestEffectiveMaxConcurrentRuns_AboveMax(t *testing.T) {
	cfg := planeProjectCfg(&ProjectConfig{Name: "api", Path: "/srv/api", MaxConcurrentRuns: 7})
	if got := cfg.EffectiveMaxConcurrentRuns("/srv/api"); got != 3 {
		t.Errorf("EffectiveMaxConcurrentRuns(7) = %d, want 3", got)
	}
}

func TestEffectiveMaxConcurrentRuns_YAMLRoundTrip(t *testing.T) {
	const doc = `
projects:
  - name: web
    path: /srv/web
  - name: api
    path: /srv/api
    max_concurrent_runs: 2
`
	var cfg Config
	if err := yaml.Unmarshal([]byte(doc), &cfg); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got := cfg.EffectiveMaxConcurrentRuns("/srv/api"); got != 2 {
		t.Fatalf("EffectiveMaxConcurrentRuns(/srv/api) = %d, want 2", got)
	}

	out, err := yaml.Marshal(&cfg)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if n := strings.Count(string(out), "max_concurrent_runs:"); n != 1 {
		t.Fatalf("marshalled max_concurrent_runs %d times, want 1 (omitempty for unset):\n%s", n, out)
	}
	var back Config
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatalf("Unmarshal round trip: %v", err)
	}
	if got := back.EffectiveMaxConcurrentRuns("/srv/api"); got != 2 {
		t.Errorf("round trip EffectiveMaxConcurrentRuns(/srv/api) = %d, want 2", got)
	}
	if got := back.EffectiveMaxConcurrentRuns("/srv/web"); got != 3 {
		t.Errorf("round trip EffectiveMaxConcurrentRuns(/srv/web) = %d, want 3", got)
	}
}

// TestDefaultMaxConcurrentRuns_YAMLRoundTrip covers GH-6942: the key
// orchestrator.default_max_concurrent_runs survives a YAML round trip and
// reaches EffectiveMaxConcurrentRuns; unset it is not marshalled.
func TestDefaultMaxConcurrentRuns_YAMLRoundTrip(t *testing.T) {
	const doc = `
orchestrator:
  default_max_concurrent_runs: 1
projects:
  - name: web
    path: /srv/web
  - name: api
    path: /srv/api
    max_concurrent_runs: 2
`
	var cfg Config
	if err := yaml.Unmarshal([]byte(doc), &cfg); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got := cfg.Orchestrator.DefaultMaxConcurrentRuns; got != 1 {
		t.Fatalf("DefaultMaxConcurrentRuns = %d, want 1", got)
	}

	out, err := yaml.Marshal(&cfg)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if n := strings.Count(string(out), "default_max_concurrent_runs: 1"); n != 1 {
		t.Fatalf("marshalled default_max_concurrent_runs %d times, want 1:\n%s", n, out)
	}
	var back Config
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatalf("Unmarshal round trip: %v", err)
	}
	if got := back.EffectiveMaxConcurrentRuns("/srv/web"); got != 1 {
		t.Errorf("round trip EffectiveMaxConcurrentRuns(/srv/web) = %d, want 1", got)
	}
	if got := back.EffectiveMaxConcurrentRuns("/srv/api"); got != 2 {
		t.Errorf("round trip EffectiveMaxConcurrentRuns(/srv/api) = %d, want 2", got)
	}

	unset, err := yaml.Marshal(&OrchestratorConfig{MaxConcurrent: 3})
	if err != nil {
		t.Fatalf("Marshal unset: %v", err)
	}
	if strings.Contains(string(unset), "default_max_concurrent_runs") {
		t.Errorf("unset key marshalled (want omitempty):\n%s", unset)
	}
}
