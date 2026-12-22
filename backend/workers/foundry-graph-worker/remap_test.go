package foundrygraphworker

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/document"
	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// Routes of the remap fixture's two versions: v2's notes reads the
// contracts set and old the general set; v3, the job's, keeps notes, drops
// old and adds calls, which reads the calls set v2's scope never read.
const (
	remapFromMappings = "[extractions.notes]\ndocuments = [\"set-contracts\"]\n[extractions.old]\ndocuments = [\"set-general\"]\n"
	remapToMappings   = "[extractions.notes]\ndocuments = [\"set-contracts\"]\n[extractions.calls]\ndocuments = [\"set-calls\"]\n"
)

// remapping puts load-0 at v2 (ver-2) with every harness document a member
// of it and none waiting, and makes the job's version, v3, remapMappings's.
func remapping(t *testing.T, h *harness) {
	t.Helper()
	bundle := func(mappings string) json.RawMessage {
		def, err := json.Marshal(ontologyagent.Definition{
			Format: "agent_bundle", Status: ontologyagent.StatusDone, OntologyTOML: "version = \"draft\"\n", MappingsTOML: mappings,
			Draft: json.RawMessage(`{}`), Questions: json.RawMessage(`[]`),
		})
		if err != nil {
			t.Fatal(err)
		}
		return def
	}
	h.store.version.Definition = bundle(remapToMappings)
	h.store.versions = map[string]*model.OntologyVersion{"ver-2": {
		ID: "ver-2", OntologyID: "ont-1", Version: 2, Format: model.OntologyFormatAgentBundle, Definition: bundle(remapFromMappings),
	}}
	h.store.loads["load-0"] = &model.FoundryLoad{ID: "load-0", OntologyID: "ont-1", VersionID: "ver-2", Version: 2, MarkerVersion: 2}
	h.store.members, h.store.pending = h.store.pending, nil
}

// remapJob is a remap of subgraph core of load-0 from v2 into v3.
func remapJob(t *testing.T) *model.FoundryGraphJob {
	t.Helper()
	return reloadJob(t, new("ver-2"))
}

// markerMovedEvent is the engine's word that it moved load-0's marker from
// v2 to v3, or found it there (already), reading routes again.
func markerMovedEvent(already bool, routes ...string) string {
	quoted, _ := json.Marshal(append([]string{}, routes...))
	return fmt.Sprintf(`{"event":"marker_moved","from_version":"foundry-v2","to_version":"foundry-v3","already":%t,`+
		`"reextract_routes":%s,"swept_types":["Customer"]}`, already, quoted)
}

const remapDone = `{"status":"done","report":{"mappings":[]},"applied":[],` +
	`"settled":{"restaged":1,"rounds":1,"facts_deleted":0,"entities_deleted":0,"unsettled":0}}`

// remapIngest is the engine's remap: the marker moves on the first call and
// is found moved on every later one, as move_marker does, each time
// reading routes again, then the run ends with result.
func remapIngest(routes []string, result string) func(string, agentv1.Agent_IngestServer) error {
	moved := false
	return func(_ string, stream agentv1.Agent_IngestServer) error {
		already := moved
		moved = true
		return ingestEvents(stream, []string{
			`{"event":"ingest_started","contract_version":"4.50.0"}`, markerMovedEvent(already, routes...), `{"event":"ingest_finished"}`,
		}, result)
	}
}

// replacing is the engine's Extract: each document it was sent goes, the
// ones remove names taken out first (document_removed) and then read again,
// each read for usd micros.
func replacing(t *testing.T) func(string, agentv1.Agent_ExtractServer) error {
	return func(raw string, stream agentv1.Agent_ExtractServer) error {
		req := decodeExtract(t, raw)
		events := []string{extracted[0]}
		for _, id := range req.Remove {
			events = append(events, `{"event":"document_removed","doc_id":"`+id+`","facts_removed":1,"entities_removed":0}`)
		}
		for _, d := range req.Documents {
			events = append(events, documentEvent(d.DocID, `{"kind":"ingested"}`, usage))
		}
		return extractEvents(stream, append(events, `{"event":"extract_finished"}`), `{"status":"done","totals":`+totals+`}`)
	}
}

// remapEnds are the documents whose read again the store ended, in order.
func (s *memStore) remapEnds() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, e := range s.ended {
		if e.Reason == model.FoundryResendRemap {
			out = append(out, e.DocumentID)
		}
	}
	return out
}

// sentDocuments are every document the Extracts were sent, and those their
// remove named, in order.
func (h *harness) sentDocuments(t *testing.T) (docs, removed []string) {
	t.Helper()
	for _, r := range h.extractRequests(t) {
		docs = append(docs, docIDs(r)...)
		removed = append(removed, r.Remove...)
	}
	return docs, removed
}

func TestRemap(t *testing.T) {
	// The remap names the load by the version it moves to, sends the one it
	// moves from, records the engine's move as it comes, and reads again
	// what the routes the engine names read in either version: removed
	// route old's general set, as replacements.
	t.Run("moves the load and reads again what its routes read", func(t *testing.T) {
		h := newHarness(t)
		remapping(t, h)
		h.agent.ingest = remapIngest([]string{"old"}, remapDone)
		h.agent.extract = replacing(t)
		outcome := h.run(t, remapJob(t))
		if outcome.Status != model.FoundryGraphJobSucceeded || outcome.GraphUntouched {
			t.Fatalf("outcome = %+v", outcome)
		}
		ingests, _ := h.agent.calls()
		if len(ingests) != 1 {
			t.Fatalf("%d ingests", len(ingests))
		}
		req := ingestOf(t, ingests[0])
		var reload struct {
			Remap struct {
				FromVersion      string   `json:"from_version"`
				FromOntologyTOML string   `json:"from_ontology_toml"`
				FromMappingsTOML string   `json:"from_mappings_toml"`
				Subgraphs        []string `json:"subgraphs"`
			} `json:"remap"`
		}
		if err := json.Unmarshal(req.Reload, &reload); err != nil {
			t.Fatalf("reload = %s: %v", req.Reload, err)
		}
		if req.OntologyVersion != "foundry-v3" || reload.Remap.FromVersion != "foundry-v2" || reload.Remap.FromMappingsTOML != remapFromMappings ||
			!slices.Equal(reload.Remap.Subgraphs, []string{"core"}) {
			t.Fatalf("ingest request = %s", ingests[0])
		}
		if strings.Contains(ingests[0], "changes") {
			t.Fatalf("a remap sent change files: %s", ingests[0])
		}
		if len(h.store.remapped) != 1 || h.store.remapped[0].to != "ver-3" || h.store.remapped[0].reread.All() ||
			!slices.Equal(h.store.remapped[0].reread.Sets(), []string{"set-general"}) {
			t.Fatalf("remapped = %+v", h.store.remapped)
		}
		if load := h.store.loads["load-0"]; load.VersionID != "ver-3" || load.MarkerVersion != 3 {
			t.Fatalf("load = %+v", load)
		}
		for _, r := range h.extractRequests(t) {
			if r.OntologyVersion != "foundry-v3" {
				t.Fatalf("Extract %s as %s", r.RequestID, r.OntologyVersion)
			}
		}
		docs, removed := h.sentDocuments(t)
		if !slices.Equal(docs, []string{"doc-c", "doc-d"}) || !slices.Equal(removed, []string{"doc-c", "doc-d"}) {
			t.Fatalf("sent %v, removing %v", docs, removed)
		}
		if ends := h.store.remapEnds(); !slices.Equal(ends, []string{"doc-c", "doc-d"}) || len(h.store.remapOwed) != 0 {
			t.Fatalf("ended %v, still owed %v", ends, h.store.remapOwed)
		}
		if len(h.store.forgotten) != 0 {
			t.Fatalf("forgot %v: a replacement is no removal", h.store.forgotten)
		}
		for _, id := range []string{"doc-c", "doc-d"} {
			if e := h.store.extractions[id]; e == nil || e.Status != model.FoundryExtractionExtracted {
				t.Fatalf("%s recorded %+v", id, e)
			}
		}
	})

	// A route the version it moves to adds reads a set only that version's
	// scope reads: its documents join the load as the move records, and are
	// read as any waiting document is, once, not as replacements.
	t.Run("a route on a set only the target reads joins its documents", func(t *testing.T) {
		h := newHarness(t)
		remapping(t, h)
		joined := &model.FoundryDocument{ID: "doc-e", WorkspaceID: "ws-1", SetID: "set-calls", MediaType: model.FoundryMediaMarkdown,
			S3Key: document.Key("ws-1", "doc-e")}
		h.bucket.objects[document.Key("ws-1", "doc-e")] = []byte("# doc-e\nAcme called.")
		h.store.joins = []*model.FoundryDocument{joined}
		h.agent.ingest = remapIngest([]string{"calls"}, remapDone)
		h.agent.extract = replacing(t)
		if outcome := h.run(t, remapJob(t)); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("outcome = %+v", outcome)
		}
		docs, removed := h.sentDocuments(t)
		if !slices.Equal(docs, []string{"doc-e"}) || len(removed) != 0 {
			t.Fatalf("sent %v, removing %v", docs, removed)
		}
		if ends := h.store.remapEnds(); !slices.Equal(ends, []string{"doc-e"}) {
			t.Fatalf("ended %v", ends)
		}
	})

	// A route reading every set reads every document of the load again.
	t.Run("a route of every set reads every document again", func(t *testing.T) {
		h := newHarness(t)
		remapping(t, h)
		h.store.versions["ver-2"].Definition = []byte(strings.Replace(string(h.store.versions["ver-2"].Definition),
			`[\"set-general\"]`, `\"all\"`, 1))
		h.agent.ingest = remapIngest([]string{"old"}, remapDone)
		h.agent.extract = replacing(t)
		if outcome := h.run(t, remapJob(t)); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("outcome = %+v", outcome)
		}
		if !h.store.remapped[0].reread.All() {
			t.Fatalf("remapped = %+v", h.store.remapped)
		}
		docs, _ := h.sentDocuments(t)
		slices.Sort(docs)
		if !slices.Equal(docs, []string{"doc-a", "doc-b", "doc-c", "doc-d"}) {
			t.Fatalf("sent %v", docs)
		}
	})

	// A change to no route reads nothing again: no Extract.
	t.Run("no route reads nothing again", func(t *testing.T) {
		h := newHarness(t)
		remapping(t, h)
		h.agent.ingest = remapIngest(nil, remapDone)
		if outcome := h.run(t, remapJob(t)); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("outcome = %+v", outcome)
		}
		if !h.store.remapped[0].reread.None() {
			t.Fatalf("remapped = %+v", h.store.remapped)
		}
		if _, extracts := h.agent.calls(); len(extracts) != 0 {
			t.Fatalf("%d Extracts", len(extracts))
		}
	})

	// The engine moved the marker, and the attempt stopped before it read
	// the documents: the next one sends the same request, is told the move
	// again (already), records it again, which moves nothing, and reads them
	// at the version it moved to.
	t.Run("an attempt after the move sends the same request and reads at the target", func(t *testing.T) {
		h := newHarness(t)
		remapping(t, h)
		calls := 0
		h.agent.ingest = func(_ string, stream agentv1.Agent_IngestServer) error {
			calls++
			if calls == 1 {
				_ = ingestEvents(stream, []string{markerMovedEvent(false, "old")}, "")
				return status.Error(codes.Unavailable, "the agent restarted")
			}
			return ingestEvents(stream, []string{markerMovedEvent(true, "old")}, remapDone)
		}
		h.agent.extract = replacing(t)
		job := remapJob(t)
		if outcome := h.run(t, job); outcome.RetryAt == nil || outcome.GraphUntouched {
			t.Fatalf("first attempt = %+v", outcome)
		}
		if load := h.store.loads["load-0"]; load.VersionID != "ver-3" || len(h.store.remapped) != 1 {
			t.Fatalf("load = %+v, remapped %+v", load, h.store.remapped)
		}
		job.Attempts = 2
		if outcome := h.run(t, job); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("second attempt = %+v", outcome)
		}
		ingests, _ := h.agent.calls()
		if len(ingests) != 2 || ingestOf(t, ingests[0]).OntologyVersion != "foundry-v3" || string(ingestOf(t, ingests[0]).Reload) !=
			string(ingestOf(t, ingests[1]).Reload) || ingestOf(t, ingests[1]).OntologyVersion != "foundry-v3" {
			t.Fatalf("ingests = %v", ingests)
		}
		if len(h.store.remapped) != 2 || h.store.loads["load-0"].VersionID != "ver-3" {
			t.Fatalf("remapped = %+v", h.store.remapped)
		}
		docs, _ := h.sentDocuments(t)
		if !slices.Equal(docs, []string{"doc-c", "doc-d"}) {
			t.Fatalf("sent %v: each once, at the target", docs)
		}
	})

	// A retry after some documents were read again reads only the rest.
	t.Run("a retry reads no document twice", func(t *testing.T) {
		h := newHarness(t)
		remapping(t, h)
		h.agent.ingest = remapIngest([]string{"old"}, remapDone)
		extracts := 0
		h.agent.extract = func(raw string, stream agentv1.Agent_ExtractServer) error {
			extracts++
			if extracts == 1 {
				req := decodeExtract(t, raw)
				_ = extractEvents(stream, []string{extracted[0], documentEvent(req.Documents[0].DocID, `{"kind":"ingested"}`, usage)}, "")
				return status.Error(codes.Unavailable, "the agent restarted")
			}
			return replacing(t)(raw, stream)
		}
		job := remapJob(t)
		if outcome := h.run(t, job); outcome.RetryAt == nil {
			t.Fatalf("first attempt = %+v", outcome)
		}
		job.Attempts = 2
		if outcome := h.run(t, job); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("second attempt = %+v", outcome)
		}
		requests := h.extractRequests(t)
		if got := docIDs(requests[len(requests)-1]); !slices.Equal(got, []string{"doc-d"}) {
			t.Fatalf("the retry sent %v", got)
		}
		if ends := h.store.remapEnds(); !slices.Equal(ends, []string{"doc-c", "doc-d"}) {
			t.Fatalf("ended %v", ends)
		}
	})

	// The engine moved the marker and its word never came: nothing recorded
	// the move, and the next attempt, told it (already), records it then.
	t.Run("a move whose word was lost is recorded by the next attempt", func(t *testing.T) {
		h := newHarness(t)
		remapping(t, h)
		calls := 0
		h.agent.ingest = func(_ string, stream agentv1.Agent_IngestServer) error {
			calls++
			if calls == 1 {
				return status.Error(codes.Unavailable, "the agent restarted")
			}
			return ingestEvents(stream, []string{markerMovedEvent(true, "old")}, remapDone)
		}
		h.agent.extract = replacing(t)
		job := remapJob(t)
		if outcome := h.run(t, job); outcome.RetryAt == nil || len(h.store.remapped) != 0 || h.store.loads["load-0"].VersionID != "ver-2" {
			t.Fatalf("first attempt = %+v, remapped %+v", outcome, h.store.remapped)
		}
		job.Attempts = 2
		if outcome := h.run(t, job); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("second attempt = %+v", outcome)
		}
		if len(h.store.remapped) != 1 || h.store.loads["load-0"].VersionID != "ver-3" {
			t.Fatalf("remapped = %+v, load %+v", h.store.remapped, h.store.loads["load-0"])
		}
		if docs, _ := h.sentDocuments(t); !slices.Equal(docs, []string{"doc-c", "doc-d"}) {
			t.Fatalf("sent %v", docs)
		}
	})

	// The store can't record the move: the Ingest is cancelled and the job
	// tried again, touched, as the engine may have written; a lost lease is
	// retried as well; a load the store finds at neither version ends the
	// reload, touched, so a full load of the version follows.
	for name, tc := range map[string]struct {
		err       error
		retried   bool
		errorWord string
	}{
		"a store error retries":  {errors.New("database away"), true, "could not record the load's move"},
		"a lost lease retries":   {foundrystore.ErrNotFound, true, "lease was lost"},
		"a load elsewhere fails": {fmt.Errorf("%w: load-0 records ver-9", foundrystore.ErrFoundryRemapElsewhere), false, reloadStopped(3)},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			remapping(t, h)
			h.store.remapErr = tc.err
			h.agent.ingest = remapIngest([]string{"old"}, remapDone)
			outcome := h.run(t, remapJob(t))
			if (outcome.RetryAt != nil) != tc.retried || outcome.Status == model.FoundryGraphJobSucceeded || outcome.GraphUntouched ||
				!strings.Contains(outcome.Error, tc.errorWord) || !tc.retried && outcome.Next.RefreshID == "" {
				t.Fatalf("outcome = %+v", outcome)
			}
			if _, extracts := h.agent.calls(); len(extracts) != 0 {
				t.Fatalf("%d Extracts", len(extracts))
			}
		})
	}

	// A marker_moved the worker can't read, or one naming another version,
	// fails the job for good.
	for name, event := range map[string]string{
		"an unreadable event": `{"event":"marker_moved","from_version":"foundry-v2"}`,
		"another target":      strings.Replace(markerMovedEvent(false), `"to_version":"foundry-v3"`, `"to_version":"foundry-v4"`, 1),
	} {
		t.Run(name+" fails for good", func(t *testing.T) {
			h := newHarness(t)
			remapping(t, h)
			h.agent.ingest = func(_ string, stream agentv1.Agent_IngestServer) error {
				return ingestEvents(stream, []string{event}, remapDone)
			}
			outcome := h.run(t, remapJob(t))
			if outcome.Status != model.FoundryGraphJobFailed || outcome.RetryAt != nil || len(h.store.remapped) != 0 {
				t.Fatalf("outcome = %+v, remapped %+v", outcome, h.store.remapped)
			}
		})
	}

	// The budget stops the read again part way: what wasn't read stays owed,
	// for the next extracting job, and the job ends budget_exhausted.
	t.Run("a budget stop leaves the rest owed", func(t *testing.T) {
		h := newHarness(t)
		remapping(t, h)
		h.agent.ingest = remapIngest([]string{"old"}, remapDone)
		h.agent.extract = extractCosting(1500)
		job := remapJob(t)
		job.Spend.USDMicros = int64(h.task.cfg.MaxJobUSD * 1e6)
		outcome := h.run(t, job)
		if outcome.Status != model.FoundryGraphJobBudgetExhausted {
			t.Fatalf("outcome = %+v", outcome)
		}
		if ends := h.store.remapEnds(); len(ends) != 0 || len(h.store.remapOwed) != 2 {
			t.Fatalf("ended %v, owed %+v", ends, h.store.remapOwed)
		}
	})

	// The engine finds the change reaches past the selection, or destroys
	// what the load holds: nothing was read or written, so the load is as it
	// was and the job fails for good, untouched, saying why.
	for name, tc := range map[string]struct{ why, want string }{
		"outside the selection": {
			`[{"kind":"outside_selection","item":"types.Invoice","subgraph":"billing"}]`,
			"v3 also changes `billing`; reload `billing` and `core` together, or load v3 in full",
		},
		"a removed type": {
			`[{"kind":"type_removed","item":"types.Lead","subgraph":"core"},{"kind":"outside_selection","item":"types.Invoice","subgraph":"billing"}]`,
			"v3 changes the ontology in a way the load can't take in place: `Lead` was removed; load v3 in full",
		},
	} {
		t.Run("not confined: "+name, func(t *testing.T) {
			h := newHarness(t)
			remapping(t, h)
			h.agent.ingest = ingestSays(`{"status":"not_confined","why":` + tc.why + `}`)
			untouched := testutil.ToFloat64(reloads.WithLabelValues("untouched"))
			outcome := h.run(t, remapJob(t))
			if outcome.Status != model.FoundryGraphJobFailed || outcome.RetryAt != nil || !outcome.GraphUntouched || outcome.Error != tc.want {
				t.Fatalf("outcome = %+v", outcome)
			}
			if got := testutil.ToFloat64(reloads.WithLabelValues("untouched")) - untouched; got != 1 {
				t.Fatalf("reloads untouched = %v", got)
			}
			if _, extracts := h.agent.calls(); len(extracts) != 0 || len(h.store.remapped) != 0 {
				t.Fatalf("%d Extracts, remapped %+v", len(extracts), h.store.remapped)
			}
		})
	}

	// The version it moves from is gone, or no draft: nothing is sent.
	t.Run("a version to move from that is gone fails untouched", func(t *testing.T) {
		h := newHarness(t)
		remapping(t, h)
		delete(h.store.versions, "ver-2")
		outcome := h.run(t, remapJob(t))
		if outcome.Status != model.FoundryGraphJobFailed || outcome.RetryAt != nil || !outcome.GraphUntouched ||
			outcome.Error != "the version the load moves from is gone; load v3 in full" {
			t.Fatalf("outcome = %+v", outcome)
		}
		if ingests, _ := h.agent.calls(); len(ingests) != 0 {
			t.Fatalf("%d ingests", len(ingests))
		}
	})
	t.Run("a version to move from that is no draft fails untouched", func(t *testing.T) {
		h := newHarness(t)
		remapping(t, h)
		h.store.versions["ver-2"].Format = model.OntologyFormatFoundryV1
		outcome := h.run(t, remapJob(t))
		if outcome.Status != model.FoundryGraphJobFailed || outcome.RetryAt != nil || !outcome.GraphUntouched ||
			!strings.Contains(outcome.Error, "not an ontology agent draft") {
			t.Fatalf("outcome = %+v", outcome)
		}
	})
}

// What settling left waiting is counted by job kind.
func TestUnsettledRowsAreCounted(t *testing.T) {
	h := newHarness(t)
	h.store.pending = nil
	h.agent.ingest = ingestSays(`{"status":"done","report":{"mappings":[]},"applied":[],` +
		`"settled":{"restaged":9,"rounds":4,"facts_deleted":1,"entities_deleted":0,"unsettled":3}}`)
	before := testutil.ToFloat64(reloadUnsettled.WithLabelValues(string(model.FoundryGraphJobReload)))
	if outcome := h.run(t, reloadJob(t, nil)); outcome.Status != model.FoundryGraphJobSucceeded {
		t.Fatalf("outcome = %+v", outcome)
	}
	if got := testutil.ToFloat64(reloadUnsettled.WithLabelValues(string(model.FoundryGraphJobReload))) - before; got != 3 {
		t.Fatalf("unsettled = %v", got)
	}
}

// Any extracting job of the load sends what a remap owes a read again: one
// the load waits for anyway goes once, as it is; any other as a
// replacement. Each request ends as its document's event comes.
func TestExtractSendsOwedRemapReads(t *testing.T) {
	owe := func(h *harness, docs ...*model.FoundryDocument) {
		for _, d := range docs {
			h.store.remapOwed = append(h.store.remapOwed, &model.FoundryLoadResend{LoadID: "load-0", DocumentID: d.ID,
				Reason: model.FoundryResendRemap, Requests: 2, Document: d})
		}
	}
	t.Run("as replacements, or as the waiting documents they are", func(t *testing.T) {
		h := newHarness(t)
		waiting := h.store.pending
		h.store.pending = waiting[1:]
		owe(h, waiting[0], waiting[1])
		h.agent.extract = replacing(t)
		if outcome := h.run(t, extractJob()); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("outcome = %+v", outcome)
		}
		docs, removed := h.sentDocuments(t)
		slices.Sort(docs)
		if !slices.Equal(docs, []string{"doc-a", "doc-b", "doc-c", "doc-d"}) || !slices.Equal(removed, []string{"doc-a"}) {
			t.Fatalf("sent %v, removing %v", docs, removed)
		}
		if len(h.store.remapOwed) != 0 {
			t.Fatalf("still owed %+v", h.store.remapOwed)
		}
		for _, e := range h.store.ended {
			if e.Reason == model.FoundryResendRemap && e.Requests != 2 {
				t.Fatalf("ended %+v: the request read", e)
			}
		}
	})
	t.Run("a document with no text to send ends its read again", func(t *testing.T) {
		h := newHarness(t)
		h.store.pending = nil
		gone := &model.FoundryDocument{ID: "doc-x", WorkspaceID: "ws-1", SetID: "set-general", MediaType: model.FoundryMediaMarkdown,
			S3Key: document.Key("ws-1", "doc-x")}
		owe(h, gone)
		if outcome := h.run(t, extractJob()); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("outcome = %+v", outcome)
		}
		if ends := h.store.remapEnds(); !slices.Equal(ends, []string{"doc-x"}) || len(h.store.remapOwed) != 0 {
			t.Fatalf("ended %v, owed %+v", ends, h.store.remapOwed)
		}
	})
	t.Run("one too large for an Extract keeps what the load read", func(t *testing.T) {
		h := newHarness(t)
		namedCustomers(t, h)
		acme := "acme"
		var text strings.Builder
		for i := range maxKindDecisions + 1 {
			name := fmt.Sprintf("customer n%05d", i)
			h.store.decisions = append(h.store.decisions, linked(fmt.Sprintf("%026d", i+1), "doc-z", name, &acme, settledAt))
			fmt.Fprintf(&text, "Customer N%05d paid. ", i)
		}
		h.bucket.objects[document.Key("ws-1", "doc-a")] = []byte("# doc-a\n" + text.String())
		replaced := h.store.pending[0]
		h.store.pending = h.store.pending[1:]
		owe(h, replaced)
		h.agent.extract = writesAll(t)
		if outcome := h.run(t, extractJob()); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("%+v", outcome)
		}
		if e := h.store.extractions["doc-a"]; e != nil {
			t.Fatalf("doc-a recorded %+v: the load keeps what it read", e)
		}
		if ends := h.store.remapEnds(); !slices.Equal(ends, []string{"doc-a"}) {
			t.Fatalf("ended %v", ends)
		}
	})
	t.Run("a list that fails retries", func(t *testing.T) {
		for name, err := range map[string]error{"lease": foundrystore.ErrNotFound, "store": errors.New("database away")} {
			h := newHarness(t)
			h.store.remapListErr = err
			if outcome := h.run(t, extractJob()); outcome.RetryAt == nil {
				t.Fatalf("%s: outcome = %+v", name, outcome)
			}
		}
	})
}

func TestNotConfinedWords(t *testing.T) {
	sub := func(s string) *string { return &s }
	for name, tc := range map[string]struct {
		selected []string
		why      []ontologyagent.Unconfined
		want     string
	}{
		"outside, two subgraphs": {[]string{"core"}, []ontologyagent.Unconfined{
			{Kind: ontologyagent.UnconfinedOutsideSelection, Item: "types.Invoice", Subgraph: sub("usage")},
			{Kind: ontologyagent.UnconfinedOutsideSelection, Item: "types.Bill", Subgraph: sub("billing")},
			{Kind: ontologyagent.UnconfinedOutsideSelection, Item: "types.Bill.props.x", Subgraph: sub("billing")},
		}, "v4 also changes `billing` and `usage`; reload `billing`, `core` and `usage` together, or load v4 in full"},
		"more than three": {nil, []ontologyagent.Unconfined{
			{Kind: ontologyagent.UnconfinedPropRetyped, Item: "types.Invoice.props.amount"},
			{Kind: ontologyagent.UnconfinedKeyChanged, Item: "types.Invoice"},
			{Kind: ontologyagent.UnconfinedLinkRemoved, Item: "links.billed_to"},
			{Kind: ontologyagent.UnconfinedEnrichment, Item: "enrichments.people"},
			{Kind: ontologyagent.UnconfinedMappingHeader, Item: "mappings"},
		}, "v4 changes the ontology in a way the load can't take in place: `Invoice.amount` changed type, `Invoice`'s key changed, " +
			"`billed_to` was removed and 2 more; load v4 in full"},
		"an outside subgraph without a name": {nil, []ontologyagent.Unconfined{{Kind: ontologyagent.UnconfinedOutsideSelection, Item: "x"}},
			"v4 changes the ontology in a way the load can't take in place: what the load holds; load v4 in full"},
	} {
		if got := notConfined(tc.selected, 4, tc.why); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, tc.want)
		}
	}
	core := "core"
	for _, tc := range []struct {
		u    ontologyagent.Unconfined
		want string
	}{
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedTypeRemoved, Item: "types.Lead"}, "`Lead` was removed"},
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedPropRemoved, Item: "types.Lead.props.score"}, "`Lead.score` was removed"},
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedNamesChanged, Item: "types.Lead"}, "`Lead`'s names changed"},
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedIdentifiers, Item: "types.Lead"}, "`Lead`'s identifiers changed"},
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedIdentifiers, Item: "types.Invoice.identifiers"}, "`Invoice`'s identifiers changed"},
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedKeyChanged, Item: "types.Invoice.key"}, "`Invoice`'s key changed"},
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedKeyChanged, Item: "links.owns.identity"}, "`owns`'s key changed"},
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedNamesChanged, Item: "types.Invoice.names"}, "`Invoice`'s names changed"},
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedLinkEnds, Item: "links.owns.to"}, "`owns`'s ends changed"},
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedPropRetyped, Item: "types.Invoice.props.key"}, "`Invoice.key` changed type"},
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedLinkEnds, Item: "links.owns"}, "`owns`'s ends changed"},
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedUses, Item: "subgraphs.core.uses", Subgraph: &core}, "what `core` uses changed"},
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedExports, Item: "subgraphs.core.exports", Subgraph: &core}, "what `core` exports changed"},
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedSubgraphAdded, Item: "subgraphs.core", Subgraph: &core}, "subgraph `core` was added"},
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedSubgraphRemoved, Item: "subgraphs.core", Subgraph: &core}, "subgraph `core` was removed"},
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedEnrichment, Item: "enrichments.people"}, "People enrichment changed"},
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedMappingHeader, Item: "mappings"}, "the mappings' header changed"},
		{ontologyagent.Unconfined{Kind: ontologyagent.UnconfinedOther, Item: "rules.overdue"}, "`overdue` changed"},
	} {
		if got := unconfinedPhrase(tc.u); got != tc.want {
			t.Errorf("%+v: got %q, want %q", tc.u, got, tc.want)
		}
	}
	for items, want := range map[string]string{"": "", "a": "a", "a,b": "a and b", "a,b,c": "a, b and c"} {
		var list []string
		if items != "" {
			list = strings.Split(items, ",")
		}
		if got := andList(list); got != want {
			t.Errorf("andList(%q) = %q, want %q", items, got, want)
		}
	}
}

// TestNotConfinedWordsTheEnginesCases words every refusal of the engine's
// remap case table (the site's vendored confined_cases.json, the engine's
// heal fold::confined cases) as the golden the site's copy is held to too:
// the item paths the engine names, a link's key by `identity` and its two
// ends, read as their type's or link's name, each said once.
func TestNotConfinedWordsTheEnginesCases(t *testing.T) {
	var cases []struct {
		Name      string   `json:"name"`
		Selection []string `json:"selection"`
		Expected  struct {
			NeedsLoad []ontologyagent.Unconfined `json:"needs_load"`
		} `json:"expected"`
	}
	raw, err := os.ReadFile("../../../tests/unit/__fixtures__/confined_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	var want map[string]string
	raw, err = os.ReadFile("../../../tests/unit/__fixtures__/not_confined_words.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	worded := 0
	for _, c := range cases {
		if c.Expected.NeedsLoad == nil {
			continue
		}
		worded++
		w, ok := want[c.Name]
		if !ok {
			t.Errorf("%s: no words in not_confined_words.json", c.Name)
			continue
		}
		if got := notConfined(c.Selection, 8, c.Expected.NeedsLoad); got != w {
			t.Errorf("%s:\n got %q\nwant %q", c.Name, got, w)
		}
	}
	if worded != len(want) {
		t.Errorf("%d refused cases, %d in the golden", worded, len(want))
	}
}

func TestRemapReread(t *testing.T) {
	for name, tc := range map[string]struct {
		from, to string
		routes   []string
		all      bool
		sets     []string
	}{
		"a route of each":       {remapFromMappings, remapToMappings, []string{"old", "calls"}, false, []string{"set-calls", "set-general"}},
		"a route of both, once": {remapFromMappings, remapToMappings, []string{"notes"}, false, []string{"set-contracts"}},
		"none":                  {remapFromMappings, remapToMappings, nil, false, nil},
		"every set in the from": {"[extractions.old]\ndocuments = \"all\"\n", remapToMappings, []string{"old"}, true, nil},
		"every set in the to":   {remapFromMappings, "[extractions.calls]\ndocuments = \"all\"\n", []string{"calls"}, true, nil},
		"a route neither names": {remapFromMappings, remapToMappings, []string{"ghost"}, false, nil},
	} {
		got, err := remapReread(tc.from, tc.to, tc.routes)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.All() != tc.all || !slices.Equal(got.Sets(), tc.sets) {
			t.Errorf("%s: all %t, sets %v", name, got.All(), got.Sets())
		}
	}
	if _, err := remapReread("[extractions.x", remapToMappings, []string{"x"}); err == nil {
		t.Error("from mappings that don't parse")
	}
	if _, err := remapReread(remapFromMappings, "[extractions.x", []string{"x"}); err == nil {
		t.Error("to mappings that don't parse")
	}
}
