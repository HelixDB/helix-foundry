package foundryfindingsworker

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

var (
	ordersRef  = access.TableRef{ConnectorID: "c1", Table: "orders"}
	paymentRef = access.TableRef{ConnectorID: "c1", Table: "payments"}
	ordersID   = ontologyagent.TableSourceID("c1", "orders")
	paymentsID = ontologyagent.TableSourceID("c1", "payments")
)

func TestChangedTypes(t *testing.T) {
	fills := map[string][]string{"Order": {ordersID}, "Payment": {paymentsID}, "Note": {"documents"}}
	in := func(tables ...access.TableRef) access.Inputs { return access.Inputs{Tables: tables} }
	changedTypes := func(fills map[string][]string, cur, base access.Inputs) map[string]bool {
		return ChangedTypes(fills, SourcesOf(cur), SourcesOf(base))
	}
	t.Run("the same inputs change nothing", func(t *testing.T) {
		assert.Empty(t, changedTypes(fills, in(ordersRef, paymentRef), in(paymentRef, ordersRef)))
	})
	t.Run("a table added or taken changes the types it fills", func(t *testing.T) {
		assert.Equal(t, map[string]bool{"Payment": true}, changedTypes(fills, in(ordersRef, paymentRef), in(ordersRef)))
		assert.Equal(t, map[string]bool{"Order": true}, changedTypes(fills, in(paymentRef), in(ordersRef, paymentRef)))
	})
	t.Run("document sets are compared as a whole, for the types they fill", func(t *testing.T) {
		tables := []access.TableRef{ordersRef, paymentRef}
		cur := access.Inputs{Tables: tables, Sets: []access.SetRef{{SetID: "s1"}, {SetID: "s2"}}}
		same := access.Inputs{Tables: tables, Sets: []access.SetRef{{SetID: "s2"}, {SetID: "s1"}}}
		assert.Empty(t, changedTypes(fills, cur, same))
		got := changedTypes(fills, cur, access.Inputs{Tables: tables, Sets: []access.SetRef{{SetID: "s1"}}})
		assert.Equal(t, map[string]bool{"Note": true}, got, "only the type a document set fills")
	})
	t.Run("enrichment applied or not changes every type", func(t *testing.T) {
		got := changedTypes(fills, access.Inputs{Enrichment: true}, access.Inputs{})
		assert.Equal(t, map[string]bool{"Order": true, "Payment": true, "Note": true}, got)
	})
	t.Run("inputs that cannot be told", func(t *testing.T) {
		assert.Empty(t, changedTypes(fills, access.Inputs{Unknown: true}, access.Inputs{Unknown: true}), "on both sides: nothing to compare")
		assert.Len(t, changedTypes(fills, access.Inputs{Unknown: true}, in(ordersRef)), 3, "on one side: anything may have moved")
	})
}

func TestUnfinishedTypes(t *testing.T) {
	fills := map[string][]string{"Order": {ordersID}, "Payment": {paymentsID}}
	cur := access.Inputs{Tables: []access.TableRef{ordersRef, paymentRef}}
	assert.Empty(t, UnfinishedTypes(fills, SourcesOf(cur), map[string]bool{ordersID: true, paymentsID: true}))
	assert.Equal(t, map[string]bool{"Payment": true}, UnfinishedTypes(fills, SourcesOf(cur), map[string]bool{ordersID: true}), "a table never synced")
}

// The guard through a run: a load whose inputs differ from the baseline's, or a table that never synced, makes
// no change signal on the types they fill.
func TestSourceGuardHoldsBackChangesOfTypesWhoseSourcesMoved(t *testing.T) {
	const oldLoad = "01OLDLOAD00000000000000AAA"
	run := func(t *testing.T, cur, base access.Inputs, synced bool, baseGone ...bool) (*fixture, string) {
		fx := newFixture(t)
		fx.source = ordersID
		fx.measure(planEntry{key: "count|Invoice", family: "volume", types: []string{"Invoice"}, query: countQuery("Invoice", "count"), answer: countAnswer(560)})
		fx.storedMeasure("count|Invoice", countAnswer(400), findings.LoadState{LoadID: oldLoad, Rev: 3}, testNow.AddDate(0, 0, -7))
		fx.db.inputs = map[string]model.FoundryLoadInputs{loadID: {LoadID: loadID, Inputs: cur}, oldLoad: {LoadID: oldLoad, Inputs: base}}
		if len(baseGone) > 0 {
			delete(fx.db.inputs, oldLoad)
		}
		if synced {
			fx.db.sources = []model.FoundryLoadSource{{ConnectorID: "c1", Table: "orders", SyncedAt: testNow}}
		}
		end := fx.run(model.FoundryFindingsFull)
		return fx, string(end.Coverage)
	}
	orders := access.Inputs{Tables: []access.TableRef{ordersRef}}
	both := access.Inputs{Tables: []access.TableRef{ordersRef, paymentRef}}
	t.Run("the same sources: a change is a change", func(t *testing.T) {
		fx, _ := run(t, orders, orders, true)
		assert.NotEmpty(t, fx.db.written())
	})
	t.Run("a source the type is filled by was added", func(t *testing.T) {
		fx, cov := run(t, orders, access.Inputs{}, true)
		assert.Empty(t, fx.db.written())
		assert.Contains(t, cov, "the source of a type it reads changed")
	})
	t.Run("a source the type is not filled by was added", func(t *testing.T) {
		fx, _ := run(t, both, orders, true)
		assert.NotEmpty(t, fx.db.written(), "the type's own sources are the same")
	})
	t.Run("a source that has not synced yet", func(t *testing.T) {
		fx, cov := run(t, orders, orders, false)
		assert.Empty(t, fx.db.written())
		assert.Contains(t, cov, "the source of a type it reads changed")
	})
	t.Run("the baseline's load is gone: nothing to compare with", func(t *testing.T) {
		fx, _ := run(t, orders, access.Inputs{}, true, true)
		assert.NotEmpty(t, fx.db.written())
	})
}

func TestMappingChanged(t *testing.T) {
	m := func(basis, version string) findings.Measure {
		return findings.Measure{Basis: basis, VersionID: version}
	}
	assert.False(t, MappingChanged(m("a", "v1"), m("a", "v2")), "a version that moved with the same query")
	assert.True(t, MappingChanged(m("a", "v1"), m("b", "v1")), "the query changed under one version")
	assert.True(t, MappingChanged(m("a", "v1"), m("b", "v2")))
	assert.False(t, MappingChanged(m("", "v1"), m("b", "v2")), "a baseline without a basis cannot be compared")
}

// The guard follows the mapping (the basis) and the inputs, not the version: a version that moved over the same
// query and the same sources is a change like any other.
func TestSourceGuardFollowsTheBasisNotTheVersion(t *testing.T) {
	const oldLoad = "01OLDLOAD00000000000000AAA"
	run := func(t *testing.T, version, basis string, base access.Inputs) (*fixture, string) {
		fx := newFixture(t)
		fx.source = ordersID
		fx.measure(planEntry{key: "count|Invoice", family: "volume", types: []string{"Invoice"}, query: countQuery("Invoice", "count"), answer: countAnswer(560)})
		fx.storedMeasure("count|Invoice", countAnswer(400), findings.LoadState{LoadID: oldLoad, Rev: 3}, testNow.AddDate(0, 0, -7))
		pair := fx.db.measures["count|Invoice"]
		pair.Current.VersionID, pair.Current.Basis = version, basis
		fx.db.measures["count|Invoice"] = pair
		orders := access.Inputs{Tables: []access.TableRef{ordersRef}}
		fx.db.inputs = map[string]model.FoundryLoadInputs{loadID: {LoadID: loadID, Inputs: orders}, oldLoad: {LoadID: oldLoad, Inputs: base}}
		fx.db.sources = []model.FoundryLoadSource{{ConnectorID: "c1", Table: "orders", SyncedAt: testNow}}
		end := fx.run(model.FoundryFindingsFull)
		return fx, string(end.Coverage)
	}
	orders := access.Inputs{Tables: []access.TableRef{ordersRef}}
	t.Run("another version, the same basis and inputs: the change is published", func(t *testing.T) {
		fx, _ := run(t, "01OTHERVERSION000000000AAA", "basis-count|Invoice", orders)
		assert.NotEmpty(t, fx.db.written())
	})
	t.Run("another basis: held back", func(t *testing.T) {
		fx, _ := run(t, verID, "basis-before", orders)
		assert.Empty(t, fx.db.written())
	})
	t.Run("another version and basis: held back", func(t *testing.T) {
		fx, _ := run(t, "01OTHERVERSION000000000AAA", "basis-before", orders)
		assert.Empty(t, fx.db.written())
	})
	t.Run("another version and an input that moved: held back", func(t *testing.T) {
		fx, _ := run(t, "01OTHERVERSION000000000AAA", "basis-count|Invoice", access.Inputs{})
		assert.Empty(t, fx.db.written())
	})
}

// A source that fills a type came since the load its keys were measured on: those keys are read first, whatever
// the rotation holds back, so the guard has a measure to apply to in the run that follows the change (P6).
func TestGuardedKeysAreReadFirst(t *testing.T) {
	const oldLoad = "01OLDLOAD00000000000000AAA"
	run := func(t *testing.T, cur, base access.Inputs) *fixture {
		fx := newFixture(t)
		fx.source = ordersID
		// more keys never measured than a run reads, and one measured long ago on the old load
		for i := 0; i < findings.MaxMeasuresPerRun+20; i++ {
			ty := fmt.Sprintf("T%03d", i)
			fx.measure(planEntry{key: "count|" + ty, family: "volume", types: []string{ty}, query: countQuery(ty, "count"), answer: countAnswer(5)})
		}
		fx.measure(planEntry{key: "count|Invoice", family: "volume", types: []string{"Invoice"}, query: countQuery("Invoice", "count"), answer: countAnswer(560)})
		fx.storedMeasure("count|Invoice", countAnswer(400), findings.LoadState{LoadID: oldLoad, Rev: 3}, testNow.AddDate(0, 0, -7))
		fx.db.inputs = map[string]model.FoundryLoadInputs{loadID: {LoadID: loadID, Inputs: cur}, oldLoad: {LoadID: oldLoad, Inputs: base}}
		fx.db.sources = []model.FoundryLoadSource{{ConnectorID: "c1", Table: "orders", SyncedAt: testNow}}
		fx.run(model.FoundryFindingsFull)
		return fx
	}
	read := func(fx *fixture) bool {
		return slices.Contains(fx.read.itemsRead(), compact(`{"query":`+countQuery("Invoice", "count")+`}`))
	}
	orders := access.Inputs{Tables: []access.TableRef{ordersRef}}
	t.Run("a source of its type was added: read in the run", func(t *testing.T) {
		assert.True(t, read(run(t, orders, access.Inputs{})))
	})
	t.Run("nothing changed: the rotation reaches the keys never measured first", func(t *testing.T) {
		assert.False(t, read(run(t, orders, orders)))
	})
}

func TestGuardedKeysOfAnotherBasis(t *testing.T) {
	fx := newFixture(t)
	rc := fx.rcFor()
	rc.plan = findings.Plan{Measures: []findings.Planned{
		{Key: "count|Invoice", Types: []string{"Invoice"}, Basis: "basis-count|Invoice"},
		{Key: "count|Ticket", Types: []string{"Ticket"}, Basis: "basis-count|Ticket"},
	}}
	old := findings.LoadState{LoadID: "01OLDLOAD00000000000000AAA", Rev: 3}
	last := map[string]findings.Measure{
		"count|Invoice": {Key: "count|Invoice", Basis: "an older query", State: old},
		"count|Ticket":  {Key: "count|Ticket", Basis: "basis-count|Ticket", State: old},
		"count|Gone":    {Key: "count|Gone", Basis: "x", State: old},
	}
	got, err := rc.guardedKeys(context.Background(), last)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"count|Invoice": true}, got, "a mapping that moved, not a key the catalogue no longer plans")
}
