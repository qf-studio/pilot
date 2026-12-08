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

func TestEffectiveMaxConcurrentRuns_Default(t *testing.T) {
	cfg := planeProjectCfg(&ProjectConfig{Name: "web", Path: "/srv/web"})
	if got := cfg.EffectiveMaxConcurrentRuns("/srv/web"); got != 1 {
		t.Errorf("EffectiveMaxConcurrentRuns(unset) = %d, want 1", got)
	}
	var nilCfg *Config
	if got := nilCfg.EffectiveMaxConcurrentRuns("/srv/web"); got != 1 {
		t.Errorf("nil config EffectiveMaxConcurrentRuns = %d, want 1", got)
	}
}

func TestEffectiveMaxConcurrentRuns_UnknownPath(t *testing.T) {
	cfg := planeProjectCfg(&ProjectConfig{Name: "web", Path: "/srv/web", MaxConcurrentRuns: 2})
	for _, path := range []string{"/srv/other", ""} {
		if got := cfg.EffectiveMaxConcurrentRuns(path); got != 1 {
			t.Errorf("EffectiveMaxConcurrentRuns(%q) = %d, want 1", path, got)
		}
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
	if got := cfg.EffectiveMaxConcurrentRuns("/srv/web"); got != 1 {
		t.Errorf("EffectiveMaxConcurrentRuns(/srv/web) = %d, want 1", got)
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
	if got := back.EffectiveMaxConcurrentRuns("/srv/web"); got != 1 {
		t.Errorf("round trip EffectiveMaxConcurrentRuns(/srv/web) = %d, want 1", got)
	}
}
