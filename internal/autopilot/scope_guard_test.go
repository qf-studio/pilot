package autopilot

import (
	"log/slog"
	"strings"
	"testing"

	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

func TestExtractTypeScope(t *testing.T) {
	cases := []struct {
		title           string
		wantType, wantS string
	}{
		{"feat(auth): add OAuth", "feat", "auth"},
		{"fix(upgrade): cherry-pick atomic binary replacement", "fix", "upgrade"},
		{"chore: bump deps", "", ""}, // missing scope
		{"refactor(internal/executor): clean", "refactor", "internal/executor"},
		{"feat(auth)!: breaking change", "feat", "auth"},
		{"random title", "", ""},
		{"", "", ""},
		// GH-3827: worker PRs are titled with a leading issue-ref tag.
		{"GH-3785: fix(executor): retry backoff", "fix", "executor"},
		{"GH-3785: feat(auth): add OAuth", "feat", "auth"},
		{"gh-3785: fix(executor): case-insensitive tag", "fix", "executor"},
		{"JIRA-123: chore: bump deps", "", ""}, // missing scope, still no match
		{"GH-3785:fix(executor): no space after colon", "fix", "executor"},
	}
	for _, tc := range cases {
		gotType, gotS := extractTypeScope(tc.title)
		if gotType != tc.wantType || gotS != tc.wantS {
			t.Errorf("extractTypeScope(%q) = (%q,%q), want (%q,%q)",
				tc.title, gotType, gotS, tc.wantType, tc.wantS)
		}
	}
}

func TestScopeDriftReason(t *testing.T) {
	cases := []struct {
		name, prTitle, issueTitle string
		wantContains              string // empty = expect no drift
	}{
		{
			name:         "cascade-2 entry: type+scope mismatch",
			prTitle:      "feat(auth): add OAuth provider integration",
			issueTitle:   "fix(upgrade): cherry-pick atomic binary replacement",
			wantContains: "type",
		},
		{
			name:         "scope mismatch only",
			prTitle:      "feat(memory): X",
			issueTitle:   "feat(executor): Y",
			wantContains: "scope",
		},
		{
			name:       "matching prefix — no drift",
			prTitle:    "fix(executor): tweak",
			issueTitle: "fix(executor): broader description",
		},
		{
			name:       "matching type, scope unset on issue side — abstain",
			prTitle:    "fix(executor): X",
			issueTitle: "fix: X",
		},
		{
			name:       "PR has no conventional prefix — abstain (other validators handle title)",
			prTitle:    "raw title",
			issueTitle: "feat(auth): X",
		},
		// GH-3827: worker PRs are titled "GH-NNNN: type(scope): ..." — the gate
		// must strip the issue-ref tag rather than abstain on every such PR.
		{
			name:         "GH-NNNN prefix on PR title — type mismatch still escalates",
			prTitle:      "GH-3785: feat(auth): add OAuth provider integration",
			issueTitle:   "fix(executor): cherry-pick atomic binary replacement",
			wantContains: "type",
		},
		{
			name:         "GH-NNNN prefix on PR title — scope mismatch still escalates",
			prTitle:      "GH-3785: fix(memory): X",
			issueTitle:   "fix(executor): Y",
			wantContains: "scope",
		},
		{
			name:       "GH-NNNN prefix on PR title — matching type/scope, no drift",
			prTitle:    "GH-3785: fix(executor): retry backoff tweak",
			issueTitle: "fix(executor): retry backoff bug",
		},
		{
			name:       "GH-NNNN prefix on both titles — matching, no drift",
			prTitle:    "GH-3796: fix(executor): retry backoff tweak",
			issueTitle: "GH-3785: fix(executor): retry backoff bug",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ScopeDriftReason(nil, tc.prTitle, tc.issueTitle)
			if tc.wantContains == "" && got != "" {
				t.Errorf("expected no drift, got %q", got)
			}
			if tc.wantContains != "" && !strings.Contains(got, tc.wantContains) {
				t.Errorf("want reason containing %q, got %q", tc.wantContains, got)
			}
		})
	}
}

// TestScopeDriftReason_AbstainLogsReason verifies GH-3827: a genuinely
// unparseable title (no conventional-commit shape at all) must be logged at
// INFO instead of abstaining silently.
func TestScopeDriftReason_AbstainLogsReason(t *testing.T) {
	var buf strings.Builder
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	got := ScopeDriftReason(logger, "raw title with no conventional shape", "also raw")
	if got != "" {
		t.Fatalf("expected abstain (empty reason), got %q", got)
	}
	logged := buf.String()
	if !strings.Contains(logged, "abstained") {
		t.Errorf("expected abstention to be logged at INFO, got log output: %q", logged)
	}
	if !strings.Contains(logged, "level=INFO") {
		t.Errorf("expected log level INFO, got: %q", logged)
	}
}

// TestIssueNumberFromBranch covers GH-4599 branch-name issue extraction.
func TestIssueNumberFromBranch(t *testing.T) {
	cases := []struct {
		branch  string
		wantNum int
		wantOK  bool
	}{
		{"pilot/GH-4599", 4599, true},
		{"pilot/GH-1", 1, true},
		{"pilot/GH-4393-5", 4393, true}, // decomposed subtask branch — parent number
		{"", 0, false},
		{"main", 0, false},
		{"feature/some-human-branch", 0, false},
		{"pilot/GH-", 0, false},
		{"pilot/GH-abc", 0, false},
	}
	for _, tc := range cases {
		gotNum, gotOK := issueNumberFromBranch(tc.branch)
		if gotNum != tc.wantNum || gotOK != tc.wantOK {
			t.Errorf("issueNumberFromBranch(%q) = (%d,%v), want (%d,%v)",
				tc.branch, gotNum, gotOK, tc.wantNum, tc.wantOK)
		}
	}
}

// TestScopeDriftIssueNumber covers GH-4599: prefer the branch-derived issue
// number over the caller-supplied fallback (which, for scope-release carrier
// PRs, is the epic parent rather than the PR's own issue), and fall back —
// with a logged reason — when the branch doesn't match the convention.
func TestScopeDriftIssueNumber(t *testing.T) {
	t.Run("branch matches pilot/GH-N — uses branch-derived issue, ignores fallback", func(t *testing.T) {
		got := scopeDriftIssueNumber(nil, "pilot/GH-4599", 999)
		if got != 4599 {
			t.Errorf("got %d, want 4599", got)
		}
	})

	t.Run("carrier PR with no BranchName — falls back to epic parent and logs", func(t *testing.T) {
		var buf strings.Builder
		logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))

		got := scopeDriftIssueNumber(logger, "", 1234)
		if got != 1234 {
			t.Errorf("got %d, want fallback 1234", got)
		}
		logged := buf.String()
		if !strings.Contains(logged, "no pilot/GH-N pattern") {
			t.Errorf("expected fallback to be logged, got: %q", logged)
		}
		if !strings.Contains(logged, "level=INFO") {
			t.Errorf("expected log level INFO, got: %q", logged)
		}
	})

	t.Run("human-authored branch name — falls back", func(t *testing.T) {
		got := scopeDriftIssueNumber(nil, "feature/manual-fix", 42)
		if got != 42 {
			t.Errorf("got %d, want fallback 42", got)
		}
	})
}

func TestSizeFloorReason(t *testing.T) {
	cases := []struct {
		name  string
		files []*github.PRFile
		want  bool // true if a reason is expected
	}{
		{
			name: "small PR — no floor",
			files: []*github.PRFile{
				{Filename: "a.go", Status: "modified", Additions: 50, Deletions: 10},
			},
		},
		{
			name: "500 LoC exactly — no floor (strict >)",
			files: []*github.PRFile{
				{Filename: "a.go", Status: "modified", Additions: 500},
			},
		},
		{
			name: "501 LoC — floor fires",
			files: []*github.PRFile{
				{Filename: "a.go", Status: "modified", Additions: 501},
			},
			want: true,
		},
		{
			name: "routine multi-file fix with tests (#3559 class, ~450) — no floor",
			files: []*github.PRFile{
				{Filename: "internal/autopilot/controller.go", Status: "modified", Additions: 110},
				{Filename: "internal/autopilot/controller_test.go", Status: "modified", Additions: 340},
			},
		},
		{
			// GH-4284: with test additions now excluded (see productionAdditions),
			// this fixture's 272 production lines no longer cross the 500
			// threshold on its own — cascade-2 was actually caught by
			// ScopeDriftReason (title type/scope mismatch, see file header),
			// which remains the primary gate for this incident class.
			name: "cascade-2 contaminating PR (~512 LoC incl. 240 test LoC) — no floor once tests excluded",
			files: []*github.PRFile{
				{Filename: "internal/gateway/oauth.go", Status: "added", Additions: 244},
				{Filename: "internal/gateway/oauth_test.go", Status: "added", Additions: 240},
				{Filename: "internal/gateway/server.go", Status: "modified", Additions: 24},
				{Filename: "cmd/pilot/main.go", Status: "modified", Additions: 3},
				{Filename: "internal/config/config.go", Status: "modified", Additions: 1},
			},
		},
		{
			name: "cascade-2 shape with genuinely large production code (~512 LoC, no tests) — floor fires",
			files: []*github.PRFile{
				{Filename: "internal/gateway/oauth.go", Status: "added", Additions: 484},
				{Filename: "internal/gateway/server.go", Status: "modified", Additions: 24},
				{Filename: "cmd/pilot/main.go", Status: "modified", Additions: 3},
				{Filename: "internal/config/config.go", Status: "modified", Additions: 1},
			},
			want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SizeFloorReason(tc.files, DefaultSizeFloorThreshold)
			if tc.want && got == "" {
				t.Errorf("expected size-floor to fire, got empty reason")
			}
			if !tc.want && got != "" {
				t.Errorf("expected no size-floor fire, got %q", got)
			}
		})
	}
}

// TestIsBookkeepingPath covers GH-4055 path classification: Navigator
// bookkeeping/generated content under .agent/** (including nested paths and
// the knowledge graph) must be recognized separately from shipped code.
func TestIsBookkeepingPath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"internal/autopilot/controller.go", false},
		{"cmd/pilot/main.go", false},
		{".agent/tasks/foo.md", true},
		{".agent/knowledge/graph.json", true},
		{".agent", true},
		{".agentfoo/bar.go", false}, // must not match by prefix-of-name alone
	}
	for _, tc := range cases {
		if got := isBookkeepingPath(tc.path); got != tc.want {
			t.Errorf("isBookkeepingPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

// TestSizeFloorReason_BookkeepingExclusion covers GH-4055: .agent/** additions
// (Navigator task docs, knowledge graph regen) must not count toward the
// size-floor gate, while ordinary code additions still do.
func TestSizeFloorReason_BookkeepingExclusion(t *testing.T) {
	cases := []struct {
		name  string
		files []*github.PRFile
		want  bool // true if a reason is expected
	}{
		{
			// PR #4047 scenario: 586 total additions, 305 code + 281 bookkeeping.
			// Previously escalated on the 586 net-additions total; must not now.
			name: "PR #4047 scenario: 305 code + 281 bookkeeping — no escalation",
			files: []*github.PRFile{
				{Filename: "internal/autopilot/controller.go", Status: "modified", Additions: 305},
				{Filename: ".agent/knowledge/graph.json", Status: "modified", Additions: 281},
			},
		},
		{
			name: "305 code + 400 code — escalates",
			files: []*github.PRFile{
				{Filename: "internal/autopilot/controller.go", Status: "modified", Additions: 305},
				{Filename: "internal/autopilot/scope_guard.go", Status: "modified", Additions: 400},
			},
			want: true,
		},
		{
			name: "0 code + 800 bookkeeping — no escalation",
			files: []*github.PRFile{
				{Filename: ".agent/tasks/TASK-999-foo.md", Status: "added", Additions: 800},
			},
		},
		{
			name: "threshold boundary: 500 code — no escalation",
			files: []*github.PRFile{
				{Filename: "internal/autopilot/controller.go", Status: "modified", Additions: 500},
			},
		},
		{
			name: "threshold boundary: 501 code — escalates",
			files: []*github.PRFile{
				{Filename: "internal/autopilot/controller.go", Status: "modified", Additions: 501},
			},
			want: true,
		},
		{
			name: "mixed nested bookkeeping paths correctly excluded",
			files: []*github.PRFile{
				{Filename: "internal/autopilot/controller.go", Status: "modified", Additions: 300},
				{Filename: ".agent/tasks/foo.md", Status: "added", Additions: 250},
				{Filename: ".agent/knowledge/graph.json", Status: "modified", Additions: 250},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SizeFloorReason(tc.files, DefaultSizeFloorThreshold)
			if tc.want && got == "" {
				t.Errorf("expected size-floor to fire, got empty reason")
			}
			if !tc.want && got != "" {
				t.Errorf("expected no size-floor fire, got %q", got)
			}
		})
	}
}

// TestSizeFloorReason_TestExclusion covers GH-4284: `_test.go` additions must
// be excluded from the size-floor gate the same way `.agent/**` bookkeeping
// already is (GH-4055) — a well-tested PR should not escalate on test bulk alone.
func TestSizeFloorReason_TestExclusion(t *testing.T) {
	cases := []struct {
		name  string
		files []*github.PRFile
		want  bool // true if a reason is expected
	}{
		{
			// #4279 shape: 90 production, 290 test, 28 bookkeeping — well
			// under the 500-line DefaultSizeFloorThreshold on production alone.
			name: "GH-4279 shape: 90 production + 290 test + 28 bookkeeping — no escalation",
			files: []*github.PRFile{
				{Filename: "internal/autopilot/dispatcher.go", Status: "modified", Additions: 90},
				{Filename: "internal/autopilot/dispatcher_gh4276_test.go", Status: "added", Additions: 114},
				{Filename: "internal/memory/store_test.go", Status: "modified", Additions: 103},
				{Filename: "internal/autopilot/dispatcher_test.go", Status: "modified", Additions: 73},
				{Filename: ".agent/knowledge/memories/pitfalls/gh4276.md", Status: "added", Additions: 28},
			},
		},
		{
			name: "501 production + 1000 test — escalates on production alone",
			files: []*github.PRFile{
				{Filename: "internal/autopilot/controller.go", Status: "modified", Additions: 501},
				{Filename: "internal/autopilot/controller_test.go", Status: "modified", Additions: 1000},
			},
			want: true,
		},
		{
			name: "0 production + 900 test — no escalation",
			files: []*github.PRFile{
				{Filename: "internal/autopilot/controller_test.go", Status: "added", Additions: 900},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SizeFloorReason(tc.files, DefaultSizeFloorThreshold)
			if tc.want && got == "" {
				t.Errorf("expected size-floor to fire, got empty reason")
			}
			if !tc.want && got != "" {
				t.Errorf("expected no size-floor fire, got %q", got)
			}
		})
	}
}

// TestIsTestPath covers GH-4284 test-file classification.
func TestIsTestPath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"internal/autopilot/controller.go", false},
		{"internal/autopilot/controller_test.go", true},
		{".agent/tasks/foo.md", false},
		{"internal/foo/bar_test.go", true},
		{"internal/foo/testdata/fixture.go", false},
	}
	for _, tc := range cases {
		if got := isTestPath(tc.path); got != tc.want {
			t.Errorf("isTestPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

// TestIsTestPath_OtherLanguages covers GH-6975: `.spec.`/`.test.` base names
// and files below a `__tests__` directory are test files, like `_test.go`.
func TestIsTestPath_OtherLanguages(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		// Inner spec/test part of the base name, any case.
		{"src/components/Button.spec.ts", true},
		{"src/api.test.tsx", true},
		{"lib/util.test.js", true},
		{"src/model.spec.mjs", true},
		{"src/views/view.Spec.vue", true},
		// The word inside a part, or as the first or last part, is not a test.
		{"src/latest.ts", false},
		{"src/inspect.ts", false},
		{"src/test.ts", false},
		{"docs/spec.md", false},
		{"contest.config.ts", false},
		{"src/my.testing.ts", false},
		// A __tests__ directory part, not a __tests__ base name.
		{"src/components/__tests__/Button.tsx", true},
		{"src/__tests__.ts", false},
		// Directories named tests or test are out of this rule.
		{"tests/helpers.ts", false},
		{"src/test/helpers.ts", false},
		// isTestPath alone says true; productionAdditions still files it
		// as bookkeeping (pinned in TestProductionAdditions).
		{".agent/tasks/flow.spec.ts", true},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			if got := isTestPath(tc.path); got != tc.want {
				t.Errorf("isTestPath(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}

// TestProductionAdditions covers GH-4284: the shared helper used by both
// SizeFloorReason and the CI-fix size guard must classify each file into
// exactly one bucket (production, bookkeeping, or test).
func TestProductionAdditions(t *testing.T) {
	cases := []struct {
		name                                      string
		files                                     []*github.PRFile
		wantProduction, wantBookkeeping, wantTest int
	}{
		{
			name: "GH-4284: Go production, Go test, bookkeeping",
			files: []*github.PRFile{
				{Filename: "internal/autopilot/dispatcher.go", Additions: 90},
				{Filename: "internal/autopilot/dispatcher_test.go", Additions: 65},
				{Filename: ".agent/tasks/foo.md", Additions: 28},
			},
			wantProduction: 90, wantBookkeeping: 28, wantTest: 65,
		},
		{
			// GH-6975: a .spec. name below .agent stays bookkeeping.
			name: "GH-6975: Go test, .spec.ts, __tests__, .agent and two production files",
			files: []*github.PRFile{
				{Filename: "internal/foo/bar_test.go", Additions: 40},
				{Filename: "web/src/Button.spec.ts", Additions: 120},
				{Filename: "web/src/__tests__/api.ts", Additions: 30},
				{Filename: ".agent/tasks/flow.spec.ts", Additions: 15},
				{Filename: "web/src/Button.tsx", Additions: 70},
				{Filename: "internal/foo/bar.go", Additions: 25},
			},
			wantProduction: 95, wantBookkeeping: 15, wantTest: 190,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			production, bookkeeping, test := productionAdditions(tc.files)
			if production != tc.wantProduction {
				t.Errorf("production = %d, want %d", production, tc.wantProduction)
			}
			if bookkeeping != tc.wantBookkeeping {
				t.Errorf("bookkeeping = %d, want %d", bookkeeping, tc.wantBookkeeping)
			}
			if test != tc.wantTest {
				t.Errorf("test = %d, want %d", test, tc.wantTest)
			}
		})
	}
}

// TestSizeFloorReason_OtherLanguageTests covers GH-6975 with the numbers of
// the TypeScript PR that waited for a person: .spec.ts additions are test
// additions and do not count against the threshold.
func TestSizeFloorReason_OtherLanguageTests(t *testing.T) {
	cases := []struct {
		name        string
		files       []*github.PRFile
		wantContain []string // empty: no reason expected
	}{
		{
			name: "216 production + 394 .spec.ts — no escalation",
			files: []*github.PRFile{
				{Filename: "src/app/orders.service.ts", Status: "modified", Additions: 216},
				{Filename: "src/app/orders.service.spec.ts", Status: "modified", Additions: 250},
				{Filename: "src/app/orders.controller.spec.ts", Status: "added", Additions: 144},
			},
		},
		{
			name: "618 production + 700 .spec.ts — escalates on production alone",
			files: []*github.PRFile{
				{Filename: "src/app/orders.service.ts", Status: "modified", Additions: 618},
				{Filename: "src/app/orders.service.spec.ts", Status: "modified", Additions: 700},
			},
			wantContain: []string{"618", "700 test additions excluded"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SizeFloorReason(tc.files, DefaultSizeFloorThreshold)
			if len(tc.wantContain) == 0 {
				if got != "" {
					t.Errorf("expected no size-floor fire, got %q", got)
				}
				return
			}
			for _, want := range tc.wantContain {
				if !strings.Contains(got, want) {
					t.Errorf("reason %q does not contain %q", got, want)
				}
			}
		})
	}
}

// TestSizeFloorReason_LimitFromConfig covers GH-6980: the limit is an
// argument (Config.EffectiveSizeFloorThreshold) and both the compare and the
// reason text use it.
func TestSizeFloorReason_LimitFromConfig(t *testing.T) {
	cases := []struct {
		name        string
		limit       int
		production  int
		wantContain string // empty: no reason expected
	}{
		{name: "limit 1000, 1000 lines — no escalation", limit: 1000, production: 1000},
		{name: "limit 1000, 1001 lines — escalates", limit: 1000, production: 1001, wantContain: "> 1000 threshold"},
		{name: "limit 500, 501 lines — escalates", limit: 500, production: 501, wantContain: "> 500 threshold"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := []*github.PRFile{{Filename: "a.go", Status: "modified", Additions: tc.production}}
			got := SizeFloorReason(files, tc.limit)
			if tc.wantContain == "" {
				if got != "" {
					t.Errorf("expected no size-floor fire, got %q", got)
				}
				return
			}
			if !strings.Contains(got, tc.wantContain) {
				t.Errorf("reason %q does not contain %q", got, tc.wantContain)
			}
		})
	}
}

// TestEffectiveSizeFloorThreshold covers GH-6980: 0 or below (and a nil
// config) fall back to the default, so no value turns the gate off.
func TestEffectiveSizeFloorThreshold(t *testing.T) {
	cases := []struct {
		name string
		cfg  *Config
		want int
	}{
		{name: "zero gives the default", cfg: &Config{SizeFloorThreshold: 0}, want: DefaultSizeFloorThreshold},
		{name: "negative gives the default", cfg: &Config{SizeFloorThreshold: -1}, want: DefaultSizeFloorThreshold},
		{name: "500", cfg: &Config{SizeFloorThreshold: 500}, want: 500},
		{name: "1000", cfg: &Config{SizeFloorThreshold: 1000}, want: 1000},
		{name: "nil receiver gives the default", cfg: nil, want: DefaultSizeFloorThreshold},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.EffectiveSizeFloorThreshold(); got != tc.want {
				t.Errorf("EffectiveSizeFloorThreshold() = %d, want %d", got, tc.want)
			}
		})
	}
	if got := DefaultConfig().SizeFloorThreshold; got != DefaultSizeFloorThreshold {
		t.Errorf("DefaultConfig().SizeFloorThreshold = %d, want %d", got, DefaultSizeFloorThreshold)
	}
}
