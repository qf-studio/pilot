package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/qf-studio/pilot/internal/typesafe"
)

// fakeAsker is a scripted typesafe.Asker; no test here touches the network.
type fakeAsker struct {
	answers map[string]typesafe.Answer
	err     error

	calls     int
	gotState  any
	gotQuests map[string]typesafe.Question
}

func (f *fakeAsker) Ask(_ context.Context, state any, questions map[string]typesafe.Question) (typesafe.Answers, error) {
	f.calls++
	f.gotState = state
	f.gotQuests = questions
	if f.err != nil {
		return typesafe.Answers{}, f.err
	}
	return typesafe.Answers{Answers: f.answers}, nil
}

func choice(c string, conf float64) typesafe.Answer {
	return typesafe.Answer{Type: "choice", Choice: c, Confidence: conf}
}

const (
	pasteItemText    = "paste the output of `go vet ./...`"
	guardItemText    = "After replacing the guard in foo.go, TestGuard must fail"
	mutationItemText = "delete line 42 in foo.go -> TestFoo fails"
)

func TestAcceptanceClassifier_JevMerge(t *testing.T) {
	tests := []struct {
		name       string
		criteria   string
		answers    map[string]typesafe.Answer
		shadow     bool
		wantKind   AcceptanceItemKind
		wantTarget string
		wantReason typesafe.Reason
		wantWould  typesafe.Reason
	}{
		{
			name:       "override at 0.9",
			criteria:   pasteItemText,
			answers:    map[string]typesafe.Answer{"kind_1": choice("other", 0.9)},
			wantKind:   AcceptanceItemOther,
			wantReason: typesafe.ReasonOverrode,
			wantWould:  typesafe.ReasonOverrode,
		},
		{
			name:       "keep regex at 0.5",
			criteria:   pasteItemText,
			answers:    map[string]typesafe.Answer{"kind_1": choice("other", 0.5)},
			wantKind:   AcceptanceItemPasteOutput,
			wantReason: typesafe.ReasonLowConfidence,
			wantWould:  typesafe.ReasonLowConfidence,
		},
		{
			name:       "equal kinds agree",
			criteria:   pasteItemText,
			answers:    map[string]typesafe.Answer{"kind_1": choice("paste_output", 0.95)},
			wantKind:   AcceptanceItemPasteOutput,
			wantReason: typesafe.ReasonAgreed,
			wantWould:  typesafe.ReasonAgreed,
		},
		{
			name:       "shadow keeps regex and records would-be reason",
			criteria:   pasteItemText,
			answers:    map[string]typesafe.Answer{"kind_1": choice("other", 0.9)},
			shadow:     true,
			wantKind:   AcceptanceItemPasteOutput,
			wantReason: typesafe.ReasonShadow,
			wantWould:  typesafe.ReasonOverrode,
		},
		{
			name:       "shadow with agreement still reports agreed",
			criteria:   pasteItemText,
			answers:    map[string]typesafe.Answer{"kind_1": choice("paste_output", 0.95)},
			shadow:     true,
			wantKind:   AcceptanceItemPasteOutput,
			wantReason: typesafe.ReasonAgreed,
			wantWould:  typesafe.ReasonAgreed,
		},
		{
			name:     "mutation with target none keeps regex whole",
			criteria: guardItemText,
			answers: map[string]typesafe.Answer{
				"kind_1":   choice("mutation", 0.9),
				"target_1": choice("none", 0.95),
			},
			wantKind:   AcceptanceItemOther,
			wantReason: typesafe.ReasonLowConfidence,
			wantWould:  typesafe.ReasonLowConfidence,
		},
		{
			name:     "mutation with target below min_confidence keeps regex whole",
			criteria: guardItemText,
			answers: map[string]typesafe.Answer{
				"kind_1":   choice("mutation", 0.9),
				"target_1": choice("TestGuard", 0.5),
			},
			wantKind:   AcceptanceItemOther,
			wantReason: typesafe.ReasonLowConfidence,
			wantWould:  typesafe.ReasonLowConfidence,
		},
		{
			name:     "mutation with target outside the offered tokens keeps regex whole",
			criteria: guardItemText,
			answers: map[string]typesafe.Answer{
				"kind_1":   choice("mutation", 0.9),
				"target_1": choice("TestInvented", 0.99),
			},
			wantKind:   AcceptanceItemOther,
			wantReason: typesafe.ReasonLowConfidence,
			wantWould:  typesafe.ReasonLowConfidence,
		},
		{
			name:       "mutation on an item with no test token keeps regex whole",
			criteria:   "the guard in foo.go is replaced and the suite notices",
			answers:    map[string]typesafe.Answer{"kind_1": choice("mutation", 0.9)},
			wantKind:   AcceptanceItemOther,
			wantReason: typesafe.ReasonLowConfidence,
			wantWould:  typesafe.ReasonLowConfidence,
		},
		{
			name:     "valid mutation target sets MutationTarget byte-for-byte",
			criteria: guardItemText,
			answers: map[string]typesafe.Answer{
				"kind_1":   choice("mutation", 0.9),
				"target_1": choice("TestGuard", 0.9),
			},
			wantKind:   AcceptanceItemMutation,
			wantTarget: "TestGuard",
			wantReason: typesafe.ReasonOverrode,
			wantWould:  typesafe.ReasonOverrode,
		},
		{
			name:     "shadow never applies a mutation override",
			criteria: guardItemText,
			answers: map[string]typesafe.Answer{
				"kind_1":   choice("mutation", 0.9),
				"target_1": choice("TestGuard", 0.9),
			},
			shadow:     true,
			wantKind:   AcceptanceItemOther,
			wantReason: typesafe.ReasonShadow,
			wantWould:  typesafe.ReasonOverrode,
		},
		{
			name:       "paste_output without commands keeps regex whole",
			criteria:   "run the whole suite and show what happens",
			answers:    map[string]typesafe.Answer{"kind_1": choice("paste_output", 0.9)},
			wantKind:   AcceptanceItemOther,
			wantReason: typesafe.ReasonLowConfidence,
			wantWould:  typesafe.ReasonLowConfidence,
		},
		{
			name:       "paste_output takes commands from backtick spans",
			criteria:   "Make sure `go build ./...` is fine",
			answers:    map[string]typesafe.Answer{"kind_1": choice("paste_output", 0.9)},
			wantKind:   AcceptanceItemPasteOutput,
			wantReason: typesafe.ReasonOverrode,
			wantWould:  typesafe.ReasonOverrode,
		},
		{
			name:       "regex mutation shape is never overridden to paste_output (#5486)",
			criteria:   "delete the output line in `foo.go` line 42 -> TestFoo fails",
			answers:    map[string]typesafe.Answer{"kind_1": choice("paste_output", 0.99)},
			wantKind:   AcceptanceItemMutation,
			wantTarget: "TestFoo",
			wantReason: typesafe.ReasonLowConfidence,
			wantWould:  typesafe.ReasonLowConfidence,
		},
		{
			name:       "regex mutation with a backtick span stays mutation with no commands at high-confidence paste_output (#5486)",
			criteria:   "delete the nil check in `internal/executor/lifecycle.go` -> TestX fails",
			answers:    map[string]typesafe.Answer{"kind_1": choice("paste_output", 0.99)},
			wantKind:   AcceptanceItemMutation,
			wantTarget: "TestX",
			wantReason: typesafe.ReasonLowConfidence,
			wantWould:  typesafe.ReasonLowConfidence,
		},
		{
			name:       "invalid choice is an error and keeps regex",
			criteria:   pasteItemText,
			answers:    map[string]typesafe.Answer{"kind_1": choice("banana", 0.99)},
			wantKind:   AcceptanceItemPasteOutput,
			wantReason: typesafe.ReasonError,
			wantWould:  typesafe.ReasonError,
		},
		{
			name:       "missing answer is an error and keeps regex",
			criteria:   mutationItemText,
			answers:    map[string]typesafe.Answer{},
			wantKind:   AcceptanceItemMutation,
			wantTarget: "TestFoo",
			wantReason: typesafe.ReasonError,
			wantWould:  typesafe.ReasonError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			asker := &fakeAsker{answers: tt.answers}
			c := &jevAcceptanceClassifier{asker: asker, minConfidence: 0.8, shadow: tt.shadow}
			items, stats := c.Classify(context.Background(), []string{tt.criteria})

			if asker.calls != 1 {
				t.Fatalf("Ask calls = %d, want 1", asker.calls)
			}
			if len(items) != 1 {
				t.Fatalf("items = %d, want 1", len(items))
			}
			got := items[0]
			if got.Kind != tt.wantKind {
				t.Errorf("Kind = %q, want %q", got.Kind, tt.wantKind)
			}
			if got.MutationTarget != tt.wantTarget {
				t.Errorf("MutationTarget = %q, want %q", got.MutationTarget, tt.wantTarget)
			}
			if tt.wantKind == AcceptanceItemMutation && len(got.Commands) != 0 {
				t.Errorf("Commands = %v, want none for a mutation item", got.Commands)
			}
			if stats.Reasons[0] != tt.wantReason {
				t.Errorf("Reason = %q, want %q", stats.Reasons[0], tt.wantReason)
			}
			if stats.WouldBe[0] != tt.wantWould {
				t.Errorf("WouldBe = %q, want %q", stats.WouldBe[0], tt.wantWould)
			}
			if stats.Shadow != tt.shadow || stats.Classifier != AcceptanceClassifierJev || stats.Items != 1 {
				t.Errorf("stats header = %+v", stats)
			}
			if tt.wantWould == typesafe.ReasonOverrode && stats.Overrode != 1 {
				t.Errorf("Overrode = %d, want 1 (would-be overrides count in shadow)", stats.Overrode)
			}
		})
	}
}

func TestAcceptanceClassifier_JevPasteOutputPrefersAllowlistedSpans(t *testing.T) {
	tests := []struct {
		name     string
		criteria string
		wantCmds []string
	}{
		{
			name:     "one allowlisted span and one prose span",
			criteria: "`go test ./internal/x/` shows the `--topo-order` flag in the output",
			wantCmds: []string{"go test ./internal/x/"},
		},
		{
			name:     "two allowlisted spans and one prose span keep text order",
			criteria: "`go build ./...` and then `go vet ./...` print nothing about `--topo-order`",
			wantCmds: []string{"go build ./...", "go vet ./..."},
		},
		{
			name:     "no allowlisted span keeps every span",
			criteria: "the log shows `--topo-order` next to `topoSort(x)`",
			wantCmds: []string{"--topo-order", "topoSort(x)"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if rx := ClassifyAcceptanceItem(tt.criteria); rx.Kind != AcceptanceItemOther {
				t.Fatalf("regex Kind = %q, want %q (the case must exercise the Jev upgrade)", rx.Kind, AcceptanceItemOther)
			}
			asker := &fakeAsker{answers: map[string]typesafe.Answer{"kind_1": choice("paste_output", 0.9)}}
			c := &jevAcceptanceClassifier{asker: asker, minConfidence: 0.8}
			items, stats := c.Classify(context.Background(), []string{tt.criteria})

			if len(items) != 1 {
				t.Fatalf("items = %d, want 1", len(items))
			}
			got := items[0]
			if got.Kind != AcceptanceItemPasteOutput {
				t.Errorf("Kind = %q, want %q", got.Kind, AcceptanceItemPasteOutput)
			}
			if stats.Reasons[0] != typesafe.ReasonOverrode {
				t.Errorf("Reason = %q, want %q", stats.Reasons[0], typesafe.ReasonOverrode)
			}
			if strings.Join(got.Commands, "\n") != strings.Join(tt.wantCmds, "\n") || len(got.Commands) != len(tt.wantCmds) {
				t.Errorf("Commands = %q, want %q", got.Commands, tt.wantCmds)
			}
		})
	}
}

func TestAcceptanceClassifier_JevAskErrorKeepsRegex(t *testing.T) {
	asker := &fakeAsker{err: errors.New("typesafe: status 529")}
	c := &jevAcceptanceClassifier{asker: asker, minConfidence: 0.8}
	criteria := []string{pasteItemText, mutationItemText, "nothing to see"}

	items, stats := c.Classify(context.Background(), criteria)

	want := ParseAcceptanceItems(criteria)
	if len(items) != len(want) {
		t.Fatalf("items = %d, want %d", len(items), len(want))
	}
	for i := range want {
		if items[i].Kind != want[i].Kind || items[i].MutationTarget != want[i].MutationTarget {
			t.Errorf("item %d = %+v, want regex %+v", i, items[i], want[i])
		}
		if stats.Reasons[i] != typesafe.ReasonError {
			t.Errorf("reason %d = %q, want error", i, stats.Reasons[i])
		}
	}
	if stats.Errors != 1 {
		t.Errorf("Errors = %d, want 1", stats.Errors)
	}
}

func TestAcceptanceClassifier_JevQuestionsAndRedactedState(t *testing.T) {
	asker := &fakeAsker{answers: map[string]typesafe.Answer{}}
	c := &jevAcceptanceClassifier{asker: asker, minConfidence: 0.8, shadow: true}
	long := strings.Repeat("x", 2*maxAcceptanceItemChars)
	criteria := []string{
		"pass token=abc123secret and TestA, TestB, TestA must fail",
		long,
		"no test names here",
	}
	c.Classify(context.Background(), criteria)

	if asker.calls != 1 {
		t.Fatalf("Ask calls = %d, want 1 per task", asker.calls)
	}
	state, ok := asker.gotState.(map[string]any)
	if !ok {
		t.Fatalf("state type = %T", asker.gotState)
	}
	texts, ok := state["items"].(map[string]string)
	if !ok {
		t.Fatalf("state[items] type = %T", state["items"])
	}
	if strings.Contains(texts["1"], "abc123secret") || !strings.Contains(texts["1"], "[redacted]") {
		t.Errorf("item 1 not redacted: %q", texts["1"])
	}
	if got := len([]rune(texts["2"])); got != maxAcceptanceItemChars {
		t.Errorf("item 2 length = %d, want cap %d", got, maxAcceptanceItemChars)
	}

	for _, key := range []string{"kind_1", "kind_2", "kind_3", "target_1"} {
		if _, ok := asker.gotQuests[key]; !ok {
			t.Errorf("missing question %s", key)
		}
	}
	for _, key := range []string{"target_2", "target_3"} {
		if _, ok := asker.gotQuests[key]; ok {
			t.Errorf("unexpected question %s", key)
		}
	}
	kind, _ := asker.gotQuests["kind_1"].Criteria.(map[string]any)
	for _, opt := range []string{"mutation", "paste_output", "other"} {
		if _, ok := kind[opt]; !ok {
			t.Errorf("kind_1 missing option %q", opt)
		}
	}
	target, _ := asker.gotQuests["target_1"].Criteria.(map[string]any)
	if len(target) != 3 { // TestA, TestB (deduplicated), none
		t.Errorf("target_1 options = %v", target)
	}
	for _, opt := range []string{"TestA", "TestB", "none"} {
		if _, ok := target[opt]; !ok {
			t.Errorf("target_1 missing option %q", opt)
		}
	}
}

func TestAcceptanceClassifier_JevInstructionsNameIndexAndText(t *testing.T) {
	asker := &fakeAsker{answers: map[string]typesafe.Answer{}}
	c := &jevAcceptanceClassifier{asker: asker, minConfidence: 0.8, shadow: true}
	c.Classify(context.Background(), []string{
		"pass token=abc123secret and TestA must fail",
		"paste the output of go vet for secret2=zzz999hidden and TestB must fail",
	})

	instr := func(key string) string {
		s, _ := asker.gotQuests[key].Instructions.(string)
		if s == "" {
			t.Fatalf("%s has no string instructions", key)
		}
		return s
	}
	for _, prefix := range []string{"kind_", "target_"} {
		i1, i2 := instr(prefix+"1"), instr(prefix+"2")
		if i1 == i2 {
			t.Errorf("%s1 and %s2 instructions are identical: %q", prefix, prefix, i1)
		}
		if !strings.Contains(i1, `"1"`) || strings.Contains(i1, `"2"`) {
			t.Errorf("%s1 must name index 1 only: %q", prefix, i1)
		}
		if !strings.Contains(i2, `"2"`) || strings.Contains(i2, `"1"`) {
			t.Errorf("%s2 must name index 2 only: %q", prefix, i2)
		}
		if !strings.Contains(i1, "TestA must fail") || strings.Contains(i1, "TestB") {
			t.Errorf("%s1 must contain its own text only: %q", prefix, i1)
		}
		if !strings.Contains(i2, "TestB must fail") || strings.Contains(i2, "TestA") {
			t.Errorf("%s2 must contain its own text only: %q", prefix, i2)
		}
		for _, i := range []string{i1, i2} {
			if strings.Contains(i, "abc123secret") || strings.Contains(i, "zzz999hidden") {
				t.Errorf("%s instruction leaks unredacted secret: %q", prefix, i)
			}
			if !strings.Contains(i, "[redacted]") {
				t.Errorf("%s instruction missing redacted text: %q", prefix, i)
			}
		}
	}
}

func TestAcceptanceClassifier_Regex(t *testing.T) {
	items, stats := regexAcceptanceClassifier{}.Classify(context.Background(), []string{pasteItemText, "other thing"})
	if len(items) != 2 || stats.Classifier != "regex" || stats.RegexOnly != 2 {
		t.Fatalf("items=%d stats=%+v", len(items), stats)
	}
	for i, r := range stats.Reasons {
		if r != typesafe.ReasonRegexOnly {
			t.Errorf("reason %d = %q", i, r)
		}
	}
}

func TestAcceptanceClassifier_DefaultConfigNeverBuildsClient(t *testing.T) {
	t.Setenv(typesafe.APIKeyEnv, "fake-api-key")
	built := 0
	orig := newTypeSafeClient
	newTypeSafeClient = func(typesafe.Config, string, *slog.Logger) typesafe.Asker {
		built++
		return &fakeAsker{}
	}
	t.Cleanup(func() { newTypeSafeClient = orig })

	c := newAcceptanceClassifier(DefaultBackendConfig(), nil)
	if _, ok := c.(regexAcceptanceClassifier); !ok {
		t.Fatalf("default config classifier = %T, want regexAcceptanceClassifier", c)
	}
	if built != 0 {
		t.Fatalf("client constructed %d times under default config, want 0", built)
	}
}

func TestNewAcceptanceClassifier_Jev(t *testing.T) {
	jevCfg := func() *BackendConfig {
		cfg := DefaultBackendConfig()
		cfg.AcceptanceEvidence = &AcceptanceEvidenceConfig{Classifier: &AcceptanceClassifierConfig{Provider: "jev"}}
		return cfg
	}
	count := func(t *testing.T) *int {
		n := 0
		orig := newTypeSafeClient
		newTypeSafeClient = func(typesafe.Config, string, *slog.Logger) typesafe.Asker {
			n++
			return &fakeAsker{}
		}
		t.Cleanup(func() { newTypeSafeClient = orig })
		return &n
	}

	t.Run("key present builds jev once and logs auth_source", func(t *testing.T) {
		t.Setenv(typesafe.APIKeyEnv, "fake-api-key")
		n := count(t)
		var buf bytes.Buffer
		c := newAcceptanceClassifier(jevCfg(), slog.New(slog.NewTextHandler(&buf, nil)))
		j, ok := c.(*jevAcceptanceClassifier)
		if !ok {
			t.Fatalf("classifier = %T, want *jevAcceptanceClassifier", c)
		}
		if *n != 1 {
			t.Errorf("client built %d times, want 1", *n)
		}
		if !j.shadow || j.minConfidence != 0.8 {
			t.Errorf("defaults: shadow=%v min=%v", j.shadow, j.minConfidence)
		}
		out := buf.String()
		if !strings.Contains(out, "auth_source=env:TYPESAFE_API_KEY") {
			t.Errorf("missing auth_source in log: %s", out)
		}
		if strings.Contains(out, "fake-api-key") {
			t.Errorf("log leaked the key: %s", out)
		}
	})

	t.Run("key absent warns and falls back to regex", func(t *testing.T) {
		t.Setenv(typesafe.APIKeyEnv, "")
		n := count(t)
		var buf bytes.Buffer
		c := newAcceptanceClassifier(jevCfg(), slog.New(slog.NewTextHandler(&buf, nil)))
		if _, ok := c.(regexAcceptanceClassifier); !ok {
			t.Fatalf("classifier = %T, want regex", c)
		}
		if *n != 0 {
			t.Errorf("client built %d times, want 0", *n)
		}
		if !strings.Contains(buf.String(), "level=WARN") || !strings.Contains(buf.String(), "TYPESAFE_API_KEY") {
			t.Errorf("expected one warn naming the env var, got: %s", buf.String())
		}
	})
}

func TestAppendAcceptanceEvidence_LogsClassificationLine(t *testing.T) {
	var buf bytes.Buffer
	asker := &fakeAsker{answers: map[string]typesafe.Answer{"kind_1": choice("other", 0.9)}}
	r := &Runner{
		config:               DefaultBackendConfig(),
		log:                  slog.New(slog.NewJSONHandler(&buf, nil)),
		acceptanceRunner:     &fakeAcceptanceCommandRunner{responses: map[string]fakeCommandResponse{"go vet ./...": {output: "ok"}}},
		acceptanceClassifier: &jevAcceptanceClassifier{asker: asker, minConfidence: 0.8, shadow: true},
	}
	task := &Task{ID: "GH-9", AcceptanceCriteria: []string{pasteItemText}}

	got, _ := r.appendAcceptanceEvidence(context.Background(), task, t.TempDir(), "## Summary", nil)
	if !strings.Contains(got, "go vet ./...") {
		t.Fatalf("shadow mode must keep the regex paste_output item and run it, got %q", got)
	}

	var line map[string]any
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("bad log line %q: %v", l, err)
		}
		if m["msg"] == "Acceptance classification" {
			if line != nil {
				t.Fatal("more than one classification line per task")
			}
			line = m
		}
	}
	if line == nil {
		t.Fatalf("no classification line in %s", buf.String())
	}
	if line["level"] != "INFO" {
		t.Errorf("level = %v, want INFO", line["level"])
	}
	for _, f := range []string{"task_id", "classifier", "items", "regex_only", "agreed", "overrode", "low_confidence", "errors", "shadow", "latency_ms"} {
		if _, ok := line[f]; !ok {
			t.Errorf("missing field %q in %v", f, line)
		}
	}
	if line["task_id"] != "GH-9" || line["classifier"] != "jev" || line["overrode"] != float64(1) || line["shadow"] != true {
		t.Errorf("unexpected field values: %v", line)
	}
}

func TestAcceptanceClassification_ItemLinePerItemRedactedWithReason(t *testing.T) {
	var buf bytes.Buffer
	asker := &fakeAsker{answers: map[string]typesafe.Answer{
		"kind_1": choice("paste_output", 0.95),
		"kind_2": choice("mutation", 0.4),
	}}
	r := &Runner{
		log:                  slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})),
		acceptanceClassifier: &jevAcceptanceClassifier{asker: asker, minConfidence: 0.8, shadow: true},
	}
	task := &Task{ID: "GH-9"}
	stats := func() AcceptanceClassifyStats {
		_, s := r.acceptanceClassifier.Classify(context.Background(), []string{
			"pass token=abc123secret and run `go vet ./...`",
			"another item with no command",
		})
		return s
	}()
	r.logAcceptanceClassification(task, stats)

	recs := debugRecords(t, &buf, "Acceptance classification item")
	if len(recs) != 2 {
		t.Fatalf("item records = %d, want 2: %s", len(recs), buf.String())
	}
	if recs[0]["level"] != "INFO" || recs[0]["task_id"] != "GH-9" || recs[0]["index"] != float64(1) ||
		recs[0]["jev_choice"] != "paste_output" || recs[0]["confidence"] != 0.95 || recs[0]["regex_kind"] == "" {
		t.Errorf("record 1 = %v", recs[0])
	}
	if text, _ := recs[0]["text"].(string); strings.Contains(text, "abc123secret") || !strings.Contains(text, "[redacted]") {
		t.Errorf("record 1 text not redacted: %q", text)
	}
	if recs[1]["index"] != float64(2) || recs[1]["jev_choice"] != "mutation" || recs[1]["confidence"] != 0.4 || recs[1]["reason"] != string(typesafe.ReasonLowConfidence) ||
		recs[1]["text"] != "another item with no command" {
		t.Errorf("record 2 = %v", recs[1])
	}
	if strings.Contains(buf.String(), "abc123secret") {
		t.Errorf("raw secret leaked into log: %s", buf.String())
	}
}
