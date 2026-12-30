package access_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

var (
	invoices  = access.TableTarget("stripe", "invoices")
	customers = access.TableTarget("stripe", "customers")
	usage     = access.TableTarget("posthog", "events")
	contracts = access.DocumentSetTarget("set-contracts")
)

// acmeClaims is a split version: billing reads invoices alone, customers is
// read by core's and billing's mappings, usage by its own, and core's route
// reads the contracts set.
func acmeClaims() access.Claims {
	var c access.Claims
	c.Claim(invoices, "billing")
	c.Claim(customers, "billing")
	c.Claim(customers, "core")
	c.Claim(contracts, "core")
	c.Claim(usage, "usage")
	return c
}

// A target is given only to a holder of every subgraph that claims it.
func TestClaimsExpand(t *testing.T) {
	c := acmeClaims()
	for _, tc := range []struct {
		name string
		held access.SubgraphSet
		want []access.Target
	}{
		{"nothing held", nil, nil},
		{"billing alone withholds the shared table", access.Subgraphs("billing"), []access.Target{invoices}},
		{"core alone", access.Subgraphs("core"), []access.Target{contracts}},
		{"billing and core read the shared table", access.Subgraphs("core", "billing"), []access.Target{customers, invoices, contracts}},
		{"every subgraph, sorted by kind then id", access.Subgraphs("usage", "core", "billing"), []access.Target{usage, customers, invoices, contracts}},
		{"a name no target names", access.Subgraphs("ops"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, c.Expand(tc.held))
		})
	}
	assert.Nil(t, access.Claims{}.Expand(access.Subgraphs("billing")), "the zero value claims nothing")
	unclaimed := access.Claims{By: map[access.Target]access.SubgraphSet{invoices: {}}}
	assert.Nil(t, unclaimed.Expand(access.Subgraphs("billing")), "a target claimed by no subgraph is in none")
}

// A deleted source keeps its set shared with its subgraph, and gives the set
// to no one: only a live source of it does, whichever is claimed first.
func TestClaimsClaimDeleted(t *testing.T) {
	for name, claim := range map[string]func(c *access.Claims){
		"the deleted one first": func(c *access.Claims) { c.ClaimDeleted(contracts, "core"); c.Claim(contracts, "billing") },
		"the live one first":    func(c *access.Claims) { c.Claim(contracts, "billing"); c.ClaimDeleted(contracts, "core") },
	} {
		var c access.Claims
		claim(&c)
		assert.Nil(t, c.Expand(access.Subgraphs("billing")), "%s: billing alone", name)
		assert.Nil(t, c.Expand(access.Subgraphs("core")), "%s: core alone", name)
		assert.Equal(t, []access.Target{contracts}, c.Expand(access.Subgraphs("core", "billing")), "%s: both", name)
		assert.Equal(t, access.Subgraphs("core", "billing"), c.By[contracts], "%s: shared by both", name)
	}
	var only access.Claims
	only.ClaimDeleted(contracts, "core")
	assert.Nil(t, only.Expand(access.Subgraphs("core")), "a set only a deleted file was read in")
	assert.Equal(t, access.SubgraphUnresolved{Sources: 1}, only.StateOf("core"))
	only.Claim(contracts, "core")
	assert.Equal(t, []access.Target{contracts}, only.Expand(access.Subgraphs("core")), "another file of its own there still gives it")
}

func TestClaimsStateOf(t *testing.T) {
	c := acmeClaims()
	c.Unresolve("billing")
	c.Unresolve("billing")
	assert.Equal(t, access.SubgraphUnresolved{Sources: 2}, c.StateOf("billing"))
	assert.Equal(t, access.SubgraphActive{}, c.StateOf("core"))
	assert.Equal(t, access.SubgraphActive{}, access.Claims{}.StateOf("core"))
}

func TestSubgraphSet(t *testing.T) {
	s := access.Subgraphs("core", "billing", "core")
	assert.True(t, s.Has("core"))
	assert.False(t, s.Has("usage"))
	assert.Equal(t, []string{"billing", "core"}, s.Names())
	assert.Empty(t, access.SubgraphSet(nil).Names())
	assert.False(t, access.SubgraphSet(nil).Has("core"))
}

// A table two subgraphs' writers read goes only to a holder of both.
func ExampleClaims_Expand() {
	var c access.Claims
	c.Claim(access.TableTarget("stripe", "invoices"), "billing")
	c.Claim(access.TableTarget("stripe", "customers"), "billing")
	c.Claim(access.TableTarget("stripe", "customers"), "core")
	for _, t := range c.Expand(access.Subgraphs("billing")) {
		fmt.Println(t.ConnectorID(), t.Table())
	}
	fmt.Println(len(c.Expand(access.Subgraphs("billing", "core"))))
	// Output:
	// stripe invoices
	// 2
}

// A subgraph whose writers' sources are all found is active; one with a
// source gone applies in part.
func ExampleClaims_StateOf() {
	var c access.Claims
	c.Claim(access.TableTarget("stripe", "invoices"), "billing")
	c.Unresolve("core")
	fmt.Println(c.StateOf("billing"), c.StateOf("core"))
	// Output: {} {1}
}

// Core's table file of the set billing's route reads is deleted: the load
// still holds its rows, so billing alone reads no more than before.
func ExampleClaims_ClaimDeleted() {
	var c access.Claims
	c.Claim(access.DocumentSetTarget("general"), "billing")
	c.ClaimDeleted(access.DocumentSetTarget("general"), "core")
	fmt.Println(len(c.Expand(access.Subgraphs("billing"))), len(c.Expand(access.Subgraphs("billing", "core"))))
	fmt.Println(c.StateOf("billing"), c.StateOf("core"))
	// Output:
	// 0 1
	// {} {1}
}

// Only an active grant, or one that applies in part, gives anything.
func ExampleGives() {
	for _, st := range []access.SubgraphState{access.SubgraphActive{}, access.SubgraphUnresolved{Sources: 1}, access.SubgraphNoCurrentLoad{},
		access.SubgraphNotInVersion{}, access.SubgraphUnreadable{}} {
		fmt.Println(access.Gives(st))
	}
	// Output:
	// true
	// true
	// false
	// false
	// false
}

// Targets sort by kind, then by what they name.
func ExampleCompareTargets() {
	targets := []access.Target{access.DocumentSetTarget("set-2"), access.TableTarget("stripe", "invoices"),
		access.TableTarget("stripe", "customers"), access.DocumentSetTarget("set-1")}
	slices.SortFunc(targets, access.CompareTargets)
	for _, t := range targets {
		fmt.Println(t.Kind(), t.Table()+t.DocumentSetID())
	}
	// Output:
	// table customers
	// table invoices
	// document_set set-1
	// document_set set-2
}
