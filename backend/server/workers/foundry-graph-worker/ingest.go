package foundrygraphworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/helixdb/helix-foundry/backend/data/enrichment"
	"github.com/helixdb/helix-foundry/backend/internal/graphproxy"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// chunkCounts reads a chunk event's rows and outcome. The report's shape is
// not part of the contract, so a report it can't read counts as no rows of an
// unknown outcome rather than failing the load.
func chunkCounts(event json.RawMessage) (rows uint64, outcome string) {
	var chunk struct {
		Report struct {
			Rows    uint64 `json:"rows"`
			Outcome string `json:"outcome"`
		} `json:"report"`
	}
	if json.Unmarshal(event, &chunk) != nil || chunk.Report.Outcome == "" {
		return chunk.Report.Rows, "unknown"
	}
	return chunk.Report.Rows, chunk.Report.Outcome
}

// ingest loads the tables, at the snapshots the job pinned (tables), and,
// for a version that enriches people (item), the profiles its step chose. They
// are staged as foundry_enrichment in the attempt's own directory, which is
// removed once Ingest returns: the profiles' bytes are the load's, so every
// attempt stages the same ones.
func (r *runner) ingest(ctx context.Context, job *model.FoundryGraphJob, version *model.OntologyVersion, def engine.Definition,
	binding graphproxy.Binding, target engine.HelixTarget, ontologyVersion model.LoadLabel, item *engine.Enrichment,
	profiles *model.FoundryEnrichmentApplied, a *attempt) error {
	if err := r.update(ctx, job, model.FoundryGraphJobIngest, a); err != nil {
		return err
	}
	tablesStart := r.now()
	tables, err := r.tables(ctx, job, version, def)
	if err != nil {
		return err
	}
	r.timeStep("tables", tablesStart)
	sources := tables
	if profiles != nil {
		dir := filepath.Join(jobsDir, job.ID, "enrichment")
		if err := os.RemoveAll(filepath.Join(r.snapshots.WorkDir, dir)); err != nil {
			return retry("could not prepare People enrichment's profiles; Helix will retry", err)
		}
		defer func() { _ = os.RemoveAll(filepath.Join(r.snapshots.WorkDir, dir)) }() // best-effort: the next attempt stages afresh
		path := filepath.Join(dir, engine.EnrichmentSourceID+".jsonl")
		if err := enrichment.Stage(ctx, r.enrichment.Files.Store, *profiles, filepath.Join(r.snapshots.WorkDir, path)); err != nil {
			return retry("could not read People enrichment's profiles; Helix will retry", err)
		}
		sources = append(slices.Clip(tables), engine.EnrichmentSource(path, profiles.SHA256))
	}
	// A load job that continues a load asks for it as the job that created
	// it did, whose id is the load's: the engine skips the chunks it stored.
	requestID := job.ID
	if job.Continues() {
		requestID = job.LoadID
	}
	req := engine.IngestRequest{
		RequestID: requestID, Database: binding.TenantID, Load: job.LoadID, OntologyTOML: def.OntologyTOML, OntologyVersion: ontologyVersion,
		Helix: target, MappingsTOML: def.MappingsTOML, Sources: sources, ChunkRows: uint64(r.cfg.Foundry.Graph.ChunkRows),
	}
	var moved func(json.RawMessage) error
	switch remap, err := r.remapOf(ctx, job, version); {
	case err != nil:
		return err
	case remap != nil:
		// The load moves to the job's version: every call names it so, and
		// the engine finds the marker at the version it moves from, or, on a
		// retry, at this one. A remapped stream refuses change files, and
		// every other is pinned where the load holds it, so none goes.
		req.OntologyVersion, req.Reload = version.LoadLabel(), remap.reload
		moved = func(e json.RawMessage) error { return r.markerMoved(ctx, job, version, def, remap, e) }
	case inPlace(job.Kind):
		req.Reload = engine.ReloadDiff{}
		changes := filepath.Join(r.snapshots.WorkDir, jobsDir, job.ID, "changes")
		defer func() { _ = os.RemoveAll(changes) }() // best-effort: the next attempt merges afresh
		req.Sources = changeFiles(ctx, r.db, r.snapshots.Snapshots, r.snapshots.WorkDir, job, def.MappingsTOML, sources)
	}
	result, err := r.callIngest(ctx, job, req, moved, a)
	if err == nil && result.Status == engine.IngestPositionMismatch {
		// The load holds those tables at other positions than their change files start from.
		if req.Sources, err = withoutChanges(req.Sources, result.Positions); err != nil {
			return permanent("the ontology agent returned a result Helix can't read", err)
		}
		req.RequestID = job.ID + ":snapshots"
		result, err = r.callIngest(ctx, job, req, moved, a)
	}
	if err != nil {
		return err
	}
	switch result.Status {
	case engine.IngestDone:
		// An apply's or a reload's report counts what it changed, not what
		// the load holds.
		if inPlace(job.Kind) {
			a.applied, a.settled = result.Applied, result.Settled
			if n := result.Settled.Unsettled; n > 0 {
				reloadUnsettled.WithLabelValues(string(job.Kind)).Add(float64(n))
				log.From(ctx).Warn("graph job: rows still wait for what changed around them", "job", job.ID, "kind", job.Kind,
					"unsettled", n, "rounds", result.Settled.Rounds)
			}
			return nil
		}
		// The next update records it with the phase past Ingest, which no retry runs again.
		a.ingestViolations = engine.IngestViolations(result.Report)
		if item == nil {
			return nil
		}
		applied, unmatched, ok := engine.EnrichmentApplied(result.Report, item.Name)
		if !ok {
			log.From(ctx).Warn("graph job: the ingest report doesn't say what the profiles bound", "job", job.ID)
			return nil
		}
		switch err := r.db.RecordFoundryLoadEnrichmentIngest(ctx, job.LoadID, r.workerID, applied, unmatched); {
		case errors.Is(err, foundrystore.ErrNotFound):
			return retry("the job's lease was lost", err)
		case err != nil:
			log.From(ctx).Warn("graph job: record what the profiles bound failed", "job", job.ID, "err", err)
		}
		return nil
	case engine.IngestLoadMismatch:
		a.mayHaveWritten = false
		return r.mismatch(ctx, job, result.StoredVersion, "; start a new load")
	case engine.IngestLoadUnknown:
		a.mayHaveWritten = false
		return permanent("this load is being deleted from the database; start a new load", nil)
	case engine.IngestIndexesPending:
		return &failure{Uncounted: true, Message: "the database is still indexing its data; Helix will retry",
			Err: fmt.Errorf("index on %s still building", result.Label)}
	case engine.IngestSourcesChanged:
		a.mayHaveWritten = false
		return permanent("the tables were synced again while this load was written; start a new load", nil)
	case engine.IngestInvalidMappings:
		a.mayHaveWritten = false
		return permanent(clip("the version's mappings don't fit its tables: "+strings.Join(result.Errors, "; ")), nil)
	case engine.IngestSourceUnavailable:
		r.snapshots.Forget(tables, result.Source)
		return retry("the ontology agent could not read a synced table; Helix will retry", fmt.Errorf("source %s unavailable", result.Source))
	case engine.IngestOutcomeUnknown:
		if err := conflictFailure(result.Error); err != nil {
			return err
		}
		return inDoubt(result, r.cfg.Host.Local)
	case engine.IngestCancelled:
		return retry("the load was stopped; Helix will retry", nil)
	case engine.IngestDiffUnsupported:
		a.mayHaveWritten = false
		why := fmt.Sprintf("%s (%s)", result.Reason, strings.Join(result.Unsupported, ", "))
		if job.Kind == model.FoundryGraphJobReload {
			return reloadUnsupported(why)
		}
		return unsupported(why)
	case engine.IngestPositionMismatch:
		a.mayHaveWritten = false
		why := "the graph holds the tables at other positions than their snapshots"
		if job.Kind == model.FoundryGraphJobReload {
			return reloadUnsupported(why)
		}
		return unsupported(why)
	case engine.IngestNotConfined:
		a.mayHaveWritten = false
		var selected []string
		if job.Reload != nil {
			selected = job.Reload.Subgraphs()
		}
		return permanent(notConfined(selected, version.Version, result.Unconfined), nil)
	default:
		if err := conflictFailure(result.Error); err != nil {
			return err
		}
		if err := sweepFailure(result, r.cfg.Host.Local); err != nil {
			return err
		}
		if err := hostFailure(result.Error); err != nil {
			return err
		}
		return retry("the database refused a write; Helix will retry", errors.New(result.Error))
	}
}

// callIngest sends req to Ingest, counting its chunks as they come, and
// keeps its result as the job's ingest report. A remap's marker_moved event
// goes to moved; an error it returns cancels the call and is the attempt's.
func (r *runner) callIngest(ctx context.Context, job *model.FoundryGraphJob, req engine.IngestRequest,
	moved func(json.RawMessage) error, a *attempt) (engine.IngestResult, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return engine.IngestResult{}, fmt.Errorf("encode ingest request: %w", err)
	}
	// A reload records, before its first Ingest, that the job may have
	// written its load from here on: its failure then queues a full load.
	if job.Kind == model.FoundryGraphJobReload && !a.mayHaveWritten {
		switch err := r.db.MarkFoundryGraphJobTouched(ctx, job.ID, r.workerID); {
		case errors.Is(err, foundrystore.ErrNotFound):
			return engine.IngestResult{}, retry("the job's lease was lost", err)
		case err != nil:
			return engine.IngestResult{}, retry("could not record the reload's start; Helix will retry", err)
		}
	}
	a.mayHaveWritten = true
	ingestStart := r.now()
	streamed := false
	raw, err := r.agent.Ingest(ctx, body, func(e json.RawMessage) error {
		streamed = true
		switch name, _ := engine.EventName(e); {
		case name == "marker_moved" && moved != nil:
			return moved(e)
		case name != "chunk":
			return nil
		}
		rows, outcome := chunkCounts(e)
		a.rows += rows
		chunkRows.WithLabelValues(string(job.Kind)).Add(float64(rows))
		chunks.WithLabelValues(string(job.Kind), outcome).Inc()
		a.wroteChunk = a.wroteChunk || outcome == "loaded"
		a.progress.ChunksDone++
		return r.update(ctx, job, model.FoundryGraphJobIngest, a)
	})
	r.timeStep("ingest", ingestStart)
	if err != nil {
		return engine.IngestResult{}, callFailure("load the tables", err, streamed)
	}
	a.results["ingest"] = raw
	result, err := engine.DecodeIngestResult(raw)
	if err != nil {
		return engine.IngestResult{}, permanent("the ontology agent returned a result Helix can't read", err)
	}
	return result, nil
}
