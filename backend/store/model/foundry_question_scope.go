package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

// QuestionScope is where a question of a version with subgraphs was asked to
// read, as its asker sent it: ScopeAuto, ScopePick or ScopeAll, kept as
// foundry_questions.scope. A nil QuestionScope is a question that sent none,
// which inherits its thread's (the ask worker resolves it at each attempt).
// What the Analyst read is the result's scope, not this.
type QuestionScope interface{ isQuestionScope() }

// ScopeAuto routes: the Analyst opens the subgraphs the question needs, and
// widens on a miss. Sent, it resets a thread to routing with no start.
type ScopeAuto struct{}

// ScopePick reads only its subgraphs (and those they use). Only
// NewScopePick makes one, so its names are 1 to MaxSubgraphs valid subgraph
// names, distinct and sorted; the zero ScopePick is no scope and is never
// stored.
type ScopePick struct{ subgraphs []string }

// ScopeAll reads every subgraph.
type ScopeAll struct{}

func (ScopeAuto) isQuestionScope() {}
func (ScopePick) isQuestionScope() {}
func (ScopeAll) isQuestionScope()  {}

// ErrScopePickNames is NewScopePick's refusal of a pick of no names, too
// many or one named twice, in the API's words.
var ErrScopePickNames = fmt.Errorf("scope.pick names 1 to %d subgraphs, each once", MaxSubgraphs)

// errScopeShape is what a stored or sent scope that is none of the three
// reads as.
var errScopeShape = errors.New(`a question's scope is {"auto":{}}, {"pick":[...]} or {"all":{}}`)

// NewScopePick is a pick of names, sorted: 1 to MaxSubgraphs of them, each a
// valid subgraph name (ValidSubgraphName) and each once. Whether the
// question's version declares them is the API's to check.
//
//	pick, _ := NewScopePick([]string{"usage", "billing"})
//	pick.Subgraphs() // ["billing", "usage"]
//	_, err := NewScopePick([]string{"billing", "billing"})
//	// err: scope.pick names 1 to 16 subgraphs, each once
func NewScopePick(names []string) (ScopePick, error) {
	sorted := slices.Sorted(slices.Values(names))
	if len(sorted) == 0 || len(sorted) > MaxSubgraphs || len(slices.Compact(slices.Clone(sorted))) != len(sorted) {
		return ScopePick{}, ErrScopePickNames
	}
	if i := slices.IndexFunc(sorted, func(n string) bool { return !ValidSubgraphName(n) }); i >= 0 {
		return ScopePick{}, fmt.Errorf("scope.pick names %q, which is not a subgraph's name", sorted[i])
	}
	return ScopePick{subgraphs: sorted}, nil
}

// Subgraphs is the pick's names, sorted; the caller may change what it gets.
func (s ScopePick) Subgraphs() []string { return slices.Clone(s.subgraphs) }

// MarshalQuestionScope writes scope as its column keeps it: {"auto":{}},
// {"pick":["billing","core"]} or {"all":{}}. A nil scope, or the zero
// ScopePick, is an error: a question that sent none stores NULL.
//
//	raw, _ := MarshalQuestionScope(ScopeAll{}) // {"all":{}}
func MarshalQuestionScope(scope QuestionScope) ([]byte, error) {
	switch s := scope.(type) {
	case ScopeAuto:
		return []byte(`{"auto":{}}`), nil
	case ScopeAll:
		return []byte(`{"all":{}}`), nil
	case ScopePick:
		if len(s.subgraphs) == 0 {
			return nil, ErrScopePickNames
		}
		return json.Marshal(map[string][]string{"pick": s.subgraphs})
	default:
		return nil, fmt.Errorf("no question scope to write: %T", scope)
	}
}

// ParseQuestionScope reads a scope as MarshalQuestionScope writes it,
// strictly: exactly one of `auto` and `all` (each an empty object) and
// `pick` (an array of names NewScopePick takes), nothing beside it or after
// it. No bytes (a NULL column) is nil, a question that sent none; JSON null
// is refused, since nothing stores it.
//
//	scope, _ := ParseQuestionScope([]byte(`{"pick": ["usage", "billing"]}`))
//	scope.(ScopePick).Subgraphs() // ["billing", "usage"]
//	scope, _ = ParseQuestionScope(nil) // nil
func ParseQuestionScope(data []byte) (QuestionScope, error) {
	if len(data) == 0 {
		return nil, nil
	}
	var tagged map[string]json.RawMessage
	if err := json.Unmarshal(data, &tagged); err != nil || len(tagged) != 1 {
		return nil, errScopeShape
	}
	for mode, value := range tagged {
		switch mode {
		case "auto", "all":
			var empty map[string]json.RawMessage
			if err := json.Unmarshal(value, &empty); err != nil || empty == nil || len(empty) > 0 {
				return nil, errScopeShape
			}
			if mode == "auto" {
				return ScopeAuto{}, nil
			}
			return ScopeAll{}, nil
		case "pick":
			var names []string
			if err := json.Unmarshal(value, &names); err != nil || names == nil {
				return nil, errScopeShape
			}
			return NewScopePick(names)
		}
	}
	return nil, errScopeShape
}

// SameQuestionScope reports whether a and b are the same scope, by value:
// the same mode and, for a pick, the same names. Two nils are the same (both
// sent none); nil and any scope are not.
//
//	pick, _ := NewScopePick([]string{"billing"})
//	again, _ := NewScopePick([]string{"billing"})
//	SameQuestionScope(pick, again)            // true
//	SameQuestionScope(ScopeAuto{}, ScopeAll{}) // false
func SameQuestionScope(a, b QuestionScope) bool {
	pa, aPick := a.(ScopePick)
	pb, bPick := b.(ScopePick)
	if aPick || bPick {
		return aPick && bPick && slices.Equal(pa.subgraphs, pb.subgraphs)
	}
	return a == b
}

// ThreadScopeRow is what one earlier question of a thread says of where the
// next one, sent no scope, reads (ListFoundryQuestionThreadScopes): the
// scope it was sent and where it read, with what the ask worker needs to
// keep a grantee to the questions it may be told of, as it keeps its
// history (the load it asked, and what it held of it).
type ThreadScopeRow struct {
	ID     string
	LoadID string
	// Seen and SeenItems are FoundryQuestion's: what the grantee that asked
	// it held of its load, if not all of it, and the items of audienced
	// sources its documents were of.
	Seen      *access.Inputs
	SeenItems []access.ItemRef
	// Scope is the scope it was sent; nil for none.
	Scope QuestionScope
	// Record is its result's `scope` (ask_result.json ScopeRecord) as stored,
	// for engine.DecodeAskScopeRecord to read; nil when its result
	// has none (no result yet, a whole version's, or from before contract
	// 4.48.0).
	Record json.RawMessage
}
