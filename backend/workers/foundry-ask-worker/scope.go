package foundryaskworker

import (
	"slices"

	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// routeHints are the reasons an earlier question's route opened a subgraph
// that the next question, sent no scope, starts from: all but base, whose
// card every question of the version already has, and question, which the
// engine opened on that question's own words: a guess, which a wrong match
// would carry to every follow-up, while the next question's own words are
// routed again at no model cost.
var routeHints = []ontologyagent.AskOpenedBy{
	ontologyagent.OpenedStart, ontologyagent.OpenedFocus, ontologyagent.OpenedRoute, ontologyagent.OpenedWiden,
}

// resolveScope is the scope a question is asked with, at each attempt: what
// it was sent, else what its thread last said. split is the subgraphs of the
// version the question reads (q.VersionID's, never the load's or the current
// one's), none for a version without them; flagOn is
// foundry.ontology.split_subgraphs; may says which of them the asker may
// pick (anyPick, but for a grantee holding only part of the load, who may
// pick only the subgraphs its subgraph grants give: heldLoad.pickable);
// thread is ListFoundryQuestionThreadScopes, newest first, keeping only rows
// the grantee may be told of.
//
// It sends, in this order (the build spec's rows):
//   - 1, a version without subgraphs: nil, no scope, as before them;
//   - 2, choosing subgraphs off: AskAll, so nothing routes;
//   - 3, sent auto: AskRoute with no start, which resets the thread's;
//   - 4, sent a pick: as 6b, with its names;
//   - 5, sent all: AskAll.
//
// Sent none, the first row of thread that was sent a scope or whose result
// recorded one it can read decides (a row with neither, still queued or
// from before scopes, is skipped):
//   - 6a, no such row: AskRoute with no start;
//   - 6b, a pick: AskOnly of its names the version has, or, once any of
//     them is gone or is one the asker may no longer pick (a grant of it
//     lost), AskRoute starting from them;
//   - 6c, all: AskAll;
//   - 6d, auto, or none with a recorded route: AskRoute starting from what
//     that route opened, but its base and what its question's words opened,
//     that the version has;
//   - 6e, none with a recorded pick: as 6b, with its pinned names, or, when
//     it pinned none (a pick of the base, which the engine records as
//     base), its base names;
//   - 6f, none with a recorded all: AskAll.
//
// For example:
//
//	resolveScope([]string{"billing", "core"}, true, anyPick, nil, nil)
//	// AskRoute{Start: []}
//	resolveScope(nil, true, anyPick, model.ScopeAll{}, nil)
//	// nil: a version without subgraphs
//
// A record the engine wrote that DecodeAskScopeRecord refuses is no record.
func resolveScope(split []string, flagOn bool, may pickable, sent model.QuestionScope, thread []model.ThreadScopeRow) ontologyagent.AskScope {
	switch {
	case len(split) == 0:
		return nil
	case !flagOn:
		return ontologyagent.AskAll{}
	case sent != nil:
		return scopeOf(split, may, sent, nil)
	}
	for _, row := range thread {
		var record *ontologyagent.AskScopeRecord
		if row.Record != nil {
			if r, err := ontologyagent.DecodeAskScopeRecord(row.Record); err == nil {
				record = &r
			}
		}
		if row.Scope == nil && record == nil {
			continue
		}
		return scopeOf(split, may, row.Scope, record)
	}
	return ontologyagent.AskRoute{Start: []string{}}
}

// scopeOf is the scope sent, or with none what record says (rows 3 to 6 of
// resolveScope): record is nil only when a scope was sent.
func scopeOf(split []string, may pickable, sent model.QuestionScope, record *ontologyagent.AskScopeRecord) ontologyagent.AskScope {
	switch sent := sent.(type) {
	case model.ScopeAll:
		return ontologyagent.AskAll{}
	case model.ScopePick:
		return pickOf(split, may, sent.Subgraphs())
	case model.ScopeAuto:
		// Whatever it read: one asked with choosing subgraphs off read all.
		return ontologyagent.AskRoute{Start: within(split, opened(record, routeHints...))}
	}
	switch record.Mode {
	case ontologyagent.AskScopeAll:
		return ontologyagent.AskAll{}
	case ontologyagent.AskScopeOnly:
		// A pin of the base is recorded as base alone: it is still that pick.
		pinned := opened(record, ontologyagent.OpenedPinned)
		if len(pinned) == 0 {
			pinned = opened(record, ontologyagent.OpenedBase)
		}
		return pickOf(split, may, pinned)
	default:
		return ontologyagent.AskRoute{Start: within(split, opened(record, routeHints...))}
	}
}

// pickable says whether the asker may pick a subgraph: rechecked at each
// attempt, so a grant lost since the pick was sent routes instead.
type pickable func(subgraph string) bool

// anyPick is an asker that may pick every subgraph: one that isn't a
// grantee, or holds all of the load.
func anyPick(string) bool { return true }

// pickOf asks only names, those the version has: all of them, when the asker
// may pick each (a grantee holding part of the load picks among the
// subgraphs its grants give, which the engine takes beside its visibility).
// A name the version dropped, or one the asker may no longer pick, makes
// them where a route starts instead.
func pickOf(split []string, may pickable, names []string) ontologyagent.AskScope {
	kept := within(split, names)
	if len(kept) == 0 || len(kept) < len(names) || slices.ContainsFunc(kept, func(n string) bool { return !may(n) }) {
		return ontologyagent.AskRoute{Start: kept}
	}
	return ontologyagent.AskOnly{Subgraphs: kept}
}

// opened is the subgraphs record opened by one of reasons, in open order;
// none for no record.
func opened(record *ontologyagent.AskScopeRecord, reasons ...ontologyagent.AskOpenedBy) []string {
	out := []string{}
	if record == nil {
		return out
	}
	for _, o := range record.Opened {
		if slices.Contains(reasons, o.By) {
			out = append(out, o.Subgraph)
		}
	}
	return out
}

// within is names that split has, in their order, each once.
func within(split, names []string) []string {
	out := []string{}
	for _, name := range names {
		if slices.Contains(split, name) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}
