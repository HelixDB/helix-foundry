package ontologyagent

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// scoped.go is a plan step's scoped turn (contract 4.49.0): the sources it
// sends, the check that it wrote only its subgraph, and the stored draft
// that keeps the base's items of every other subgraph as they were stored.

// BaseUnreadMessage is the message of a scoped step whose base version can't be
// read: a step never falls back to drafting from the sources alone, which
// would drop every other subgraph.
const BaseUnreadMessage = "the base version of this step can't be read"

// scopedIDs are the source ids a scoped turn is sent: the scope's own and
// its interface's. A whole draft's (nil scope) are every source.
func scopedIDs(scope *model.OntologyScope) func(id string) bool {
	if scope == nil {
		return func(string) bool { return true }
	}
	sent := map[string]bool{}
	for _, id := range slices.Concat(scope.Sources, scope.Interface) {
		sent[id] = true
	}
	return func(id string) bool { return sent[id] }
}

// AssertScoped checks that a scoped turn's result, of subgraph over base
// (nil for a step without one), changed nothing but its subgraph, as the
// engine checked before writing it: the result says it drafted subgraph
// over base's hash (BaseOf, scoped), and every item outside its own
// (scoped.owned) and those of the base it removed is in both drafts with
// the same toml. Anything else is an "internal: …" error naming the first
// item, by id, that differs.
//
//	AssertScoped(&base, "sales", turn) // nil: only sales's items changed
func AssertScoped(base *Definition, subgraph string, turn TurnResult) error {
	scoped := turn.Scoped
	switch {
	case scoped == nil:
		return errors.New("internal: the scoped turn's result says nothing of its subgraph")
	case scoped.Subgraph != subgraph:
		return fmt.Errorf("internal: the scoped turn drafted %s, not %s", scoped.Subgraph, subgraph)
	}
	want := map[string]string{}
	if base != nil {
		bundle, err := BaseOf(*base, true)
		if err != nil {
			return fmt.Errorf("internal: the scoped turn's base doesn't read: %w", err)
		}
		if scoped.BaseSHA256 == nil || *scoped.BaseSHA256 != bundle.SHA256 {
			return errors.New("internal: the scoped turn drafted over another base")
		}
		items, _, err := draftItems(*base)
		if err != nil {
			return fmt.Errorf("internal: the scoped turn's base doesn't read: %w", err)
		}
		for id, item := range items {
			want[id] = *item.TOML
		}
	} else if scoped.BaseSHA256 != nil {
		return errors.New("internal: the scoped turn drafted over a base, and its step has none")
	}
	var view struct {
		Draft struct {
			Items map[string]struct {
				TOML *string `json:"toml"`
			} `json:"items"`
		} `json:"draft"`
	}
	if err := json.Unmarshal(turn.Draft, &view); err != nil {
		return fmt.Errorf("internal: the scoped turn's draft doesn't read: %w", err)
	}
	got := map[string]string{}
	for id, item := range view.Draft.Items {
		if item.TOML == nil {
			return fmt.Errorf("internal: the scoped turn's item %s has no toml", id)
		}
		got[id] = *item.TOML
	}
	own := map[string]bool{}
	for _, id := range scoped.Owned {
		own[id] = true
	}
	for _, id := range scoped.Removed {
		if _, kept := got[id]; kept || own[id] {
			return fmt.Errorf("internal: scoped turn changed %s", id)
		}
		own[id] = true
	}
	ids := slices.Collect(maps.Keys(want))
	for id := range got {
		if _, inBase := want[id]; !inBase {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		if own[id] {
			continue
		}
		was, inBase := want[id]
		now, inTurn := got[id]
		if !inBase || !inTurn || was != now {
			return fmt.Errorf("internal: scoped turn changed %s", id)
		}
	}
	return nil
}

// rejoin is a scoped turn's draft view (the agent's DraftView, its
// questions already out) with every item outside its own (scoped.owned) as
// base stores it: its card, verdict and evidence ids, which a carried item
// comes back without. AssertScoped has checked their toml is the base's.
// The site reads cards, never evidence ids, so carried items keep theirs as
// stored. Without a base, the view is as the turn wrote it.
func rejoin(view json.RawMessage, base *Definition, scoped *Scoped) (json.RawMessage, error) {
	if base == nil {
		return view, nil
	}
	var stored struct {
		Draft struct {
			Items map[string]json.RawMessage `json:"items"`
		} `json:"draft"`
	}
	if err := json.Unmarshal(base.Draft, &stored); err != nil {
		return nil, fmt.Errorf("read the base's draft: %w", err)
	}
	var outer, inner map[string]json.RawMessage
	if err := json.Unmarshal(view, &outer); err != nil {
		return nil, fmt.Errorf("read the scoped draft: %w", err)
	}
	if err := json.Unmarshal(outer["draft"], &inner); err != nil {
		return nil, fmt.Errorf("read the scoped draft: %w", err)
	}
	var items map[string]json.RawMessage
	if err := json.Unmarshal(inner["items"], &items); err != nil {
		return nil, fmt.Errorf("read the scoped draft's items: %w", err)
	}
	for id := range items {
		if was, ok := stored.Draft.Items[id]; ok && !slices.Contains(scoped.Owned, id) {
			items[id] = was
		}
	}
	var err error
	if inner["items"], err = json.Marshal(items); err != nil {
		return nil, err
	}
	if outer["draft"], err = json.Marshal(inner); err != nil {
		return nil, err
	}
	return json.Marshal(outer)
}

// scopeRefusal is the engine's words for a scoped start it refused: the
// errors of an invalid_input ({"errors": [...]}) whose message starts
// "scope.", each with its hint, or "" for none. A drifted interface reads
// "scope.interface: mapping.orders no longer fits the sources sent: …. Its
// source changed since subgraph `core` was drafted: redraft subgraph `core`
// first, then this subgraph."
func scopeRefusal(invalid string) string {
	var refusal struct {
		Errors []refusalError `json:"errors"`
	}
	if json.Unmarshal([]byte(invalid), &refusal) != nil {
		return ""
	}
	var said []string
	for _, e := range refusal.Errors {
		if !strings.HasPrefix(e.Message, "scope.") {
			continue
		}
		line := strings.TrimSuffix(e.Message, ".")
		if e.Hint != "" {
			line += ". " + strings.TrimSuffix(e.Hint, ".")
		}
		said = append(said, line)
	}
	if len(said) == 0 {
		return ""
	}
	return strings.Join(said, "; ") + "."
}

// scopeStatus is a scope the engine refused as no TurnRequest (gRPC
// INVALID_ARGUMENT before any event), in its words from the first "scope.",
// or "" for any other error.
func scopeStatus(err error) string {
	s, ok := status.FromError(err)
	if !ok || s.Code() != codes.InvalidArgument {
		return ""
	}
	i := strings.Index(s.Message(), "scope.")
	if i < 0 {
		return ""
	}
	return s.Message()[i:]
}
