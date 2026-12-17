// Package ontologyplan is a subgraph plan's rules, without the store or the
// API: whether a plan may be stored (Validate, Expand), what it is expected
// to cost (Estimate, MeasureRates, UnitCap), and what its run does next
// (Next). The plan's types are the store's (model.DraftPlan and its
// entries), which the stored JSON is; everything here is pure and decides
// from what it is given.
package ontologyplan

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

const (
	// maxDescriptionBytes bounds an entry's description, as the engine's
	// Start.scope does (contract 4.49.0).
	maxDescriptionBytes = 240
	// maxGoalChars bounds a plan's goal, as GenerateOntology bounds one.
	maxGoalChars = 2000
)

// Base is the version a plan is made over: the subgraphs it declares, in
// name order. A nil *Base is an ontology with no version, and a Base with
// no subgraphs a version that isn't split, which no plan may be made over.
type Base struct {
	Subgraphs []BaseSubgraph
}

// BaseSubgraph is one `[subgraphs.<name>]` table of the base's ontology.toml,
// and the sources its mappings and routes read, which the caller resolves
// from the version's subgraph sources (NewBase leaves them empty). Expand
// gives a dependent it adds those sources.
type BaseSubgraph struct {
	Name        string
	Description string
	Uses        []string
	Sources     []model.PlanSourceRef
}

// NewBase reads the subgraphs an ontology.toml declares, with their
// descriptions and uses, in name order. Like model.OntologySubgraphs, the
// read is lenient (the engine judges the file): what is not a table is no
// subgraph, a description that is not a string reads empty, uses keep their
// strings, and only a file that is not TOML is an error.
//
//	base, _ := NewBase("[subgraphs.sales]\ndescription = \"Orders.\"\nuses = [\"core\"]\n[subgraphs.core]\n")
//	// base.Subgraphs: [{Name: "core"}, {Name: "sales", Description: "Orders.", Uses: ["core"]}]
func NewBase(ontologyTOML string) (*Base, error) {
	var file map[string]any
	if _, err := toml.Decode(ontologyTOML, &file); err != nil {
		return nil, err
	}
	declared, _ := file["subgraphs"].(map[string]any)
	base := &Base{}
	for name, s := range declared {
		table, ok := s.(map[string]any)
		if !ok {
			continue
		}
		description, _ := table["description"].(string)
		list, _ := table["uses"].([]any)
		var uses []string
		for _, u := range list {
			if use, ok := u.(string); ok {
				uses = append(uses, use)
			}
		}
		base.Subgraphs = append(base.Subgraphs, BaseSubgraph{Name: name, Description: description, Uses: uses})
	}
	slices.SortFunc(base.Subgraphs, func(a, b BaseSubgraph) int { return strings.Compare(a.Name, b.Name) })
	return base, nil
}

// subgraph is the base's subgraph of that name, if it declares one.
func (b *Base) subgraph(name string) (BaseSubgraph, bool) {
	if b == nil {
		return BaseSubgraph{}, false
	}
	i := slices.IndexFunc(b.Subgraphs, func(s BaseSubgraph) bool { return s.Name == name })
	if i < 0 {
		return BaseSubgraph{}, false
	}
	return b.Subgraphs[i], true
}

// dependents are the base's subgraphs that use name, directly or through
// others, ordered so each comes after every one of them it uses, ties in
// name order: the order their redrafts must run in.
func (b *Base) dependents(name string) []BaseSubgraph {
	if b == nil {
		return nil
	}
	reaches := map[string]bool{name: true}
	for grew := true; grew; {
		grew = false
		for _, s := range b.Subgraphs {
			if !reaches[s.Name] && slices.ContainsFunc(s.Uses, func(u string) bool { return reaches[u] }) {
				reaches[s.Name], grew = true, true
			}
		}
	}
	// Kahn's order over the dependents, by name among those ready. A cycle
	// among them (the engine condenses those) leaves its members to the end,
	// in name order, rather than dropping them.
	var out []BaseSubgraph
	placed := map[string]bool{name: true}
	pending := slices.DeleteFunc(slices.Clone(b.Subgraphs), func(s BaseSubgraph) bool { return !reaches[s.Name] || s.Name == name })
	for len(pending) > 0 {
		i := slices.IndexFunc(pending, func(s BaseSubgraph) bool {
			return !slices.ContainsFunc(s.Uses, func(u string) bool { return reaches[u] && !placed[u] })
		})
		if i < 0 {
			i = 0
		}
		placed[pending[i].Name] = true
		out = append(out, pending[i])
		pending = slices.Delete(pending, i, i+1)
	}
	return out
}

// Caps bound a plan: UnitCap is the most own sources one entry drafts in a
// step (UnitCap), MaxTables the most tables and table files the run's
// generations read together (foundry.ontology.max_tables; 0 for no cap).
type Caps struct {
	UnitCap   int
	MaxTables int
}

// Expand is plan as it is stored and run: each entry's description
// trimmed, as the engine keeps a scope's (so a redraft compares with what it
// wrote), and, with IncludeDependents, after its entries a redraft of every
// base subgraph that uses one it redrafts, directly or through others, and
// that it doesn't already hold: so those redrafts can use what the
// redrafted subgraphs add. Each is the base's subgraph as it is
// (description, uses, sources), in an order where each comes after what it
// uses. A plan without IncludeDependents, or that holds them all, gains no
// entry; Expand of an expanded plan changes nothing.
//
//	// base: core; sales uses core; support uses sales.
//	Expand(model.DraftPlan{IncludeDependents: true, Entries: []model.PlanEntry{{Name: "core", Description: " People. ", Mode: model.PlanEntryRedraft}}}, base)
//	// entries: core ("People."), sales, support (each a redraft)
func Expand(plan model.DraftPlan, base *Base) model.DraftPlan {
	entries := slices.Clone(plan.Entries)
	for i := range entries {
		entries[i].Description = strings.TrimSpace(entries[i].Description)
	}
	plan.Entries = entries
	if !plan.IncludeDependents {
		return plan
	}
	held := func(name string) bool {
		return slices.ContainsFunc(entries, func(e model.PlanEntry) bool { return e.Name == name })
	}
	for _, e := range plan.Entries {
		if e.Mode != model.PlanEntryRedraft {
			continue
		}
		for _, d := range base.dependents(e.Name) {
			if held(d.Name) {
				continue
			}
			entries = append(entries, model.PlanEntry{
				Name: d.Name, Description: d.Description, Uses: slices.Clone(d.Uses),
				Sources: slices.Clone(d.Sources), Mode: model.PlanEntryRedraft,
			})
		}
	}
	plan.Entries = entries
	return plan
}

// Validate refuses a plan that can't be stored or run over base, with the
// words to show the person who wrote it (the API's INVALID_ARGUMENT): the
// first thing wrong, in entry order.
//
//   - 1 to model.MaxSubgraphs entries, and the base's subgraphs with the
//     plan's new ones at most model.MaxSubgraphs; a goal of at most 2,000
//     characters.
//   - A base, when there is one, split into subgraphs.
//   - Names: valid subgraph names (model.ValidSubgraphName), each entry's
//     once; a draft names a subgraph the base doesn't declare, a redraft
//     one it does.
//   - Descriptions not blank and of at most 240 bytes; a redraft keeps its subgraph's
//     description and uses (the engine refuses a scope that changes them).
//   - Uses: each an earlier entry, or a base subgraph no later entry
//     redrafts; never the entry itself, never twice.
//   - Sources: at least one, none twice, at most caps.UnitCap; the plan's
//     tables and table files (an API source read as a table counts as one),
//     with those the base's subgraphs read, at most caps.MaxTables.
//   - With IncludeDependents, every base subgraph using one the plan
//     redrafts is in it too (Expand adds them).
//
// LeftOut is the proposal's account and is not checked.
func Validate(plan model.DraftPlan, base *Base, caps Caps) error {
	switch {
	case len(plan.Entries) == 0:
		return errors.New("a plan drafts at least one subgraph")
	case len(plan.Entries) > model.MaxSubgraphs:
		return fmt.Errorf("a plan drafts at most %d subgraphs", model.MaxSubgraphs)
	case utf8.RuneCountInString(plan.Goal) > maxGoalChars:
		return fmt.Errorf("the goal is at most %d characters", maxGoalChars)
	case base != nil && len(base.Subgraphs) == 0:
		return errors.New("this ontology isn't split into subgraphs yet: split it on the version's Subgraphs tab first")
	}
	declared := 0
	if base != nil {
		declared = len(base.Subgraphs)
	}
	for _, e := range plan.Entries {
		if e.Mode == model.PlanEntryDraft {
			declared++
		}
	}
	if declared > model.MaxSubgraphs {
		return fmt.Errorf("this plan would make %d subgraphs, and an ontology has at most %d", declared, model.MaxSubgraphs)
	}
	at := map[string]int{} // entry index by name
	for i, e := range plan.Entries {
		if err := validateEntry(plan, i, base, caps, at); err != nil {
			return err
		}
		at[e.Name] = i
	}
	if err := validateTables(plan, base, caps); err != nil {
		return err
	}
	if plan.IncludeDependents {
		for _, e := range plan.Entries {
			if e.Mode != model.PlanEntryRedraft {
				continue
			}
			for _, d := range base.dependents(e.Name) {
				if _, ok := at[d.Name]; !ok {
					return fmt.Errorf("%s uses %s: redraft it too, or don't redraft the subgraphs that use it", d.Name, e.Name)
				}
			}
		}
	}
	return nil
}

// validateEntry checks entry i, given the entries before it (at).
func validateEntry(plan model.DraftPlan, i int, base *Base, caps Caps, at map[string]int) error {
	e := plan.Entries[i]
	if !model.ValidSubgraphName(e.Name) {
		return fmt.Errorf("%q isn't a subgraph name: a lower-case letter, then lower-case letters, digits or _, at most 64 bytes, "+
			"and not all, auto, bridges, default, foundry, none or foundry_…", e.Name)
	}
	if _, ok := at[e.Name]; ok {
		return fmt.Errorf("%s is in the plan twice", e.Name)
	}
	switch {
	case strings.TrimSpace(e.Description) == "":
		// The engine refuses a scope, or a dependent, without one.
		return fmt.Errorf("%s has no description: say what it holds", e.Name)
	case len(e.Description) > maxDescriptionBytes:
		return fmt.Errorf("%s's description is %d bytes; a subgraph's is at most %d", e.Name, len(e.Description), maxDescriptionBytes)
	}
	own, inBase := base.subgraph(e.Name)
	switch {
	case !e.Mode.Valid():
		return fmt.Errorf("%s is drafted or redrafted, not %q", e.Name, e.Mode)
	case e.Mode == model.PlanEntryDraft && inBase:
		return fmt.Errorf("%s is already a subgraph of this version: redraft it instead", e.Name)
	case e.Mode == model.PlanEntryRedraft && !inBase:
		return fmt.Errorf("%s isn't a subgraph of this version: add it as a new subgraph", e.Name)
	case e.Mode == model.PlanEntryRedraft && strings.TrimSpace(e.Description) != strings.TrimSpace(own.Description):
		return fmt.Errorf("%s's description differs from the version's: a redraft keeps its subgraph's description and uses", e.Name)
	case e.Mode == model.PlanEntryRedraft && !sameSet(e.Uses, own.Uses):
		return fmt.Errorf("%s's uses differ from the version's: a redraft keeps its subgraph's description and uses", e.Name)
	}
	for j, u := range e.Uses {
		if slices.Contains(e.Uses[:j], u) {
			return fmt.Errorf("%s uses %s twice", e.Name, u)
		}
		if u == e.Name {
			return fmt.Errorf("%s can't use itself", e.Name)
		}
		if _, earlier := at[u]; earlier {
			continue
		}
		if later := slices.IndexFunc(plan.Entries[i+1:], func(l model.PlanEntry) bool { return l.Name == u }); later >= 0 {
			return fmt.Errorf("%s uses %s, which comes later in the plan: move %s first", e.Name, u, u)
		}
		if _, ok := base.subgraph(u); !ok {
			return fmt.Errorf("%s uses %s, which neither the plan nor the version has", e.Name, u)
		}
	}
	if len(e.Sources) == 0 {
		return fmt.Errorf("%s has no sources: give it at least one table, file, document set or API source", e.Name)
	}
	seen := map[model.PlanSource]bool{}
	tablesOnly := true
	for _, s := range e.Sources {
		if s.Source == nil {
			return fmt.Errorf("%s has a source that is none", e.Name)
		}
		if seen[s.Source] {
			return fmt.Errorf("%s has a source twice", e.Name)
		}
		seen[s.Source] = true
		_, table := s.Source.(model.PlanTable)
		tablesOnly = tablesOnly && table
	}
	if units := len(e.Sources); units > caps.UnitCap {
		noun := "sources"
		if tablesOnly {
			noun = "tables"
		}
		return fmt.Errorf("%s has %d %s; one subgraph drafts at most %d in a step: split it", e.Name, units, noun, caps.UnitCap)
	}
	return nil
}

// validateTables checks the tables and table files the run reads together,
// the plan's with those the base's subgraphs read, against caps.MaxTables.
func validateTables(plan model.DraftPlan, base *Base, caps Caps) error {
	if caps.MaxTables <= 0 {
		return nil
	}
	tables := map[model.PlanSource]bool{}
	count := func(sources []model.PlanSourceRef) {
		for _, s := range sources {
			switch src := s.Source.(type) {
			case model.PlanTable, model.PlanFile:
				tables[src] = true
			case model.PlanEventSource:
				if src.Mode == model.PlanEventStructured {
					tables[src] = true
				}
			}
		}
	}
	for _, e := range plan.Entries {
		count(e.Sources)
	}
	if base != nil {
		for _, s := range base.Subgraphs {
			count(s.Sources)
		}
	}
	if len(tables) > caps.MaxTables {
		return fmt.Errorf("this plan reads %d tables and files, and one ontology is drafted from at most %d: leave some out", len(tables), caps.MaxTables)
	}
	return nil
}

// sameSet reports whether a and b hold the same strings, in any order.
func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(slices.Compact(a), slices.Compact(b))
}
