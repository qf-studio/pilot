package executor

import (
	"testing"

	"github.com/qf-studio/pilot/internal/memory"
)

func TestBackendEventTypes(t *testing.T) {
	types := []BackendEventType{
		EventTypeInit,
		EventTypeText,
		EventTypeToolUse,
		EventTypeToolResult,
		EventTypeResult,
		EventTypeError,
		EventTypeProgress,
	}

	for _, eventType := range types {
		if eventType == "" {
			t.Error("event type should not be empty")
		}
	}
}

func TestBackendEvent(t *testing.T) {
	event := BackendEvent{
		Type:         EventTypeToolUse,
		Raw:          `{"type":"tool_use","name":"Read"}`,
		Phase:        "Exploring",
		Message:      "Reading files",
		ToolName:     "Read",
		ToolInput:    map[string]interface{}{"file_path": "/test.go"},
		TokensInput:  100,
		TokensOutput: 50,
		Model:        "claude-sonnet-4-6",
	}

	if event.Type != EventTypeToolUse {
		t.Errorf("Type = %q, want tool_use", event.Type)
	}
	if event.ToolName != "Read" {
		t.Errorf("ToolName = %q, want Read", event.ToolName)
	}
	if event.TokensInput != 100 {
		t.Errorf("TokensInput = %d, want 100", event.TokensInput)
	}
}

func TestBackendResult(t *testing.T) {
	result := &BackendResult{
		Success:      true,
		Output:       "Task completed",
		TokensInput:  1000,
		TokensOutput: 500,
		Model:        "claude-sonnet-4-6",
	}

	if !result.Success {
		t.Error("Success should be true")
	}
	if result.TokensInput+result.TokensOutput != 1500 {
		t.Errorf("Total tokens = %d, want 1500", result.TokensInput+result.TokensOutput)
	}
}

func TestDefaultBackendConfig(t *testing.T) {
	config := DefaultBackendConfig()

	if config == nil {
		t.Fatal("DefaultBackendConfig returned nil")
	}
	if config.Type != BackendTypeClaudeCode {
		t.Errorf("Type = %q, want %q", config.Type, BackendTypeClaudeCode)
	}
	if config.ClaudeCode == nil {
		t.Error("ClaudeCode config should not be nil")
	}
	if config.ClaudeCode.Command != "claude" {
		t.Errorf("ClaudeCode.Command = %q, want claude", config.ClaudeCode.Command)
	}
	if config.OpenCode == nil {
		t.Error("OpenCode config should not be nil")
	}
	if config.OpenCode.ServerURL != "http://127.0.0.1:4096" {
		t.Errorf("OpenCode.ServerURL = %q, want http://127.0.0.1:4096", config.OpenCode.ServerURL)
	}
	if config.MemoryInjection == nil {
		t.Fatal("MemoryInjection config should not be nil")
	}
	if !config.MemoryInjection.Enabled {
		t.Error("MemoryInjection.Enabled should default to true")
	}
	if config.MemoryInjection.MaxMemories != 5 {
		t.Errorf("MemoryInjection.MaxMemories = %d, want 5", config.MemoryInjection.MaxMemories)
	}
}

func TestDefaultMemoryInjectionConfig(t *testing.T) {
	config := DefaultMemoryInjectionConfig()

	if config == nil {
		t.Fatal("DefaultMemoryInjectionConfig returned nil")
	}
	if !config.Enabled {
		t.Error("Enabled should default to true")
	}
	if config.MaxMemories != 5 {
		t.Errorf("MaxMemories = %d, want 5", config.MaxMemories)
	}
}

func TestBackendConfigTypes(t *testing.T) {
	if BackendTypeClaudeCode != "claude-code" {
		t.Errorf("BackendTypeClaudeCode = %q, want claude-code", BackendTypeClaudeCode)
	}
	if BackendTypeOpenCode != "opencode" {
		t.Errorf("BackendTypeOpenCode = %q, want opencode", BackendTypeOpenCode)
	}
}

func TestClaudeCodeConfig(t *testing.T) {
	config := &ClaudeCodeConfig{
		Command:   "claude-custom",
		ExtraArgs: []string{"--flag1", "--flag2"},
	}

	if config.Command != "claude-custom" {
		t.Errorf("Command = %q, want claude-custom", config.Command)
	}
	if len(config.ExtraArgs) != 2 {
		t.Errorf("ExtraArgs length = %d, want 2", len(config.ExtraArgs))
	}
}

func TestOpenCodeConfig(t *testing.T) {
	config := &OpenCodeConfig{
		ServerURL:       "http://localhost:5000",
		Model:           "anthropic/claude-opus-4",
		Provider:        "anthropic",
		AutoStartServer: true,
		ServerCommand:   "opencode serve --port 5000",
		RequestTimeout:  "20m",
	}

	if config.ServerURL != "http://localhost:5000" {
		t.Errorf("ServerURL = %q, want http://localhost:5000", config.ServerURL)
	}
	if config.Model != "anthropic/claude-opus-4" {
		t.Errorf("Model = %q, want anthropic/claude-opus-4", config.Model)
	}
	if !config.AutoStartServer {
		t.Error("AutoStartServer should be true")
	}
	if config.RequestTimeout != "20m" {
		t.Errorf("RequestTimeout = %q, want 20m", config.RequestTimeout)
	}
}

func TestOpenCodeConfigEffectiveRequestTimeout(t *testing.T) {
	tests := []struct {
		name   string
		config *OpenCodeConfig
		want   string
	}{
		{name: "nil config fallback", config: nil, want: "10m0s"},
		{name: "empty timeout fallback", config: &OpenCodeConfig{}, want: "10m0s"},
		{name: "configured timeout used", config: &OpenCodeConfig{RequestTimeout: "20m"}, want: "20m0s"},
		{name: "invalid timeout falls back", config: &OpenCodeConfig{RequestTimeout: "nope"}, want: "10m0s"},
		{name: "zero timeout falls back", config: &OpenCodeConfig{RequestTimeout: "0s"}, want: "10m0s"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.config.EffectiveRequestTimeout().String()
			if got != tt.want {
				t.Fatalf("EffectiveRequestTimeout() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestResolveModel(t *testing.T) {
	tests := []struct {
		name     string
		config   *BackendConfig
		explicit string
		want     string
	}{
		{
			name:     "nil_config_returns_explicit",
			config:   nil,
			explicit: "claude-haiku-4-5-20251001",
			want:     "claude-haiku-4-5-20251001",
		},
		{
			name:     "empty_default_returns_explicit",
			config:   &BackendConfig{},
			explicit: "claude-haiku-4-5-20251001",
			want:     "claude-haiku-4-5-20251001",
		},
		{
			name:     "default_model_overrides",
			config:   &BackendConfig{DefaultModel: "glm-5.1"},
			explicit: "claude-haiku-4-5-20251001",
			want:     "glm-5.1",
		},
		{
			name:     "default_model_with_empty_explicit",
			config:   &BackendConfig{DefaultModel: "glm-5.1"},
			explicit: "",
			want:     "glm-5.1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.config.ResolveModel(tt.explicit)
			if got != tt.want {
				t.Errorf("ResolveModel(%q) = %q, want %q", tt.explicit, got, tt.want)
			}
		})
	}
}

func TestResolveAPIBaseURL(t *testing.T) {
	tests := []struct {
		name   string
		config *BackendConfig
		want   string
	}{
		{
			name:   "nil_config_returns_anthropic_default",
			config: nil,
			want:   "https://api.anthropic.com",
		},
		{
			name:   "empty_url_returns_anthropic_default",
			config: &BackendConfig{},
			want:   "https://api.anthropic.com",
		},
		{
			name:   "custom_url_overrides",
			config: &BackendConfig{APIBaseURL: "https://api.z.ai/api/anthropic"},
			want:   "https://api.z.ai/api/anthropic",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.config.ResolveAPIBaseURL()
			if got != tt.want {
				t.Errorf("ResolveAPIBaseURL() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestBackendConfigAPIAuthToken covers the GH-2371 field: default empty,
// and round-trips a plain value. Env expansion itself is done during
// config.Load (os.ExpandEnv) — tested separately in internal/config.
func TestBackendConfigAPIAuthToken(t *testing.T) {
	var zero BackendConfig
	if zero.APIAuthToken != "" {
		t.Errorf("zero-value APIAuthToken = %q, want empty", zero.APIAuthToken)
	}

	cfg := &BackendConfig{APIAuthToken: "zai-fake-token"}
	if cfg.APIAuthToken != "zai-fake-token" {
		t.Errorf("APIAuthToken = %q, want %q", cfg.APIAuthToken, "zai-fake-token")
	}
}

// TestDefaultModelRoutingConfig_TierValues pins the default model for every tier
// and the enabled flag (GH-5481). Hosted tenants inherit these values.
func TestDefaultModelRoutingConfig_TierValues(t *testing.T) {
	cfg := DefaultModelRoutingConfig()
	if cfg == nil {
		t.Fatal("DefaultModelRoutingConfig returned nil")
	}

	tests := []struct {
		tier string
		got  string
		want string
	}{
		{"trivial", cfg.Trivial, "claude-haiku-4-5-20251001"},
		{"simple", cfg.Simple, "claude-sonnet-5-6"},
		{"medium", cfg.Medium, "claude-sonnet-5-6"},
		{"complex", cfg.Complex, "claude-sonnet-5-6"},
	}
	for _, tt := range tests {
		t.Run(tt.tier, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("%s model = %q, want %q", tt.tier, tt.got, tt.want)
			}
		})
	}

	if !cfg.Enabled {
		t.Error("Enabled = false, want true")
	}
}

// TestDefaultSonnetModel_Value pins the shared default Sonnet id and checks
// that every executor default derived from it stays in sync.
func TestDefaultSonnetModel_Value(t *testing.T) {
	if DefaultSonnetModel != "claude-sonnet-5-6" {
		t.Errorf("DefaultSonnetModel = %q, want %q", DefaultSonnetModel, "claude-sonnet-5-6")
	}
	cfg := DefaultBackendConfig()
	if want := "anthropic/" + DefaultSonnetModel; cfg.OpenCode.Model != want {
		t.Errorf("OpenCode.Model = %q, want %q", cfg.OpenCode.Model, want)
	}
}

// TestDefaultSonnetModel_MatchesMemoryDefaultModel keeps the mirrored constant in
// step (GH-7179): memory cannot import executor, so the compiler does not.
func TestDefaultSonnetModel_MatchesMemoryDefaultModel(t *testing.T) {
	if memory.DefaultModel != DefaultSonnetModel {
		t.Errorf("memory.DefaultModel = %q, want DefaultSonnetModel %q", memory.DefaultModel, DefaultSonnetModel)
	}
}

func TestAcceptanceClassifier_Defaults(t *testing.T) {
	t.Setenv("TYPESAFE_API_KEY", "")
	var nilCfg *AcceptanceEvidenceConfig
	for name, c := range map[string]*AcceptanceEvidenceConfig{
		"nil":            nilCfg,
		"no classifier":  {},
		"empty provider": {Classifier: &AcceptanceClassifierConfig{}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := c.EffectiveClassifierProvider(); got != "regex" {
				t.Errorf("provider = %q, want regex", got)
			}
			if got := c.EffectiveMinConfidence(); got != 0.8 {
				t.Errorf("min confidence = %v, want 0.8", got)
			}
			if !c.EffectiveShadow() {
				t.Error("shadow should default to true")
			}
		})
	}
}

func TestAcceptanceClassifier_ProviderNeedsKey(t *testing.T) {
	c := &AcceptanceEvidenceConfig{Classifier: &AcceptanceClassifierConfig{Provider: "jev"}}

	t.Setenv("TYPESAFE_API_KEY", "")
	if got := c.EffectiveClassifierProvider(); got != "regex" {
		t.Errorf("jev without key = %q, want regex", got)
	}
	t.Setenv("TYPESAFE_API_KEY", "   ")
	if got := c.EffectiveClassifierProvider(); got != "regex" {
		t.Errorf("jev with blank key = %q, want regex", got)
	}
	t.Setenv("TYPESAFE_API_KEY", "fake-api-key")
	if got := c.EffectiveClassifierProvider(); got != "jev" {
		t.Errorf("jev with key = %q, want jev", got)
	}

	// Key alone never enables jev.
	r := &AcceptanceEvidenceConfig{Classifier: &AcceptanceClassifierConfig{Provider: "regex"}}
	if got := r.EffectiveClassifierProvider(); got != "regex" {
		t.Errorf("regex provider with key = %q, want regex", got)
	}
	if got := (&AcceptanceEvidenceConfig{Classifier: &AcceptanceClassifierConfig{Provider: "bogus"}}).EffectiveClassifierProvider(); got != "regex" {
		t.Errorf("unknown provider = %q, want regex", got)
	}
}

func TestAcceptanceClassifier_MinConfidenceAndShadow(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	b := func(v bool) *bool { return &v }
	nan := func() float64 { z := 0.0; return z / z }()

	tests := []struct {
		name string
		in   *float64
		want float64
	}{
		{"valid", f(0.6), 0.6},
		{"zero", f(0), 0},
		{"one", f(1), 1},
		{"negative", f(-0.1), 0.8},
		{"above one", f(1.5), 0.8},
		{"nan", f(nan), 0.8},
		{"unset", nil, 0.8},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &AcceptanceEvidenceConfig{Classifier: &AcceptanceClassifierConfig{MinConfidence: tt.in}}
			if got := c.EffectiveMinConfidence(); got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}

	off := &AcceptanceEvidenceConfig{Classifier: &AcceptanceClassifierConfig{Shadow: b(false)}}
	if off.EffectiveShadow() {
		t.Error("explicit shadow:false should be honoured")
	}
}
