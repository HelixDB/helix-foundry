package access

import (
	"cmp"
	"maps"
	"slices"
)

// A subgraph grant gives a principal one named subgraph of an ontology. It
// is never stored as source grants: each read expands it into the table
// and document set targets the subgraph's writers read in the version of
// the ontology's current load (package sourceaccess builds the Claims), so
// it follows the ontology and never drifts.

// SubgraphSet is a set of subgraph names.
type SubgraphSet map[string]struct{}

// Subgraphs is the set of names.
//
//	access.Subgraphs("billing", "core") // {billing, core}
func Subgraphs(names ...string) SubgraphSet {
	s := make(SubgraphSet, len(names))
	for _, n := range names {
		s[n] = struct{}{}
	}
	return s
}

// Has reports whether name is in s.
func (s SubgraphSet) Has(name string) bool {
	_, ok := s[name]
	return ok
}

// Names are s's names, sorted.
func (s SubgraphSet) Names() []string { return slices.Sorted(maps.Keys(s)) }

// Claims are what one version's subgraphs read: each target any of its
// subgraphs' writers (a mapping's table, a table file's set, a route's
// sets) reads, with every subgraph whose writers read it, and, per
// subgraph, how many of its writers' sources resolved to nothing (a table
// not among the version's generation tables, a deleted table file). A
// writer that belongs to no subgraph claims nothing, so a target only it
// reads is in no subgraph. Build one with Claim and Unresolve; the zero
// value claims nothing.
type Claims struct {
	By         map[Target]SubgraphSet
	Unresolved map[string]int
}

// Claim records that subgraph's writers read t.
func (c *Claims) Claim(t Target, subgraph string) {
	if c.By == nil {
		c.By = map[Target]SubgraphSet{}
	}
	if c.By[t] == nil {
		c.By[t] = SubgraphSet{}
	}
	c.By[t][subgraph] = struct{}{}
}

// Unresolve records that one of subgraph's sources resolved to nothing.
func (c *Claims) Unresolve(subgraph string) {
	if c.Unresolved == nil {
		c.Unresolved = map[string]int{}
	}
	c.Unresolved[subgraph]++
}

// Expand is the targets a holder of the subgraphs held reads: each target
// every subgraph claiming it is held, sorted by kind and id. A target two
// subgraphs share is withheld from a holder of only one, since the engine
// shows a writer whenever its source is visible: giving it would show the
// other subgraph's writers too.
//
//	var c access.Claims
//	c.Claim(access.TableTarget("stripe", "invoices"), "billing")
//	c.Claim(access.TableTarget("stripe", "customers"), "billing")
//	c.Claim(access.TableTarget("stripe", "customers"), "core")
//	c.Expand(access.Subgraphs("billing")) // stripe's invoices alone
func (c Claims) Expand(held SubgraphSet) []Target {
	// within: by names at least one subgraph, and only held ones.
	within := func(by SubgraphSet) bool {
		for s := range by {
			if !held.Has(s) {
				return false
			}
		}
		return len(by) > 0
	}
	var out []Target
	for t, by := range c.By {
		if within(by) {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, CompareTargets)
	return out
}

// Without is c with no target gone says is gone: what a subgraph reads once
// a connector it reads is deleted. The subgraphs' unresolved counts stay.
//
//	var c access.Claims
//	c.Claim(access.TableTarget("stripe", "invoices"), "billing")
//	c.Claim(access.DocumentSetTarget("set-1"), "billing")
//	c.Without(func(t access.Target) bool { return t.ConnectorID() == "stripe" }) // set-1 alone
func (c Claims) Without(gone func(Target) bool) Claims {
	out := Claims{Unresolved: c.Unresolved}
	for t, by := range c.By {
		if !gone(t) {
			for s := range by {
				out.Claim(t, s)
			}
		}
	}
	return out
}

// StateOf is what a grant of subgraph, which the version declares, gives:
// all its writers read (SubgraphActive), or only some of them, the others'
// sources being gone (SubgraphUnresolved).
func (c Claims) StateOf(subgraph string) SubgraphState {
	if n := c.Unresolved[subgraph]; n > 0 {
		return SubgraphUnresolved{Sources: n}
	}
	return SubgraphActive{}
}

// CompareTargets orders targets by kind, then the ids each kind names.
func CompareTargets(a, b Target) int {
	return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.connectorID, b.connectorID), cmp.Compare(a.table, b.table),
		cmp.Compare(a.setID, b.setID))
}

// SubgraphState is what one subgraph grant gives at its ontology's current
// load: one of SubgraphActive, SubgraphUnresolved, SubgraphNoCurrentLoad,
// SubgraphNotInVersion and SubgraphUnreadable. Only the first two give
// anything; the others fail closed, never giving everything.
type SubgraphState interface{ subgraphState() }

type (
	// SubgraphActive expands as granted.
	SubgraphActive struct{}
	// SubgraphUnresolved applies in part: Sources (at least one) of its
	// writers' sources resolve to nothing, and those writers give nothing.
	SubgraphUnresolved struct{ Sources int }
	// SubgraphNoCurrentLoad is a grant of an ontology with no current load.
	SubgraphNoCurrentLoad struct{}
	// SubgraphNotInVersion is a grant of a subgraph the version of the
	// current load doesn't declare. It applies again once a version that
	// does is current.
	SubgraphNotInVersion struct{}
	// SubgraphUnreadable is a grant of an ontology whose current load's
	// version's subgraphs can't be read.
	SubgraphUnreadable struct{}
)

// Gives reports whether a grant in state gives anything: only an active
// one, or one that applies in part.
//
//	access.Gives(access.SubgraphUnresolved{Sources: 1}) // true
//	access.Gives(access.SubgraphNotInVersion{})        // false
func Gives(state SubgraphState) bool {
	switch state.(type) {
	case SubgraphActive, SubgraphUnresolved:
		return true
	}
	return false
}

func (SubgraphActive) subgraphState()        {}
func (SubgraphUnresolved) subgraphState()    {}
func (SubgraphNoCurrentLoad) subgraphState() {}
func (SubgraphNotInVersion) subgraphState()  {}
func (SubgraphUnreadable) subgraphState()    {}
