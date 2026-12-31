package foundrygraphworker

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// reloadJob reloads subgraph core of load-0, the current load, from the
// snapshots it pinned as it was queued: firstPin.
func reloadJob(t *testing.T, from *string) *model.FoundryGraphJob {
	t.Helper()
	reload, err := model.NewFoundryReload([]string{"core"}, from)
	if err != nil {
		t.Fatal(err)
	}
	job := loadJob()
	job.ID, job.LoadID, job.Kind, job.Origin = "job-5", "load-0", model.FoundryGraphJobReload, model.FoundryLoadByUser
	job.Reload, job.Sources = &reload, []model.FoundryLoadSource{firstPin}
	return job
}

// ingestSays ends every Ingest with result, writing nothing.
func ingestSays(result string) func(string, agentv1.Agent_IngestServer) error {
	return func(_ string, stream agentv1.Agent_IngestServer) error { return ingestEvents(stream, nil, result) }
}

// folding is the engine's Extract for a load whose marker records marker:
// a fold from it moves the marker to the request's version, which it
// returns through marker; one from another says where the marker is; every
// other Extract is extractAll's.
func folding(t *testing.T, marker *string, outcome string) func(string, agentv1.Agent_ExtractServer) error {
	return func(raw string, stream agentv1.Agent_ExtractServer) error {
		req := decodeExtract(t, raw)
		if req.Fold == nil {
			return extractAll(raw, stream)
		}
		said := outcome
		switch {
		case string(req.Fold.FromVersion) != *marker:
			said = fmt.Sprintf(`{"kind":"marker_elsewhere","version":%q}`, *marker)
		case outcome == `{"kind":"moved","links_added":[]}`:
			*marker = string(req.OntologyVersion)
		}
		return extractEvents(stream, []string{foldEvent(said), `{"event":"extract_finished"}`}, `{"status":"done","totals":`+totals+`}`)
	}
}

const foldedMoved = `{"kind":"moved","links_added":[]}`

// sentIngest is what an Ingest request names: its sources as sent, since
// a Source is written, never read.
type sentIngest struct {
	Reload          json.RawMessage   `json:"reload"`
	Load            string            `json:"load"`
	OntologyVersion model.LoadLabel   `json:"ontology_version"`
	Sources         []json.RawMessage `json:"sources"`
}

func ingestOf(t *testing.T, raw string) sentIngest {
	t.Helper()
	var req sentIngest
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatal(err)
	}
	return req
}

func TestReload(t *testing.T) {
	// A reload diffs the snapshots it pinned into the current load, whatever
	// a sync took since: never the newest.
	t.Run("diffs the pinned snapshots into the current load", func(t *testing.T) {
		h := newHarness(t)
		h.store.pending = nil
		newer := "ws/ws-1/connectors/conn-1/customers/s2.jsonl.gz"
		h.bucket.put(newer, gz(t, `{"id":"cus_2","name":"Globex"}`+"\n"))
		h.store.tables[0].S3Key = newer
		h.agent.ingest = ingestApplied
		done := testutil.ToFloat64(reloads.WithLabelValues("done"))
		outcome := h.run(t, reloadJob(t, nil))
		if outcome.Status != model.FoundryGraphJobSucceeded || !outcome.IngestDone || outcome.GraphUntouched {
			t.Fatalf("outcome = %+v", outcome)
		}
		ingests, extracts := h.agent.calls()
		if len(ingests) != 1 || len(extracts) != 0 {
			t.Fatalf("%d ingests, %d extracts", len(ingests), len(extracts))
		}
		req := ingestOf(t, ingests[0])
		if string(req.Reload) != `"diff"` || req.Load != "load-0" || req.OntologyVersion != "foundry-v3" || len(req.Sources) != 1 {
			t.Fatalf("ingest request = %s", ingests[0])
		}
		if !strings.Contains(ingests[0], firstPin.SyncID) {
			t.Fatalf("ingest request = %s: want the pinned sync", ingests[0])
		}
		if slices.Contains(h.bucket.opened, newer) || !slices.Contains(h.bucket.opened, firstPin.S3Key) {
			t.Fatalf("opened %v: want the pinned snapshot alone", h.bucket.opened)
		}
		if _, repinned := h.store.pins["job-5"]; repinned {
			t.Fatal("a reload pinned again")
		}
		if !slices.Equal(h.store.touched, []string{"job-5"}) {
			t.Fatalf("touched = %v: a reload marks itself before its Ingest", h.store.touched)
		}
		if got := testutil.ToFloat64(reloads.WithLabelValues("done")) - done; got != 1 {
			t.Fatalf("reloads done = %v", got)
		}
	})

	// A table the generation names that the reload didn't pin is not read.
	t.Run("reads no table it didn't pin", func(t *testing.T) {
		h := newHarness(t)
		h.store.pending = nil
		h.store.generation.Input.Tables = append(h.store.generation.Input.Tables, model.OntologyGenerationTable{ConnectorID: "conn-1", Table: "refunds"})
		h.agent.ingest = ingestApplied
		if outcome := h.run(t, reloadJob(t, nil)); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("outcome = %+v", outcome)
		}
		if ingests, _ := h.agent.calls(); len(ingestOf(t, ingests[0]).Sources) != 1 {
			t.Fatalf("ingest request = %s", ingests[0])
		}
	})

	// Its tables in, a reload extracts every document the load waits for, as an apply does.
	t.Run("extracts every document the load waits for", func(t *testing.T) {
		h := newHarness(t)
		h.agent.ingest = ingestApplied
		if outcome := h.run(t, reloadJob(t, nil)); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("outcome = %+v", outcome)
		}
		var sent []string
		for _, r := range h.extractRequests(t) {
			if r.Load != "load-0" || r.OntologyVersion != "foundry-v3" {
				t.Fatalf("Extract %s of %s as %s", r.RequestID, r.Load, r.OntologyVersion)
			}
			sent = append(sent, docIDs(r)...)
		}
		slices.Sort(sent)
		if !slices.Equal(sent, []string{"doc-a", "doc-b", "doc-c", "doc-d"}) {
			t.Fatalf("documents sent = %v", sent)
		}
	})

	// Only a full load applies People enrichment, which the API refuses to
	// reload: a version that enriches fails before anything is sent.
	t.Run("never reloads a version that enriches people", func(t *testing.T) {
		h := newHarness(t)
		enrichingVersion(t, h)
		outcome := h.run(t, reloadJob(t, nil))
		if outcome.Status != model.FoundryGraphJobFailed || outcome.RetryAt != nil || !outcome.GraphUntouched ||
			!strings.Contains(outcome.Error, "enriches people") {
			t.Fatalf("outcome = %+v", outcome)
		}
		if ingests, _ := h.agent.calls(); len(ingests) != 0 || len(h.agent.cluesCalls) != 0 || len(h.store.touched) != 0 {
			t.Fatalf("%d ingests, %d clues, touched %v", len(ingests), len(h.agent.cluesCalls), h.store.touched)
		}
	})

	// A snapshot the reload pinned that the sweep took can't be read: the
	// load is as it was, and only a full load reads its tables afresh.
	t.Run("a pinned snapshot that is gone fails untouched, for good", func(t *testing.T) {
		h := newHarness(t)
		h.task.runner.snapshots.Snapshots = missingSnapshots{h.bucket}
		untouched := testutil.ToFloat64(reloads.WithLabelValues("untouched"))
		outcome := h.run(t, reloadJob(t, nil))
		if outcome.Status != model.FoundryGraphJobFailed || outcome.RetryAt != nil || !outcome.GraphUntouched ||
			!strings.Contains(outcome.Error, "the data this load holds of Stripe") || !strings.Contains(outcome.Error, "load it again in full") {
			t.Fatalf("outcome = %+v", outcome)
		}
		if ingests, _ := h.agent.calls(); len(ingests) != 0 || len(h.store.touched) != 0 {
			t.Fatalf("%d ingests, touched %v", len(ingests), h.store.touched)
		}
		if got := testutil.ToFloat64(reloads.WithLabelValues("untouched")) - untouched; got != 1 {
			t.Fatalf("reloads untouched = %v", got)
		}
	})

	// The engine's refusals before it writes leave the load as it was: no
	// full load follows, and none of them is tried again.
	for result, want := range map[string]string{
		`{"status":"diff_unsupported","reason":"load_predates_diff","streams":["customers"]}`: "can't be reloaded in place: load_predates_diff",
		`{"status":"position_mismatch","streams":[]}`:                                         "can't be reloaded in place",
		`{"status":"invalid_mappings","errors":["customers: no column email"]}`:               "no column email",
		`{"status":"sources_changed","streams":[]}`:                                           "synced again",
		`{"status":"load_unknown"}`:                                                           "being deleted",
		`{"status":"load_mismatch","stored_version":"foundry-v2"}`:                            "another version (foundry-v2)",
	} {
		t.Run("a first attempt the engine refuses before it writes is untouched: "+want, func(t *testing.T) {
			h := newHarness(t)
			h.agent.ingest = ingestSays(result)
			untouched := testutil.ToFloat64(reloads.WithLabelValues("untouched"))
			outcome := h.run(t, reloadJob(t, nil))
			if outcome.Status != model.FoundryGraphJobFailed || outcome.RetryAt != nil || !outcome.GraphUntouched ||
				!strings.Contains(outcome.Error, want) {
				t.Fatalf("outcome = %+v", outcome)
			}
			if _, extracts := h.agent.calls(); len(extracts) != 0 {
				t.Fatal("a reload that wrote no tables extracted documents")
			}
			if got := testutil.ToFloat64(reloads.WithLabelValues("untouched")) - untouched; got != 1 {
				t.Fatalf("reloads untouched = %v", got)
			}
		})
	}

	// An earlier attempt whose write is in doubt may have written part of
	// the load: the refusal that ends a later one can't vouch for it, so a
	// full load follows.
	t.Run("a refusal after a write in doubt is touched, and a full load follows", func(t *testing.T) {
		h := newHarness(t)
		h.agent.ingest = ingestSays(`{"status":"outcome_unknown","mapping":"m","pass":"create","chunk":0,"error":"t"}`)
		job := reloadJob(t, nil)
		if outcome := h.run(t, job); outcome.RetryAt == nil || outcome.GraphUntouched {
			t.Fatalf("first attempt = %+v, want a retry", outcome)
		}
		// As the store hands the job back: marked touched, a second attempt.
		touchedAt := time.Date(2026, 10, 18, 11, 59, 0, 0, time.UTC)
		job.Attempts, job.GraphTouchedAt = 2, &touchedAt
		h.agent.ingest = ingestSays(`{"status":"diff_unsupported","reason":"load_predates_diff","streams":["customers"]}`)
		touched := testutil.ToFloat64(reloads.WithLabelValues("touched"))
		outcome := h.run(t, job)
		if outcome.Status != model.FoundryGraphJobFailed || outcome.RetryAt != nil || outcome.GraphUntouched ||
			outcome.Next.RefreshID == "" || outcome.Error != reloadStopped(3) {
			t.Fatalf("outcome = %+v", outcome)
		}
		if got := testutil.ToFloat64(reloads.WithLabelValues("touched")) - touched; got != 1 {
			t.Fatalf("reloads touched = %v", got)
		}
	})

	// Every attempt's write in doubt: the job gives up touched.
	t.Run("a write in doubt on every attempt is touched", func(t *testing.T) {
		h := newHarness(t)
		h.agent.ingest = ingestSays(`{"status":"outcome_unknown","mapping":"m","pass":"create","chunk":0,"error":"t"}`)
		job := reloadJob(t, nil)
		var outcome model.FoundryGraphJobOutcome
		for attempt := 1; attempt <= h.task.cfg.MaxAttempts; attempt++ {
			job.Attempts = attempt
			if outcome = h.run(t, job); attempt < h.task.cfg.MaxAttempts && outcome.RetryAt == nil {
				t.Fatalf("attempt %d = %+v, want a retry", attempt, outcome)
			}
			touchedAt := time.Date(2026, 10, 18, 11, 59, 0, 0, time.UTC)
			job.GraphTouchedAt = &touchedAt
		}
		if outcome.Status != model.FoundryGraphJobFailed || outcome.RetryAt != nil || outcome.GraphUntouched || outcome.Error != reloadStopped(3) {
			t.Fatalf("outcome = %+v", outcome)
		}
		if len(h.store.touched) != h.task.cfg.MaxAttempts {
			t.Fatalf("touched = %v", h.store.touched)
		}
	})

	// A job claimed past its attempts runs nothing: touched or not as claimed.
	t.Run("a reload claimed past its attempts ends as it was claimed", func(t *testing.T) {
		for _, touched := range []bool{false, true} {
			h := newHarness(t)
			job := reloadJob(t, nil)
			job.Attempts = h.task.cfg.MaxAttempts + 1
			if touched {
				at := time.Date(2026, 10, 18, 11, 59, 0, 0, time.UTC)
				job.GraphTouchedAt = &at
			}
			outcome := h.run(t, job)
			if outcome.Status != model.FoundryGraphJobFailed || outcome.GraphUntouched == touched {
				t.Fatalf("touched %v: outcome = %+v", touched, outcome)
			}
			if touched && outcome.Error != reloadStopped(0) {
				t.Fatalf("touched: error = %q", outcome.Error)
			}
		}
	})

	// The touch is recorded before the Ingest goes: when it can't be, no Ingest does.
	t.Run("sends no Ingest it couldn't mark", func(t *testing.T) {
		h := newHarness(t)
		h.store.touchErr = errors.New("database away")
		outcome := h.run(t, reloadJob(t, nil))
		if outcome.RetryAt == nil || !strings.Contains(outcome.Error, "record the reload's start") {
			t.Fatalf("outcome = %+v", outcome)
		}
		if ingests, _ := h.agent.calls(); len(ingests) != 0 {
			t.Fatalf("%d ingests", len(ingests))
		}
	})
}

// A reload of a load set-current moved in place first folds the load's
// marker to the version it is read at, so what it writes is that version's.
func TestReloadFoldsTheMarker(t *testing.T) {
	t.Run("folds first, drops the load's move, then writes at its version", func(t *testing.T) {
		h := newHarness(t)
		movedInPlace(h)
		h.store.pending = nil
		marker := "foundry-v2"
		h.agent.extract = folding(t, &marker, foldedMoved)
		h.agent.ingest = func(raw string, stream agentv1.Agent_IngestServer) error {
			if marker != "foundry-v3" {
				t.Errorf("the Ingest went before the fold")
			}
			return ingestApplied(raw, stream)
		}
		if outcome := h.run(t, reloadJob(t, nil)); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("outcome = %+v", outcome)
		}
		requests := h.extractRequests(t)
		if len(requests) != 1 {
			t.Fatalf("%d Extracts", len(requests))
		}
		fold := requests[0]
		if fold.Fold == nil || fold.Fold.FromVersion != "foundry-v2" || fold.OntologyVersion != "foundry-v3" || len(fold.Documents) != 0 ||
			fold.Limits.MaxUSD != 0 || len(fold.Decisions) != 0 || fold.RequestID != "job-5:fold" {
			t.Fatalf("fold = %+v", fold)
		}
		if !slices.Equal(h.store.dropped, []string{"load-0"}) {
			t.Fatalf("dropped = %v", h.store.dropped)
		}
		if ingests, _ := h.agent.calls(); len(ingests) != 1 || ingestOf(t, ingests[0]).OntologyVersion != "foundry-v3" {
			t.Fatalf("ingests = %v: want one at foundry-v3", ingests)
		}
	})

	// A fold the engine finds not additive leaves the marker where it is:
	// logged, the row kept, the reload goes on at the label the marker holds.
	t.Run("one not additive keeps the move and goes on", func(t *testing.T) {
		h := newHarness(t)
		movedInPlace(h)
		h.store.pending = nil
		marker := "foundry-v2"
		h.agent.extract = folding(t, &marker, `{"kind":"not_additive","why":[{"kind":"type_removed","item":"Lead"}]}`)
		h.agent.ingest = ingestApplied
		if outcome := h.run(t, reloadJob(t, nil)); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("outcome = %+v", outcome)
		}
		if len(h.store.dropped) != 0 {
			t.Fatalf("dropped = %v", h.store.dropped)
		}
		if ingests, _ := h.agent.calls(); len(ingests) != 1 || ingestOf(t, ingests[0]).OntologyVersion != "foundry-v2" {
			t.Fatalf("ingests = %v: want one at the marker's foundry-v2", ingests)
		}
	})

	// A remap would start from a marker the store doesn't record: it fails,
	// the load as it was.
	t.Run("a remap whose fold is not additive fails untouched", func(t *testing.T) {
		h := newHarness(t)
		movedInPlace(h)
		marker := "foundry-v2"
		h.agent.extract = folding(t, &marker, `{"kind":"not_additive","why":[]}`)
		from := "ver-2"
		outcome := h.run(t, reloadJob(t, &from))
		if outcome.Status != model.FoundryGraphJobFailed || outcome.RetryAt != nil || !outcome.GraphUntouched ||
			outcome.Error != reloadNotFolded(3, 3) {
			t.Fatalf("outcome = %+v", outcome)
		}
		if ingests, _ := h.agent.calls(); len(ingests) != 0 || len(h.store.touched) != 0 {
			t.Fatalf("%d ingests, touched %v", len(ingests), h.store.touched)
		}
	})

	// A crash after the engine moved the marker, before its row went: the
	// next attempt's fold finds the marker at the load's version already,
	// which the store puts right, and the reload goes on there.
	t.Run("a fold whose drop was lost is put right on the next attempt", func(t *testing.T) {
		h := newHarness(t)
		movedInPlace(h)
		h.store.pending = nil
		marker := "foundry-v2"
		h.agent.extract = folding(t, &marker, foldedMoved)
		h.agent.ingest = ingestApplied
		h.store.dropErr = errors.New("connection reset")
		job := reloadJob(t, nil)
		outcome := h.run(t, job)
		if outcome.RetryAt == nil || outcome.GraphUntouched || len(h.store.touched) != 0 || h.store.loads["load-0"].MarkerVersion != 2 {
			t.Fatalf("first attempt = %+v, touched %v", outcome, h.store.touched)
		}
		if marker != "foundry-v3" {
			t.Fatalf("marker = %s", marker)
		}
		h.store.dropErr = nil
		h.store.reconciles = map[string]bool{"foundry-v3": true}
		job.Attempts = 2
		if outcome = h.run(t, job); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("second attempt = %+v", outcome)
		}
		if h.store.loads["load-0"].MarkerVersion != 3 || len(h.store.dropped) != 0 {
			t.Fatalf("load = %+v, dropped %v", h.store.loads["load-0"], h.store.dropped)
		}
		if ingests, _ := h.agent.calls(); len(ingests) != 1 || ingestOf(t, ingests[0]).OntologyVersion != "foundry-v3" {
			t.Fatalf("ingests = %v: want one at foundry-v3", ingests)
		}
	})

	// A marker at neither version: put right from a move Foundry recorded
	// and tried again, else a load the person reloads in full.
	t.Run("a marker elsewhere fails for good when nothing recorded it", func(t *testing.T) {
		h := newHarness(t)
		movedInPlace(h)
		marker := "foundry-v9"
		h.agent.extract = folding(t, &marker, foldedMoved)
		outcome := h.run(t, reloadJob(t, nil))
		if outcome.Status != model.FoundryGraphJobFailed || !outcome.GraphUntouched || !strings.Contains(outcome.Error, "foundry-v9") {
			t.Fatalf("outcome = %+v", outcome)
		}
	})

	// A load whose marker is its version's sends no fold.
	t.Run("a load at its version sends none", func(t *testing.T) {
		h := newHarness(t)
		h.store.pending = nil
		h.agent.ingest = ingestApplied
		if outcome := h.run(t, reloadJob(t, nil)); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("outcome = %+v", outcome)
		}
		if _, extracts := h.agent.calls(); len(extracts) != 0 {
			t.Fatalf("%d Extracts", len(extracts))
		}
	})
}

// reloadOntology declares billing (Invoice), core (Customer) and usage
// (Event): billing and core both read the customers table.
const reloadOntology = `
[subgraphs.core]
description = "Customers."
[subgraphs.billing]
description = "Invoices."
[subgraphs.usage]
description = "Usage."
[types.Customer]
subgraph = "core"
description = "A customer."
props = { name = "string" }
[types.Invoice]
subgraph = "billing"
description = "A bill."
props = { total = "float", customer_name = "string" }
[types.Event]
subgraph = "usage"
description = "A use."
props = { kind = "string" }
`

var (
	srcCustomers = engine.TableSourceID("conn-1", "customers")
	srcInvoices  = engine.TableSourceID("conn-1", "invoices")
	srcEvents    = engine.TableSourceID("conn-1", "events")
)

var reloadMappings = fmt.Sprintf(`
[mappings.customers]
source = %q
[mappings.customers.bind.customer]
type = "Customer"
props = { name = "name" }
missing = "create"
[mappings.billed]
source = %q
[mappings.billed.bind.invoice]
type = "Invoice"
props = { customer_name = "name" }
missing = "create"
[mappings.invoices]
source = %q
[mappings.invoices.bind.invoice]
type = "Invoice"
props = { total = "total" }
missing = "create"
[mappings.events]
source = %q
[mappings.events.bind.event]
type = "Event"
props = { kind = "kind" }
missing = "create"
`, srcCustomers, srcCustomers, srcInvoices, srcEvents)

func changedStream(source, mapping string, changed uint64) engine.AppliedStream {
	return engine.AppliedStream{Stream: source + "\x1f" + mapping, Changed: changed}
}

// A reload's rows sit inside its subgraphs, in their cascade (a mapping of
// another subgraph that reads a table it read afresh, or looks up into a
// source that changed), or elsewhere, which it should never change.
func TestReloadRowsWhere(t *testing.T) {
	members, err := engine.ReadSubgraphMembers(engine.Definition{OntologyTOML: reloadOntology, MappingsTOML: reloadMappings})
	if err != nil || members == nil {
		t.Fatalf("members = %v, %v", members, err)
	}
	mapped, err := engine.MappedTables(reloadMappings)
	if err != nil {
		t.Fatal(err)
	}
	billing, err := model.NewFoundryReload([]string{"billing"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("sorts each changed stream by its mapping", func(t *testing.T) {
		rows, other := reloadRowsWhere(billing, members, mapped, []engine.AppliedStream{
			changedStream(srcInvoices, "invoices", 3),   // billing's
			changedStream(srcCustomers, "billed", 2),    // billing's
			changedStream(srcCustomers, "customers", 5), // core's, of a table billing read afresh
			changedStream(srcEvents, "events", 7),       // usage's, which nothing explains
			changedStream(srcEvents, "events", 0),       // unchanged: nothing to count
		})
		if want := map[string]uint64{reloadInside: 5, reloadCascade: 5, reloadOther: 7}; !maps.Equal(rows, want) {
			t.Fatalf("rows = %v, want %v", rows, want)
		}
		if !slices.Equal(other, []string{srcEvents + "\x1fevents"}) {
			t.Fatalf("other = %q", other)
		}
	})
	t.Run("a lookup into a source that changed is the cascade", func(t *testing.T) {
		looked := maps.Clone(mapped)
		looked[srcEvents] = &engine.MappedTable{LooksUp: []string{srcInvoices}}
		rows, other := reloadRowsWhere(billing, members, looked, []engine.AppliedStream{changedStream(srcEvents, "events", 4)})
		if !maps.Equal(rows, map[string]uint64{reloadCascade: 4}) || len(other) != 0 {
			t.Fatalf("rows = %v, other %q", rows, other)
		}
	})
	t.Run("a stream it can't place goes by its source", func(t *testing.T) {
		rows, other := reloadRowsWhere(billing, members, mapped, []engine.AppliedStream{
			{Stream: srcInvoices, Removed: 1}, {Stream: "src_gone\x1fghost", Added: 2},
		})
		if !maps.Equal(rows, map[string]uint64{reloadCascade: 1, reloadOther: 2}) || !slices.Equal(other, []string{"src_gone\x1fghost"}) {
			t.Fatalf("rows = %v, other %q", rows, other)
		}
	})
}

// A reload counts what its Ingest changed by where it sits.
func TestReloadCountsItsRows(t *testing.T) {
	h := newHarness(t)
	h.store.pending = nil
	def, _ := json.Marshal(engine.Definition{
		Format: "agent_bundle", Status: engine.StatusDone, OntologyTOML: reloadOntology, MappingsTOML: reloadMappings,
		Draft: json.RawMessage(`{}`), Questions: json.RawMessage(`[]`),
	})
	h.store.version.Definition = def
	h.agent.ingest = func(_ string, stream agentv1.Agent_IngestServer) error {
		return ingestEvents(stream, nil, fmt.Sprintf(`{"status":"done","report":{"mappings":[]},"applied":[`+
			`{"stream":"%[1]s\u001fcustomers","snapshot":"s1","change_seq":7,"added":2,"changed":0,"removed":0},`+
			`{"stream":"%[1]s\u001fbilled","snapshot":"s1","change_seq":7,"added":0,"changed":3,"removed":0},`+
			`{"stream":"%[2]s\u001fevents","snapshot":"s1","change_seq":7,"added":0,"changed":0,"removed":1}]}`, srcCustomers, srcEvents))
	}
	before := map[string]float64{}
	for _, where := range []string{reloadInside, reloadCascade, reloadOther} {
		before[where] = testutil.ToFloat64(reloadRows.WithLabelValues(where))
	}
	if outcome := h.run(t, reloadJob(t, nil)); outcome.Status != model.FoundryGraphJobSucceeded {
		t.Fatalf("outcome = %+v", outcome)
	}
	for where, want := range map[string]float64{reloadInside: 2, reloadCascade: 3, reloadOther: 1} {
		if got := testutil.ToFloat64(reloadRows.WithLabelValues(where)) - before[where]; got != want {
			t.Fatalf("%s rows = %v, want %v", where, got, want)
		}
	}
}

// settledIn is how many rows report's ingest result says still wait.
func settledIn(t *testing.T, report json.RawMessage) uint64 {
	t.Helper()
	var r struct {
		Ingest *struct {
			Settled struct {
				Unsettled uint64 `json:"unsettled"`
			} `json:"settled"`
		} `json:"ingest"`
	}
	if err := json.Unmarshal(report, &r); err != nil || r.Ingest == nil {
		t.Fatalf("report = %s: no ingest result (%v)", report, err)
	}
	return r.Ingest.Settled.Unsettled
}

// Each attempt's report replaces the last, and one past maxReportBytes is
// cut: what a reload's Ingest settled stays in either, as the subgraph rows
// read it.
func TestReloadReportKeepsWhatItSettled(t *testing.T) {
	t.Run("an attempt resumed past Ingest carries it", func(t *testing.T) {
		h := newHarness(t)
		h.agent.ingest = ingestApplied
		job := reloadJob(t, nil)
		job.Phase = model.FoundryGraphJobDocuments
		job.Report = json.RawMessage(`{"ingest":{"status":"done","settled":{"unsettled":3}}}`)
		outcome := h.run(t, job)
		if outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("outcome = %+v", outcome)
		}
		if ingests, _ := h.agent.calls(); len(ingests) != 0 {
			t.Fatalf("%d ingests: the tables were in", len(ingests))
		}
		if got := settledIn(t, outcome.Report); got != 3 {
			t.Fatalf("unsettled = %d in %s", got, outcome.Report)
		}
	})
	t.Run("a report cut to its statuses keeps the rows it left out", func(t *testing.T) {
		mapping := func(name, example string) string {
			errors := strings.TrimSuffix(strings.Repeat(strconv.Quote(example)+",", 20), ",")
			return `{"mapping":"` + name + `","create":{"loaded":2,"row_errors":{"count":120,"examples":[` + errors + `]}},"resolve":{"row_errors":{"count":0,"examples":[]}}}`
		}
		for name, mappings := range map[string]int{"with why": 40, "their counts alone": 800} {
			t.Run(name, func(t *testing.T) {
				var all []string
				for i := range mappings {
					all = append(all, mapping(fmt.Sprintf("m%d", i), strings.Repeat("x", 400)))
				}
				a := &attempt{results: map[string]json.RawMessage{
					"ingest":  json.RawMessage(`{"status":"done","report":{"mappings":[` + strings.Join(all, ",") + `]}}`),
					"extract": json.RawMessage(`{"status":"done"}`),
				}}
				report := a.report()
				if len(report) > maxReportBytes {
					t.Fatalf("report of %d bytes", len(report))
				}
				left := engine.LoadRowsLeftOut(report)
				if left == nil || left.Count != uint64(mappings)*120 || len(left.Mappings) != mappings {
					t.Fatalf("left out = %+v", left)
				}
				if why := len(left.Mappings[0].Examples) > 0; why != (name == "with why") {
					t.Fatalf("examples = %q", left.Mappings[0].Examples)
				}
			})
		}
	})
	t.Run("a report cut to its statuses keeps it", func(t *testing.T) {
		a := &attempt{results: map[string]json.RawMessage{
			"ingest":  json.RawMessage(`{"status":"done","settled":{"unsettled":4,"rounds":2},"applied":[]}`),
			"extract": json.RawMessage(`{"status":"done","big":"` + strings.Repeat("x", maxReportBytes) + `"}`),
		}}
		report := a.report()
		if len(report) > maxReportBytes {
			t.Fatalf("report of %d bytes", len(report))
		}
		var cut map[string]json.RawMessage
		if err := json.Unmarshal(report, &cut); err != nil {
			t.Fatal(err)
		}
		if string(cut["extract"]) != `{"status":"done"}` || settledIn(t, report) != 4 {
			t.Fatalf("report = %s", report)
		}
	})
}
