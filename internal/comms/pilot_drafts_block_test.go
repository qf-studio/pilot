package comms

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const draftsFence = "```"

func draftsReply(yamlBody string) string {
	return "Here are the drafts.\n\n" + draftsFence + "pilot-drafts\n" + yamlBody + "\n" + draftsFence + "\n"
}

func TestDraftsBlock_ParsesList(t *testing.T) {
	reply := draftsReply(`- id: d1
  title: "feat(comms): add widget"
  labels: [enhancement]
  body: |
    ## Context
    Add a widget.
  deps: []
- id: d2
  title: "test(comms): cover widget"
  body: "## Context\nCover it."
  deps: [d1]`)
	text, drafts, _, found, err := extractPilotDraftsBlock(reply)
	if !found || err != nil {
		t.Fatalf("found=%v err=%v, want found and no error", found, err)
	}
	if strings.Contains(text, "pilot-drafts") || !strings.Contains(text, "Here are the drafts.") {
		t.Errorf("prose = %q, want the text outside the block", text)
	}
	if len(drafts) != 2 {
		t.Fatalf("drafts = %d, want 2", len(drafts))
	}
	if drafts[0].ID != "d1" || drafts[0].Title != "feat(comms): add widget" || drafts[0].Labels[0] != "enhancement" {
		t.Errorf("draft 0 = %+v", drafts[0])
	}
	if len(drafts[1].Deps) != 1 || drafts[1].Deps[0] != "d1" {
		t.Errorf("draft 1 deps = %v, want [d1]", drafts[1].Deps)
	}
	if drafts[1].Labels == nil || drafts[0].Deps == nil {
		t.Errorf("labels and deps must be non-nil so they serialize as []")
	}
}

func TestDraftsBlock_AcceptsDraftsKey(t *testing.T) {
	reply := draftsReply("drafts:\n  - id: a\n    title: \"fix(x): y\"\n    body: b")
	_, drafts, _, found, err := extractPilotDraftsBlock(reply)
	if !found || err != nil || len(drafts) != 1 || drafts[0].ID != "a" {
		t.Fatalf("drafts=%+v found=%v err=%v", drafts, found, err)
	}
}

func TestDraftsBlock_NoBlock(t *testing.T) {
	text, drafts, _, found, err := extractPilotDraftsBlock("just prose")
	if found || err != nil || drafts != nil || text != "just prose" {
		t.Errorf("text=%q drafts=%v found=%v err=%v, want not found", text, drafts, found, err)
	}
}

func TestDraftsBlock_LastBlockWins(t *testing.T) {
	reply := draftsReply("- id: old\n  title: t\n  body: b") + draftsReply("- id: new\n  title: t\n  body: b")
	_, drafts, _, _, err := extractPilotDraftsBlock(reply)
	if err != nil || len(drafts) != 1 || drafts[0].ID != "new" {
		t.Errorf("drafts=%+v err=%v, want the last block", drafts, err)
	}
}

func TestDraftsBlock_Invalid(t *testing.T) {
	many := ""
	for i := 0; i <= maxDraftsPerReport; i++ {
		many += "- id: d" + string(rune('a'+i)) + "\n  title: t\n  body: b\n"
	}
	tests := []struct {
		name, body, want string
	}{
		{"bad yaml", "- id: [unclosed", "invalid YAML"},
		{"empty list", "[]", "no drafts"},
		{"empty id", "- id: \"\"\n  title: t\n  body: b", "id is empty"},
		{"duplicate id", "- id: a\n  title: t\n  body: b\n- id: a\n  title: t\n  body: b", "duplicate id"},
		{"empty title", "- id: a\n  title: \"\"\n  body: b", "title is empty"},
		{"empty body", "- id: a\n  title: t\n  body: \"\"", "body is empty"},
		{"too many", many, "exceeds the limit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, drafts, _, found, err := extractPilotDraftsBlock(draftsReply(tt.body))
			if !found || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("found=%v err=%v, want error containing %q", found, err, tt.want)
			}
			if drafts != nil {
				t.Errorf("drafts = %v, want none on error", drafts)
			}
		})
	}
}

func TestDraftsBlock_Goal(t *testing.T) {
	long := strings.Repeat("g", 300)
	tests := []struct {
		name, body, want string
	}{
		{"mapping with goal", "goal: \"Ship the widget.\"\ndrafts:\n  - id: a\n    title: t\n    body: b", "Ship the widget."},
		{"plain list", "- id: a\n  title: t\n  body: b", ""},
		{"mapping without goal", "drafts:\n  - id: a\n    title: t\n    body: b", ""},
		{"three lines", "goal: |\n  first line\n  second line\n  third line\ndrafts:\n  - id: a\n    title: t\n    body: b", "first line second line third line"},
		{"spaces at both ends", "goal: \"  Ship it.  \"\ndrafts:\n  - id: a\n    title: t\n    body: b", "Ship it."},
		{"300 characters", "goal: " + long + "\ndrafts:\n  - id: a\n    title: t\n    body: b", long[:200]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, drafts, goal, found, err := extractPilotDraftsBlock(draftsReply(tt.body))
			if !found || err != nil || len(drafts) != 1 {
				t.Fatalf("drafts=%+v found=%v err=%v", drafts, found, err)
			}
			if goal != tt.want {
				t.Errorf("goal = %q, want %q", goal, tt.want)
			}
		})
	}
}

func TestDraftsBlock_GoalCutCountsRunes(t *testing.T) {
	long := strings.Repeat("é", 300)
	_, _, goal, _, err := extractPilotDraftsBlock(draftsReply("goal: " + long + "\ndrafts:\n  - id: a\n    title: t\n    body: b"))
	if err != nil || goal != strings.Repeat("é", 200) {
		t.Errorf("goal = %d runes err=%v, want 200 runes", len([]rune(goal)), err)
	}
}

// phaseDraft is one draft of the list form; phase is the YAML of its phase
// mapping ("" for none).
type phaseDraft struct {
	id, deps, phase string
}

func phasedListReply(ds ...phaseDraft) string {
	var b strings.Builder
	for _, d := range ds {
		fmt.Fprintf(&b, "- id: %s\n  title: \"fix(x): %s\"\n  labels: [bug]\n  deps: [%s]\n  body: \"## Context\\nbody of %s\"\n", d.id, d.id, d.deps, d.id)
		if d.phase != "" {
			fmt.Fprintf(&b, "  phase: %s\n", d.phase)
		}
	}
	return draftsReply(b.String())
}

func TestDraftsBlock_PhaseKept(t *testing.T) {
	longName := strings.Repeat("n", 100)
	tests := []struct {
		name   string
		drafts []phaseDraft
		want   []DraftPhase
	}{
		{
			"each draft has a valid phase",
			[]phaseDraft{
				{"a", "", `{number: 1, name: "Base"}`},
				{"b", "", `{number: 1, name: " Base "}`},
				{"c", "a, b", `{number: 2, name: "Build"}`},
			},
			[]DraftPhase{{1, "Base"}, {1, "Base"}, {2, "Build"}},
		},
		{
			"dep on an id not in the list",
			[]phaseDraft{
				{"a", "zz", `{number: 1, name: "Base"}`},
				{"b", "a", `{number: 1, name: "Base"}`},
			},
			[]DraftPhase{{1, "Base"}, {1, "Base"}},
		},
		{
			"name of 100 characters cut to 80",
			[]phaseDraft{{"a", "", `{number: 1, name: "` + longName + `"}`}},
			[]DraftPhase{{1, longName[:80]}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, drafts, _, found, err := extractPilotDraftsBlock(phasedListReply(tt.drafts...))
			if !found || err != nil || len(drafts) != len(tt.want) {
				t.Fatalf("drafts=%+v found=%v err=%v", drafts, found, err)
			}
			for i, d := range drafts {
				if d.Phase == nil || *d.Phase != tt.want[i] {
					t.Errorf("draft %s phase = %+v, want %+v", d.ID, d.Phase, tt.want[i])
				}
			}
		})
	}
}

func TestDraftsBlock_PhaseDropsAll(t *testing.T) {
	tests := []struct {
		name   string
		drafts []phaseDraft
	}{
		{"one draft with no phase", []phaseDraft{
			{"a", "", `{number: 1, name: "Base"}`},
			{"b", "", ""},
		}},
		{"number 0", []phaseDraft{
			{"a", "", `{number: 0, name: "Base"}`},
			{"b", "", `{number: 1, name: "Base"}`},
		}},
		{"empty name", []phaseDraft{
			{"a", "", `{number: 1, name: "Base"}`},
			{"b", "", `{number: 2, name: "  "}`},
		}},
		{"number 2 with two names", []phaseDraft{
			{"a", "", `{number: 1, name: "Base"}`},
			{"b", "a", `{number: 2, name: "Build"}`},
			{"c", "a", `{number: 2, name: "Ship"}`},
		}},
		{"phase 1 with a dep in phase 2", []phaseDraft{
			{"a", "b", `{number: 1, name: "Base"}`},
			{"b", "", `{number: 2, name: "Build"}`},
		}},
		{"number is not an integer", []phaseDraft{
			{"a", "", `{number: one, name: "Base"}`},
			{"b", "", `{number: 1, name: "Base"}`},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, drafts, _, found, err := extractPilotDraftsBlock(phasedListReply(tt.drafts...))
			if !found || err != nil || len(drafts) != len(tt.drafts) {
				t.Fatalf("drafts=%+v found=%v err=%v", drafts, found, err)
			}
			for i, d := range drafts {
				src := tt.drafts[i]
				if d.Phase != nil {
					t.Errorf("draft %s phase = %+v, want nil", d.ID, d.Phase)
				}
				wantDeps := trimmedStrings(strings.Split(src.deps, ","))
				if d.ID != src.id || d.Title != "fix(x): "+src.id || d.Body != "## Context\nbody of "+src.id ||
					!reflect.DeepEqual(d.Labels, []string{"bug"}) || !reflect.DeepEqual(d.Deps, wantDeps) {
					t.Errorf("draft %d = %+v, want the fields of the reply unchanged", i, d)
				}
			}
		})
	}
}

func TestDraftsBlock_PhaseNormalizeKeepsOtherFields(t *testing.T) {
	drafts := []TicketDraft{{
		ID: "a", Title: "t", Body: "b", Labels: []string{"x"}, Deps: []string{},
		Kind: DraftKindEpic, Shippable: DraftShippable{OK: false, Reasons: []string{"r"}},
		Phase: &DraftPhase{Number: 0, Name: "Base"},
	}}
	normalizeDraftPhases(drafts)
	if drafts[0].Phase != nil || drafts[0].Kind != DraftKindEpic || drafts[0].Shippable.OK || len(drafts[0].Shippable.Reasons) != 1 {
		t.Errorf("draft = %+v, want only the phase dropped", drafts[0])
	}
}
