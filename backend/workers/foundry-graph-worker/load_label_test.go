package foundrygraphworker

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/ontologyagent"
	agentv1 "github.com/helixdb/helix-foundry/backend/pb/gen/go/ontology_agent/v1"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// movedInPlace makes load-0 a load set-current moved in place: written at
// version 2, whose label its graph's marker still records, and read at
// ver-3, the version its jobs run at.
func movedInPlace(h *harness) {
	h.store.loads["load-0"] = &model.FoundryLoad{ID: "load-0", OntologyID: "ont-1", VersionID: "ver-3", Version: 3, MarkerVersion: 2}
}

// Every engine call of a job names the load by the label its graph records,
// the load's own, never by the version the job runs at: after set-current
// moved the load in place between versions, the two differ, and the engine
// refuses a label its marker doesn't hold.
func TestJobsSendTheLoadsMarkerLabel(t *testing.T) {
	t.Run("an apply's Ingest", func(t *testing.T) {
		h := newHarness(t)
		movedInPlace(h)
		h.store.pending = nil
		h.agent.ingest = ingestApplied
		if outcome := h.run(t, applyJob()); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("outcome = %+v", outcome)
		}
		ingests, _ := h.agent.calls()
		var req struct {
			Load            string `json:"load"`
			OntologyVersion string `json:"ontology_version"`
		}
		if len(ingests) != 1 || json.Unmarshal([]byte(ingests[0]), &req) != nil || req.Load != "load-0" || req.OntologyVersion != "foundry-v2" {
			t.Fatalf("ingests = %v: want one of load-0 as foundry-v2", ingests)
		}
	})
	t.Run("an extract", func(t *testing.T) {
		h := newHarness(t)
		movedInPlace(h)
		if outcome := h.run(t, extractJob()); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("outcome = %+v", outcome)
		}
		requests := h.extractRequests(t)
		if len(requests) == 0 {
			t.Fatal("no Extract was sent")
		}
		for _, r := range requests {
			if r.Load != "load-0" || r.OntologyVersion != "foundry-v2" {
				t.Fatalf("Extract %s of %s sent as %s", r.RequestID, r.Load, r.OntologyVersion)
			}
		}
	})
	t.Run("a resend", func(t *testing.T) {
		h := newHarness(t)
		movedInPlace(h)
		owes(h, "doc-a")
		h.store.decisions = []*model.FoundryReviewDecision{approval("1", "doc-a", hashA)}
		h.agent.extract = func(_ string, stream agentv1.Agent_ExtractServer) error {
			return extractEvents(stream, []string{resent("doc-a", 1, `[{"decision_id":"1","outcome":{"kind":"written"}}]`),
				`{"event":"extract_finished"}`}, `{"status":"done","totals":`+totals+`}`)
		}
		if outcome := h.run(t, resendJob()); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("outcome = %+v", outcome)
		}
		requests := h.extractRequests(t)
		if len(requests) != 1 || requests[0].OntologyVersion != "foundry-v2" || len(requests[0].Decisions) != 1 {
			t.Fatalf("%d Extracts, the first as %v", len(requests), requests)
		}
	})
	t.Run("a fill", func(t *testing.T) {
		h := newHarness(t)
		movedInPlace(h)
		filling(h, "doc-a")
		h.agent.extract = func(_ string, stream agentv1.Agent_ExtractServer) error {
			return extractEvents(stream, []string{filledEvent("doc-a", `{"kind":"written"}`, 2, 1, 1), held("doc-a"), `{"event":"extract_finished"}`},
				`{"status":"done","totals":`+totals+`}`)
		}
		if outcome := h.run(t, resendJob()); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("outcome = %+v", outcome)
		}
		requests := h.extractRequests(t)
		if len(requests) != 1 || requests[0].OntologyVersion != "foundry-v2" || len(requests[0].Documents) != 1 || len(requests[0].Documents[0].Fill) == 0 {
			t.Fatalf("%d Extracts, the first as %v", len(requests), requests)
		}
	})
	// A load job's own load is unmoved from the queue: its label is its version's.
	t.Run("a load", func(t *testing.T) {
		h := newHarness(t)
		if outcome := h.run(t, loadJob()); outcome.Status != model.FoundryGraphJobSucceeded {
			t.Fatalf("outcome = %+v", outcome)
		}
		ingests, _ := h.agent.calls()
		if len(ingests) != 1 || !strings.Contains(ingests[0], `"ontology_version":"foundry-v3"`) {
			t.Fatalf("ingests = %v", ingests)
		}
		for _, r := range h.extractRequests(t) {
			if r.OntologyVersion != "foundry-v3" {
				t.Fatalf("Extract %s sent as %s", r.RequestID, r.OntologyVersion)
			}
		}
	})
	// The label can't be read: the job tries again with nothing sent.
	t.Run("a load that can't be read", func(t *testing.T) {
		h := newHarness(t)
		h.store.loads = nil
		outcome := h.run(t, extractJob())
		ingests, extracts := h.agent.calls()
		if outcome.RetryAt == nil || !strings.Contains(outcome.Error, "could not read the load") || len(ingests)+len(extracts) != 0 {
			t.Fatalf("outcome = %+v after %d calls", outcome, len(ingests)+len(extracts))
		}
	})
}

// A heal move in place of a load set-current moved names the version it
// moves from by the label the graph records, and the version it moves to by
// that version's own: the engine moves the marker there, and what the job
// sends next names the load by it.
func TestMoveOfALoadMovedInPlace(t *testing.T) {
	h := newHarness(t)
	movedInPlace(h)
	moving(h)
	owes(h, "doc-a")
	h.store.decisions = []*model.FoundryReviewDecision{approval("1", "doc-a", hashA)}
	h.agent.extract = func(raw string, stream agentv1.Agent_ExtractServer) error {
		if decodeExtract(t, raw).Fold != nil {
			return extractEvents(stream, []string{foldEvent(`{"kind":"moved","links_added":["ceo_of"]}`), `{"event":"extract_finished"}`},
				`{"status":"done","totals":`+totals+`}`)
		}
		return extractEvents(stream, []string{resent("doc-a", 1, `[{"decision_id":"1","outcome":{"kind":"written"}}]`),
			`{"event":"extract_finished"}`}, `{"status":"done","totals":`+totals+`}`)
	}
	job := resendJob()
	if outcome := h.run(t, job); outcome.Status != model.FoundryGraphJobSucceeded {
		t.Fatalf("outcome = %+v", outcome)
	}
	requests := h.extractRequests(t)
	if len(requests) != 2 {
		t.Fatalf("%d Extracts, want the move and the resend", len(requests))
	}
	move, rest := requests[0], requests[1]
	if move.Fold == nil || move.Fold.FromVersion != "foundry-v2" || move.OntologyVersion != "foundry-v4" {
		t.Fatalf("the move sent from %v to %s: want the marker's foundry-v2 to the target's foundry-v4", move.Fold, move.OntologyVersion)
	}
	// The files are the versions' own: the fill's from version is the one the load is read at.
	if move.Fold.FromOntologyTOML != "version = \"draft\"\n" || move.OntologyTOML != "version = \"draft-4\"\n" {
		t.Fatalf("the move sent %q to %q", move.Fold.FromOntologyTOML, move.OntologyTOML)
	}
	if rest.Fold != nil || rest.OntologyVersion != "foundry-v4" {
		t.Fatalf("the rest sent as %s", rest.OntologyVersion)
	}
	if load := h.store.loads["load-0"]; load.VersionID != "ver-4" || load.OntologyVersion() != "foundry-v4" || job.VersionID != "ver-4" {
		t.Fatalf("the load is at %s as %s, the job at %s", load.VersionID, load.OntologyVersion(), job.VersionID)
	}
}

// markerEngine is the engine's side of a load's marker in an Extract with
// fold, as engine contract 4.33.0 moves it: a from_version equal to
// ontology_version is refused before the marker is read; a marker already at
// ontology_version says moved, with the links; one at from_version moves
// there; any other is elsewhere.
type markerEngine struct {
	t      *testing.T
	marker model.LoadLabel
	folds  []ontologyagent.ExtractRequest
}

func (e *markerEngine) extract(raw string, stream agentv1.Agent_ExtractServer) error {
	req := decodeExtract(e.t, raw)
	if req.Fold == nil {
		if req.OntologyVersion != e.marker {
			return extractEvents(stream, nil, `{"status":"load_mismatch","stored_version":"`+string(e.marker)+`"}`)
		}
		return extractEvents(stream, []string{`{"event":"extract_finished"}`}, `{"status":"done","totals":`+totals+`}`)
	}
	e.folds = append(e.folds, req)
	switch {
	case req.Fold.FromVersion == req.OntologyVersion:
		return status.Error(codes.InvalidArgument, "fold.from_version is ontology_version")
	case e.marker == req.OntologyVersion:
	case e.marker == req.Fold.FromVersion:
		e.marker = req.OntologyVersion
	default:
		return extractEvents(stream, []string{foldEvent(`{"kind":"marker_elsewhere","version":"` + string(e.marker) + `"}`), `{"event":"extract_finished"}`},
			`{"status":"load_mismatch","stored_version":"`+string(e.marker)+`"}`)
	}
	return extractEvents(stream, []string{foldEvent(`{"kind":"moved","links_added":["ceo_of"]}`), `{"event":"extract_finished"}`},
		`{"status":"done","totals":`+totals+`}`)
}

// A fold whose record was lost, after the engine moved the marker, is sent
// again once ReconcileFoundryLoadMarker has put the load's row at the
// target with the fill still moving. The load's label is then the target's
// own, which the engine refuses as from_version (INVALID_ARGUMENT, for good:
// three such jobs would give a moved load up as needing a load, its links
// never recorded). So the fold names the fill's own from version: the engine
// finds the marker at the target and says moved, with the links.
func TestMoveSentAgainAfterItsMarkerWasReconciled(t *testing.T) {
	for name, tc := range map[string]struct {
		setup     func(*harness)
		marker    model.LoadLabel
		firstFrom model.LoadLabel
	}{
		// The marker at the version the load was written at and is read at.
		"a load never split": {func(*harness) {}, "foundry-v3", "foundry-v3"},
		// Read at ver-3, a split of version 2, whose label the marker holds.
		"a load a split moved": {movedInPlace, "foundry-v2", "foundry-v2"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			tc.setup(h)
			moving(h)
			engine := &markerEngine{t: t, marker: tc.marker}
			h.agent.extract = engine.extract
			// The fold is sent and the engine moves its marker; the attempt
			// ends before the move is recorded.
			h.store.moveErr = foundrystore.ErrNotFound
			outcome := h.run(t, resendJob())
			if outcome.Status == model.FoundryGraphJobSucceeded || !strings.Contains(outcome.Error, "lease was lost") {
				t.Fatalf("the first attempt: %+v", outcome)
			}
			if len(engine.folds) != 1 || engine.folds[0].Fold.FromVersion != tc.firstFrom || engine.folds[0].OntologyVersion != "foundry-v4" ||
				engine.marker != "foundry-v4" {
				t.Fatalf("the first fold went from %v, leaving the marker at %s", engine.folds, engine.marker)
			}
			if len(h.store.moves) != 0 || h.store.moveOwed == nil {
				t.Fatalf("recorded %+v, owed %v", h.store.moves, h.store.moveOwed)
			}
			// Another call of the load met the mismatch, and the reconcile
			// put the load's row at the marker's version: no move row is
			// left, and the fill still moves.
			h.store.loads["load-0"] = &model.FoundryLoad{ID: "load-0", OntologyID: "ont-1", VersionID: "ver-4", Version: 4, MarkerVersion: 4}
			h.store.moveErr = nil
			job := resendJob()
			job.VersionID = "ver-4"
			outcome = h.run(t, job)
			if outcome.Status != model.FoundryGraphJobSucceeded || outcome.Error != "" {
				t.Fatalf("the second attempt: %+v", outcome)
			}
			if len(engine.folds) != 2 {
				t.Fatalf("%d folds, want the move sent again", len(engine.folds))
			}
			again := engine.folds[1]
			if again.Fold.FromVersion == again.OntologyVersion || again.Fold.FromVersion != "foundry-v3" || again.OntologyVersion != "foundry-v4" {
				t.Fatalf("the fold sent again went from %s to %s: want the fill's own foundry-v3 to foundry-v4", again.Fold.FromVersion, again.OntologyVersion)
			}
			if len(h.store.moves) != 1 || h.store.moves[0].State != model.FoundryFillMoved || len(h.store.moves[0].LinksAdded) != 1 ||
				h.store.moves[0].LinksAdded[0] != "ceo_of" {
				t.Fatalf("recorded %+v: want the fill moved with its links", h.store.moves)
			}
			if load := h.store.loads["load-0"]; load.VersionID != "ver-4" || load.Version != load.MarkerVersion || load.OntologyVersion() != engine.marker {
				t.Fatalf("the load is at %s, read as %d and recorded as %d, the marker at %s", load.VersionID, load.Version, load.MarkerVersion, engine.marker)
			}
		})
	}
}

// A refresh of a load that applies kept up to date is compared with it,
// under one version label for both. A load set-current moved in place
// records another label than the refresh that replaces it, so the two are
// not compared, and the rebuild counts as skipped.
func TestRebuildOfALoadMovedInPlaceIsNotCompared(t *testing.T) {
	h := newHarness(t)
	applied := time.Now()
	job := rebuildJob(h, &applied)
	h.store.loads["load-0"].MarkerVersion = 2
	h.agent.compare = func(string) string { return compared(t, factDiffers) }
	before := map[string]float64{}
	for _, o := range []string{"equal", "drifted", "held", "failed", "skipped"} {
		before[o] = testutil.ToFloat64(rebuilds.WithLabelValues(o))
	}
	if outcome := h.run(t, job); outcome.Status != model.FoundryGraphJobSucceeded {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(h.agent.compares) != 0 {
		t.Fatalf("compares = %v", h.agent.compares)
	}
	for o, was := range before {
		want := 0.0
		if o == "skipped" {
			want = 1
		}
		if got := testutil.ToFloat64(rebuilds.WithLabelValues(o)) - was; got != want {
			t.Fatalf("%s rebuilds = %v, want %v", o, got, want)
		}
	}
	// One no apply touched has nothing to compare, moved or not: not counted.
	h = newHarness(t)
	job = rebuildJob(h, nil)
	h.store.loads["load-0"].MarkerVersion = 2
	skipped := testutil.ToFloat64(rebuilds.WithLabelValues("skipped"))
	if outcome := h.run(t, job); outcome.Status != model.FoundryGraphJobSucceeded || testutil.ToFloat64(rebuilds.WithLabelValues("skipped")) != skipped {
		t.Fatalf("outcome = %+v, skipped %v", outcome, testutil.ToFloat64(rebuilds.WithLabelValues("skipped"))-skipped)
	}
}
