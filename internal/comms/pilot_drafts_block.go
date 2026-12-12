package comms

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// maxDraftsPerReport bounds one drafting reply so a runaway model cannot flood
// the console review screen.
const maxDraftsPerReport = 20

// Rune caps of the advisory goal and phase name (GH-7010).
const (
	maxDraftsGoalRunes     = 200
	maxDraftPhaseNameRunes = 80
)

// Draft kinds set by the shippable check.
const (
	DraftKindTicket = "ticket"
	DraftKindEpic   = "epic"
)

// DraftShippable is the machine verdict of the shippable check for one draft.
type DraftShippable struct {
	OK      bool     `json:"ok"`
	Reasons []string `json:"reasons"`
}

// DraftPhase is the advisory step of the plan a draft belongs to. It never
// changes the kind or the shippable verdict of a draft.
type DraftPhase struct {
	Number int    `json:"number"`
	Name   string `json:"name"`
}

// TicketDraft is one issue drafted from a research report. Nothing files it:
// the console reviews it and files it after approval. Phase is set on each
// draft of a reply or on none (see normalizeDraftPhases).
type TicketDraft struct {
	ID        string         `json:"id"`
	Title     string         `json:"title"`
	Labels    []string       `json:"labels"`
	Body      string         `json:"body"`
	Deps      []string       `json:"deps"`
	Kind      string         `json:"kind"`
	Shippable DraftShippable `json:"shippable"`
	Phase     *DraftPhase    `json:"phase,omitempty"`
}

var pilotDraftsBlockRE = regexp.MustCompile("(?ms)^```pilot-drafts[ \t]*\r?\n(.*?)^```[ \t]*$")

type draftYAML struct {
	ID     string   `yaml:"id"`
	Title  string   `yaml:"title"`
	Labels []string `yaml:"labels"`
	Body   string   `yaml:"body"`
	Deps   []string `yaml:"deps"`
	// Phase is decoded on its own so a malformed phase drops the phases of
	// the reply instead of failing the whole block.
	// A value, not a pointer: yaml.v3 leaves a *yaml.Node field empty.
	Phase yaml.Node `yaml:"phase"`
}

type draftPhaseYAML struct {
	Number int    `yaml:"number"`
	Name   string `yaml:"name"`
}

// extractPilotDraftsBlock splits a drafting reply into prose and the last
// fenced pilot-drafts block: a YAML list of {id, title, labels, body, deps,
// phase} or a mapping {goal, drafts}. goal is empty for the list form.
// found is false when there is no block; found with err set means the block is
// unusable. The returned drafts carry no kind or shippable verdict yet.
func extractPilotDraftsBlock(reply string) (text string, drafts []TicketDraft, goal string, found bool, err error) {
	text, drafts, goal, found, err = parsePilotDraftsBlock(reply)
	if err != nil {
		return text, nil, "", found, err
	}
	normalizeDraftPhases(drafts)
	return text, drafts, goal, found, nil
}

func parsePilotDraftsBlock(reply string) (text string, drafts []TicketDraft, goal string, found bool, err error) {
	locs := pilotDraftsBlockRE.FindAllStringSubmatchIndex(reply, -1)
	if len(locs) == 0 {
		return reply, nil, "", false, nil
	}
	loc := locs[len(locs)-1]
	text = strings.TrimRight(reply[:loc[0]]+reply[loc[1]:], " \t\r\n")
	raw := []byte(reply[loc[2]:loc[3]])

	var list []draftYAML
	if yerr := yaml.Unmarshal(raw, &list); yerr != nil {
		// Tolerate a mapping with a top-level "drafts" key.
		var wrapped struct {
			Goal   string      `yaml:"goal"`
			Drafts []draftYAML `yaml:"drafts"`
		}
		if werr := yaml.Unmarshal(raw, &wrapped); werr != nil || len(wrapped.Drafts) == 0 {
			return text, nil, "", true, fmt.Errorf("invalid YAML: %w", yerr)
		}
		list = wrapped.Drafts
		goal = cleanDraftsGoal(wrapped.Goal)
	}
	switch {
	case len(list) == 0:
		return text, nil, "", true, errors.New("no drafts in the block")
	case len(list) > maxDraftsPerReport:
		return text, nil, "", true, fmt.Errorf("%d drafts exceeds the limit of %d", len(list), maxDraftsPerReport)
	}

	seen := make(map[string]bool, len(list))
	for i, d := range list {
		id := strings.TrimSpace(d.ID)
		title := strings.TrimSpace(d.Title)
		switch {
		case id == "":
			return text, nil, "", true, fmt.Errorf("draft %d: id is empty", i+1)
		case seen[id]:
			return text, nil, "", true, fmt.Errorf("draft %d: duplicate id %q", i+1, id)
		case title == "":
			return text, nil, "", true, fmt.Errorf("draft %q: title is empty", id)
		case strings.TrimSpace(d.Body) == "":
			return text, nil, "", true, fmt.Errorf("draft %q: body is empty", id)
		}
		seen[id] = true
		drafts = append(drafts, TicketDraft{
			ID: id, Title: title, Body: d.Body,
			Labels: nonNilStrings(d.Labels), Deps: trimmedStrings(d.Deps),
			Phase: decodeDraftPhase(&d.Phase),
		})
	}
	return text, drafts, goal, true, nil
}

// decodeDraftPhase returns nil for a missing or malformed phase.
func decodeDraftPhase(n *yaml.Node) *DraftPhase {
	if n.Kind == 0 {
		return nil
	}
	var p draftPhaseYAML
	if n.Decode(&p) != nil {
		return nil
	}
	return &DraftPhase{Number: p.Number, Name: p.Name}
}

// cleanDraftsGoal trims the goal, turns each line break into one space and
// cuts it to maxDraftsGoalRunes.
func cleanDraftsGoal(goal string) string {
	goal = strings.TrimSpace(goal)
	goal = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(goal)
	return cutRunes(goal, maxDraftsGoalRunes)
}

// normalizeDraftPhases keeps the phases of a reply only when they form one
// consistent plan: each draft has a phase with a number >= 1 and a non-empty
// name, one number has one name, and no draft is in a phase before a phase of
// one of its deps in the list. Otherwise it drops the phase of each draft.
// Before the check, mergeDraftPhases joins the phases with the same name into
// one and numbers them from 1 with no gap (GH-7027). Kept names are trimmed
// and cut to maxDraftPhaseNameRunes. No other field of a draft changes.
//
// Decision: phases are advisory, so an inconsistent set is dropped as a whole
// rather than failing the reply or adding a shippable reason.
func normalizeDraftPhases(drafts []TicketDraft) {
	mergeDraftPhases(drafts)
	if !draftPhasesConsistent(drafts) {
		for i := range drafts {
			drafts[i].Phase = nil
		}
		return
	}
	for i := range drafts {
		p := drafts[i].Phase
		drafts[i].Phase = &DraftPhase{Number: p.Number, Name: cutRunes(strings.TrimSpace(p.Name), maxDraftPhaseNameRunes)}
	}
}

// mergeDraftPhases treats a phase as a named group: phases whose names are
// equal after a trim and a cut to maxDraftPhaseNameRunes, in any letter case
// and with each run of space as one space, become one phase with the lowest
// number of its members and the trimmed, cut name of the member with that
// number. The groups are then numbered from 1 with no gap in the order of
// their lowest number. It runs only when each draft has a phase with a number
// >= 1 and a non-empty name and no number of the reply has two different
// names; otherwise it changes nothing, so two different names on one number
// fail draftPhasesConsistent. It changes no other field.
//
// Decision: a model gave one phase per dependency level and reused one name
// on two numbers (live run 2026-12-12); joining by name keeps the plan the
// person asked for instead of dropping it or showing one name twice.
func mergeDraftPhases(drafts []TicketDraft) {
	type group struct {
		number int
		name   string
	}
	groups := make(map[string]*group, len(drafts))
	keys := make([]string, len(drafts))
	keyOf := make(map[int]string, len(drafts))
	for i, d := range drafts {
		if d.Phase == nil || d.Phase.Number < 1 {
			return
		}
		// The cut comes before the key, so names that show the same are one group.
		name := cutRunes(strings.TrimSpace(d.Phase.Name), maxDraftPhaseNameRunes)
		if name == "" {
			return
		}
		key := strings.ToLower(strings.Join(strings.Fields(name), " "))
		if prev, ok := keyOf[d.Phase.Number]; ok && prev != key {
			return
		}
		keyOf[d.Phase.Number] = key
		keys[i] = key
		if g, ok := groups[key]; !ok {
			groups[key] = &group{number: d.Phase.Number, name: name}
		} else if d.Phase.Number < g.number {
			g.number, g.name = d.Phase.Number, name
		}
	}
	lowest := make([]int, 0, len(groups))
	seen := make(map[int]bool, len(groups))
	for _, g := range groups {
		if !seen[g.number] {
			seen[g.number] = true
			lowest = append(lowest, g.number)
		}
	}
	sort.Ints(lowest)
	renumber := make(map[int]int, len(lowest))
	for i, n := range lowest {
		renumber[n] = i + 1
	}
	for i := range drafts {
		g := groups[keys[i]]
		drafts[i].Phase = &DraftPhase{Number: renumber[g.number], Name: g.name}
	}
}

func draftPhasesConsistent(drafts []TicketDraft) bool {
	nameOf := make(map[int]string, len(drafts))
	phaseOf := make(map[string]int, len(drafts))
	for _, d := range drafts {
		if d.Phase == nil || d.Phase.Number < 1 {
			return false
		}
		name := strings.TrimSpace(d.Phase.Name)
		if name == "" {
			return false
		}
		if prev, ok := nameOf[d.Phase.Number]; ok && prev != name {
			return false
		}
		nameOf[d.Phase.Number] = name
		phaseOf[d.ID] = d.Phase.Number
	}
	for _, d := range drafts {
		for _, dep := range d.Deps {
			if n, ok := phaseOf[dep]; ok && d.Phase.Number < n {
				return false
			}
		}
	}
	return true
}

// cutRunes cuts s to at most n runes.
func cutRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

// trimmedStrings returns a non-nil copy of in with blanks dropped.
func trimmedStrings(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}
