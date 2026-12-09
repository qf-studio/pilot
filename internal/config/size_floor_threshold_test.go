package config

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLoad_SizeFloorThreshold covers GH-6980: orchestrator.autopilot.
// size_floor_threshold reaches the autopilot config through the real loader,
// and a config without the key keeps the default 500.
func TestLoad_SizeFloorThreshold(t *testing.T) {
	cases := []struct {
		name          string
		yaml          string
		wantField     int // -1: do not check the raw field
		wantEffective int
	}{
		{
			name: "key set to 1000",
			yaml: `
version: "1.0"
orchestrator:
  autopilot:
    enabled: true
    size_floor_threshold: 1000
`,
			wantField:     1000,
			wantEffective: 1000,
		},
		{
			name: "no key gives the default",
			yaml: `
version: "1.0"
orchestrator:
  autopilot:
    enabled: true
`,
			wantField:     -1,
			wantEffective: 500,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(configPath, []byte(tc.yaml), 0644); err != nil {
				t.Fatalf("write config: %v", err)
			}
			cfg, err := Load(configPath)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Orchestrator == nil || cfg.Orchestrator.Autopilot == nil {
				t.Fatal("Orchestrator.Autopilot is nil")
			}
			ap := cfg.Orchestrator.Autopilot
			if tc.wantField >= 0 && ap.SizeFloorThreshold != tc.wantField {
				t.Errorf("SizeFloorThreshold = %d, want %d", ap.SizeFloorThreshold, tc.wantField)
			}
			if got := ap.EffectiveSizeFloorThreshold(); got != tc.wantEffective {
				t.Errorf("EffectiveSizeFloorThreshold() = %d, want %d", got, tc.wantEffective)
			}
		})
	}
}
