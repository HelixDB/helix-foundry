package foundryfindingsworker

import (
	"encoding/json"
	"fmt"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/findings"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A window's dates move every run, so what says "the same measure" is its read without them: the shape a re-check
// finds a stored finding's evidence by.
func Example_shapeOf() {
	lastMonth := shapeOf(json.RawMessage(`{"query":{"start":{"type":"Invoice","where":[{"prop":"issued_on","op":">=","value":"2026-09-27"}]}}}`))
	thisMonth := shapeOf(json.RawMessage(`{"query":{"start":{"type":"Invoice","where":[{"prop":"issued_on","op":">=","value":"2026-10-27"}]}}}`))
	fmt.Println(lastMonth == thisMonth)
	fmt.Println(lastMonth)
	// Output:
	// true
	// {"query":{"start":{"type":"Invoice","where":[{"op":"\u003e=","prop":"issued_on","value":"D"}]}}}
}

// What foundry-read says when a call fails is what the run does about it: a paused database ends the run, a refusal
// leaves the batch for later, a result too large is read again smaller, a load that is gone ends the run stale.
func Example_classify() {
	for _, err := range []error{
		status.Error(codes.FailedPrecondition, "the database is paused"),
		status.Error(codes.ResourceExhausted, "the pod already runs 2 background reads; try again when one ends"),
		status.Error(codes.ResourceExhausted, "the reads' result is 5 MiB, past the 3 MiB a read returns"),
		status.Error(codes.NotFound, "no such database"),
	} {
		if e := classify(err); e == ErrStale {
			fmt.Println("stale")
		} else {
			fmt.Println(e.(*ReadError).Why)
		}
	}
	// Output:
	// paused
	// contended
	// budget
	// stale
}

// A workspace's month is the first of the month in UTC, whatever the hour.
func Example_monthOf() {
	fmt.Println(monthOf(time.Date(2026, 10, 31, 23, 59, 0, 0, time.FixedZone("x", -8*3600))).Format(time.DateOnly))
	// Output: 2026-11-01
}

// The variants a goal holds, pending or dismissed, are never proposed again.
func Example_storedVariants() {
	var v storedVariants
	_ = json.Unmarshal([]byte(`[{"fingerprint":"a1","state":{"k":"pending"}},{"fingerprint":"b2","state":{"k":"dismissed"}}]`), &v)
	known := v.fingerprints()
	fmt.Println(known["a1"], known["b2"], known["c3"])
	// Output: true true false
}

// A skipped measure is counted by its code; only the first fifty are named.
func Example_coverage() {
	var c coverage
	c.skip(findings.Planned{Key: "flags|late|Invoice", Family: model.FamilyFlags}, model.SkipTooBroad{Count: 412118})
	c.skip(findings.Planned{Key: "count|Invoice"}, model.SkipUnchanged{})
	fmt.Println(c.SkipCounts["too_broad"], c.SkipCounts["unchanged"], len(c.Skips))
	fmt.Println(string(jsonOf(c.Skips[0])))
	// Output:
	// 1 1 1
	// {"key":"flags|late|Invoice","family":"flags","code":"too_broad","count":412118}
}

// A table taken from a load changes the types it fills, so a change signal of them is held back; the other types are
// unaffected.
func ExampleChangedTypes() {
	orders := access.TableRef{ConnectorID: "crm", Table: "orders"}
	payments := access.TableRef{ConnectorID: "crm", Table: "payments"}
	fills := map[string][]string{
		"Order":   {ontologyagent.TableSourceID("crm", "orders")},
		"Payment": {ontologyagent.TableSourceID("crm", "payments")},
	}
	cur := SourcesOf(access.Inputs{Tables: []access.TableRef{orders}})
	base := SourcesOf(access.Inputs{Tables: []access.TableRef{orders, payments}})
	fmt.Println(ChangedTypes(fills, cur, base))
	// Output: map[Payment:true]
}

// A table that has not finished its first sync leaves its types unfinished.
func ExampleUnfinishedTypes() {
	orders := access.TableRef{ConnectorID: "crm", Table: "orders"}
	fills := map[string][]string{"Order": {ontologyagent.TableSourceID("crm", "orders")}}
	cur := SourcesOf(access.Inputs{Tables: []access.TableRef{orders}})
	fmt.Println(UnfinishedTypes(fills, cur, map[string]bool{}))
	// Output: map[Order:true]
}
