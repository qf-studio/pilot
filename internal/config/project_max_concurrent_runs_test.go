package config

import (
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

// TestEffectiveMaxConcurrentRuns_Default pins GH-6958: a project with no
// value, and a path that matches no project, take
// orchestrator.default_max_concurrent_runs, which is 3 when unset; the
// project value wins.
func TestEffectiveMaxConcurrentRuns_Default(t *testing.T) {
	tests := []struct {
		name        string
		globalRuns  int // orchestrator.default_max_concurrent_runs
		projectRuns int // projects[].max_concurrent_runs of /srv/web
		path        string
		want        int
	}{
		{name: "no value anywhere gives 3", path: "/srv/web", want: 3},
		{name: "global key 1 gives 1", globalRuns: 1, path: "/srv/web", want: 1},
		{name: "global key 2 gives 2", globalRuns: 2, path: "/srv/web", want: 2},
		{name: "global key 2 with project value 3 gives 3", globalRuns: 2, projectRuns: 3, path: "/srv/web", want: 3},
		{name: "project value 1 with global key 3 gives 1", globalRuns: 3, projectRuns: 1, path: "/srv/web", want: 1},
		{name: "project value 2 with no global key gives 2", projectRuns: 2, path: "/srv/web", want: 2},
		{name: "unknown path takes the global key", globalRuns: 1, projectRuns: 3, path: "/srv/other", want: 1},
		{name: "unknown path with no global key gives 3", projectRuns: 1, path: "/srv/other", want: 3},
		{name: "empty path takes the global key", globalRuns: 2, projectRuns: 1, path: "", want: 2},
		{name: "unvalidated global key above max gives 3", globalRuns: 7, path: "/srv/web", want: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := planeProjectCfg(&ProjectConfig{Name: "web", Path: "/srv/web", MaxConcurrentRuns: tt.projectRuns})
			cfg.Orchestrator.DefaultMaxConcurrentRuns = tt.globalRuns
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

// TestEffectiveMaxConcurrentRuns_NilOrchestrator: a config with no
// orchestrator block has no global key, so an unset project gives 3.
func TestEffectiveMaxConcurrentRuns_NilOrchestrator(t *testing.T) {
	cfg := &Config{Projects: []*ProjectConfig{{Name: "web", Path: "/srv/web"}}}
	if got := cfg.EffectiveMaxConcurrentRuns("/srv/web"); got != 3 {
		t.Errorf("EffectiveMaxConcurrentRuns(no orchestrator) = %d, want 3", got)
	}
}

// TestConfig_Validate_DefaultMaxConcurrentRuns covers the GH-6958 range
// check of orchestrator.default_max_concurrent_runs: 0 (unset), 1, 2 and 3
// pass; every other value is an error that names the key and the value.
func TestConfig_Validate_DefaultMaxConcurrentRuns(t *testing.T) {
	tests := []struct {
		name    string
		runs    int
		wantErr string // "" = valid
	}{
		{name: "unset", runs: 0},
		{name: "one", runs: 1},
		{name: "two", runs: 2},
		{name: "three", runs: 3},
		{name: "four", runs: 4, wantErr: "got 4"},
		{name: "negative", runs: -1, wantErr: "got -1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := planeProjectCfg(&ProjectConfig{Name: "web", Path: "/srv/web"})
			cfg.Orchestrator.DefaultMaxConcurrentRuns = tt.runs
			err := cfg.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate() = nil, want error containing %q", tt.wantErr)
			}
			for _, want := range []string{"orchestrator.default_max_concurrent_runs", "0 (unset), 1, 2 or 3", tt.wantErr} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Validate() = %v, want error containing %q", err, want)
				}
			}
		})
	}
}

func TestEffectiveMaxConcurrentRuns_Set(t *testing.T) {
	cfg := planeProjectCfg(
		&ProjectConfig{Name: "web", Path: "/srv/web"},
		&ProjectConfig{Name: "api", Path: "/srv/api", MaxConcurrentRuns: 2},
	)
	if got := cfg.EffectiveMaxConcurrentRuns("/srv/api"); got != 2 {
		t.Errorf("EffectiveMaxConcurrentRuns(/srv/api) = %d, want 2", got)
	}
	if got := cfg.EffectiveMaxConcurrentRuns("/srv/web"); got != 3 {
		t.Errorf("EffectiveMaxConcurrentRuns(/srv/web) = %d, want 3", got)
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

// TestDefaultMaxConcurrentRuns_YAMLRoundTrip pins the GH-6958 key
// orchestrator.default_max_concurrent_runs through Unmarshal and Marshal.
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
	cfg := DefaultConfig()
	if err := yaml.Unmarshal([]byte(doc), cfg); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got := cfg.Orchestrator.DefaultMaxConcurrentRuns; got != 1 {
		t.Fatalf("Orchestrator.DefaultMaxConcurrentRuns = %d, want 1", got)
	}
	if got := cfg.Orchestrator.MaxConcurrent; got != 3 {
		t.Errorf("Orchestrator.MaxConcurrent = %d, want the default 3", got)
	}

	out, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if !strings.Contains(string(out), "default_max_concurrent_runs: 1") {
		t.Fatalf("marshalled config lacks default_max_concurrent_runs: 1:\n%s", out)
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

	// A config file that sets max_concurrent keeps its value.
	kept := DefaultConfig()
	if err := yaml.Unmarshal([]byte("orchestrator:\n  max_concurrent: 2\n"), kept); err != nil {
		t.Fatalf("Unmarshal max_concurrent: %v", err)
	}
	if got := kept.Orchestrator.MaxConcurrent; got != 2 {
		t.Errorf("Orchestrator.MaxConcurrent = %d, want the file value 2", got)
	}
}
