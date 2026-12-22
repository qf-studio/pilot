package executor

import "testing"

// GH-7197: executor.session_model is the model of chat turns and of the
// Navigator bootstrap; with no value the model is the one of before the key.
func TestSessionModel_ChatTurnModel(t *testing.T) {
	tests := []struct {
		name   string
		config *BackendConfig
		want   string
	}{
		{name: "no config", config: nil, want: ""},
		{name: "claude-code with no key", config: &BackendConfig{Type: BackendTypeClaudeCode}, want: ""},
		{name: "claude-code with only default_model", config: &BackendConfig{Type: BackendTypeClaudeCode, DefaultModel: "default-model"}, want: ""},
		{name: "claude-code with the key", config: &BackendConfig{Type: BackendTypeClaudeCode, SessionModel: "session-model"}, want: "session-model"},
		{name: "claude-code with the key and default_model", config: &BackendConfig{Type: BackendTypeClaudeCode, SessionModel: "session-model", DefaultModel: "default-model"}, want: "session-model"},
		{name: "a different backend with only default_model", config: &BackendConfig{Type: BackendTypeOpenCode, DefaultModel: "default-model"}, want: "default-model"},
		{name: "a different backend with the key and default_model", config: &BackendConfig{Type: BackendTypeOpenCode, SessionModel: "session-model", DefaultModel: "default-model"}, want: "session-model"},
		{name: "spaces around the value are trimmed", config: &BackendConfig{Type: BackendTypeClaudeCode, SessionModel: "  session-model "}, want: "session-model"},
		{name: "only spaces on claude-code", config: &BackendConfig{Type: BackendTypeClaudeCode, SessionModel: "   "}, want: ""},
		{name: "only spaces on a different backend", config: &BackendConfig{Type: BackendTypeOpenCode, SessionModel: "   ", DefaultModel: "default-model"}, want: "default-model"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &Runner{config: tt.config}
			if got := r.chatTurnModel(); got != tt.want {
				t.Errorf("chatTurnModel() = %q, want %q", got, tt.want)
			}
		})
	}
}

// GH-7197: the key changes no helper and no ticket. The effort classifier keeps
// its configured model, the other helpers keep their defaults, and a routed
// ticket gets the model of its level.
func TestSessionModel_LeavesHelpersAndTicketsAlone(t *testing.T) {
	newRunner := func(sessionModel string) *Runner {
		t.Helper()
		r, err := NewRunnerWithConfig(&BackendConfig{
			Type:         BackendTypeClaudeCode,
			SessionModel: sessionModel,
			ModelRouting: &ModelRoutingConfig{
				Enabled: true,
				Trivial: "trivial-model",
				Simple:  "simple-model",
				Medium:  "medium-model",
				Complex: "complex-model",
			},
			EffortClassifier: &EffortClassifierConfig{Enabled: true, Model: "classifier-model"},
			Decompose:        &DecomposeConfig{Enabled: true},
		})
		if err != nil {
			t.Fatalf("NewRunnerWithConfig: %v", err)
		}
		return r
	}
	r, plain := newRunner("session-model"), newRunner("")

	if r.modelRouter.effortClassifier == nil {
		t.Fatal("no effort classifier")
	}
	if got := r.modelRouter.effortClassifier.model; got != "classifier-model" {
		t.Errorf("effort classifier model = %q, want classifier-model", got)
	}
	if got, want := r.decomposer.classifier.model, plain.decomposer.classifier.model; got != want {
		t.Errorf("complexity classifier model = %q, want %q", got, want)
	}
	if got, want := r.fallbackModelName(), plain.fallbackModelName(); got != want {
		t.Errorf("fallbackModelName() = %q, want %q", got, want)
	}
	if got := r.config.ResolveModel("helper-model"); got != "helper-model" {
		t.Errorf("ResolveModel() = %q, want helper-model", got)
	}

	// The routed model of a ticket, with no call of the LLM classifier.
	r.modelRouter.SetEffortClassifier(nil)
	task := &Task{ID: "GH-7197-test", Title: "tiny", Description: "one liner"}
	want := r.modelRouter.GetModelForComplexity(DetectComplexity(task))
	if want == "" || want == "session-model" {
		t.Fatalf("model of the level = %q", want)
	}
	if got := r.resolveSelectedModel(task); got != want {
		t.Errorf("resolveSelectedModel() = %q, want %q", got, want)
	}
}
