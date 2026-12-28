package foundrygraphworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/data/enrichment"
	"github.com/helixdb/helix-foundry/backend/internal/graphproxy"
	"github.com/helixdb/helix-foundry/backend/ontology/drafting"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// compareRebuild compares a refresh load with the load it replaces when
// applies brought that one up to date: a fresh load of the same version is
// what an applied load should hold, so what differs is drift
// (helix_foundry_graph_apply_drift_total). It runs before the refresh
// finishes, while both loads are in the database, and never fails it.
//
// Held claims (contract 4.9.0's `held` kind) are reviews whose claims the
// load doesn't hold, and a load stored before 4.9.0 keys them by review key
// rather than claim key, so its first rebuild differs there whatever the
// applies did. A rebuild that differs only in them is counted as held, not
// drifted: it is no drift in what the graph holds.
//
// A rebuild of a load an earlier engine wrote (model.FoundryRebuildToken,
// store.QueueFoundryRebuild) is not compared: what differs there is how the
// engines write the graph (text against Helix's typed DateTime, say), not
// what the applies did, and comparing each would read both loads whole.
//
// Nor is a rebuild of a load set-current moved in place between versions
// (counted skipped): the engine's Compare takes one version label for both
// loads, and the replaced load's graph records another than the rebuild's.
func (r *runner) compareRebuild(ctx context.Context, job *model.FoundryGraphJob, def engine.Definition, binding graphproxy.Binding,
	target engine.HelixTarget, ontologyVersion model.LoadLabel) {
	if job.RefreshesLoadID == nil || (job.ClientToken != nil && strings.HasPrefix(*job.ClientToken, model.FoundryRebuildToken)) {
		return
	}
	logger := log.From(ctx).With("job", job.ID, "ontology", job.OntologyID)
	replaced, err := r.db.GetFoundryLoad(ctx, job.OntologyID, *job.RefreshesLoadID)
	if err != nil || replaced.AppliedAt == nil {
		return
	}
	if replaced.OntologyVersion() != ontologyVersion {
		rebuilds.WithLabelValues("skipped").Inc()
		logger.Info("graph job: a rebuild was not compared: the load it replaces was moved in place", "applied", replaced.ID)
		return
	}
	body, err := json.Marshal(engine.CompareRequest{
		RequestID: job.ID + ":compare", Database: binding.TenantID, LoadA: replaced.ID, LoadB: job.LoadID,
		OntologyTOML: def.OntologyTOML, OntologyVersion: ontologyVersion, Helix: target,
	})
	if err != nil {
		return
	}
	start := r.now()
	raw, err := r.agent.Compare(ctx, body)
	r.timeStep("compare", start)
	var result engine.CompareResult
	if err == nil {
		result, err = engine.DecodeCompareResult(raw)
	}
	if err != nil {
		rebuilds.WithLabelValues("failed").Inc()
		logger.Warn("graph job: compare the applied load with its rebuild failed", "applied", replaced.ID, "err", err)
		return
	}
	if result.Equal {
		rebuilds.WithLabelValues("equal").Inc()
		logger.Info("graph job: the rebuild holds what applies left", "applied", replaced.ID)
		return
	}
	outcome := "equal"
	for _, k := range result.Kinds {
		if k.Equal {
			continue
		}
		applyDrift.WithLabelValues(k.Kind).Inc()
		attrs := []any{"applied", replaced.ID, "kind", k.Kind, "label", k.Label, "applied_count", k.ACount, "rebuilt_count", k.BCount,
			"differing", k.Differing}
		if k.Kind == "held" {
			if outcome == "equal" {
				outcome = "held"
			}
			logger.Info("graph job: the rebuild holds back other claims than the applied load", attrs...)
			continue
		}
		outcome = "drifted"
		logger.Warn("graph job: applies drifted from a fresh load", attrs...)
	}
	rebuilds.WithLabelValues(outcome).Inc()
}

// enrich runs the load's People enrichment step (enrichment.Load.Step)
// before anything is written, and returns the profiles its Ingest applies,
// the same on every attempt. A step still looking people up parks the job
// (*parked). The step reads the load's people with the engine's Clues
// (people); whatever else goes wrong preparing it ends the step failed, and
// the load goes on with the profiles found before: enrichment never fails a
// load.
func (r *runner) enrich(ctx context.Context, job *model.FoundryGraphJob, version *model.OntologyVersion, def engine.Definition,
	item *engine.Enrichment) (*model.FoundryEnrichmentApplied, error) {
	next, err := r.enrichment.Step(ctx, job, r.workerID, item, func(ctx context.Context, add func(enrichment.Clue) error) (int64, error) {
		return r.people(ctx, job, version, def, add)
	})
	var f *failure
	switch {
	case errors.As(err, &f):
		return nil, f
	case errors.Is(err, foundrystore.ErrNotFound):
		return nil, retry("the job's lease was lost", err)
	case err != nil:
		return nil, retry("could not prepare People enrichment; Helix will retry", err)
	case next.Apply == nil:
		return nil, &parked{until: next.Until}
	}
	return next.Apply, nil
}

// people is the engine's Clues over the tables the load's Ingest reads: it
// hands add every person of the item's type, with the clues and name the
// load's identifier index holds, as each page comes, and returns Clues'
// shared count. What would fail the load's Ingest (the tables unreadable,
// the mappings invalid, a call a retry may get through) fails the attempt
// as Ingest would (*enrichment.LoadFailure); anything else, add's error
// included, fails the step, and the load goes on.
func (r *runner) people(ctx context.Context, job *model.FoundryGraphJob, version *model.OntologyVersion, def engine.Definition,
	add func(enrichment.Clue) error) (int64, error) {
	sources, err := r.tables(ctx, job, version, def)
	if err != nil {
		return 0, &enrichment.LoadFailure{Err: err}
	}
	streamed := false
	clues := func(ctx context.Context, request []byte, onEvent func(json.RawMessage) error) (json.RawMessage, error) {
		return r.agent.Clues(ctx, request, func(e json.RawMessage) error { streamed = true; return onEvent(e) })
	}
	end, err := engine.ReadClues(ctx, clues, engine.CluesRequest{
		RequestID: job.ID + ":clues", Load: job.LoadID, OntologyTOML: def.OntologyTOML, MappingsTOML: def.MappingsTOML,
		Sources: sources, MaxRequestBytes: graphproxy.MaxRequestBytes,
	}, add)
	if err != nil {
		var f *failure
		_, isCall := status.FromError(err)
		if (isCall || errors.Is(err, engine.ErrNoResult)) && errors.As(callFailure("read the people to look up", err, streamed), &f) && !f.Permanent {
			return 0, &enrichment.LoadFailure{Err: f}
		}
		return 0, fmt.Errorf("clues: %w", err)
	}
	switch end := end.(type) {
	case engine.CluesDone:
		return end.Shared, nil
	case engine.CluesInvalidMappings:
		return 0, &enrichment.LoadFailure{
			Err: permanent(clip("the version's mappings don't fit its tables: "+strings.Join(end.Errors, "; ")), nil),
		}
	case engine.CluesSourceUnavailable:
		r.snapshots.Forget(sources, end.Source)
		return 0, &enrichment.LoadFailure{
			Err: retry("the ontology agent could not read a synced table; Helix will retry", fmt.Errorf("source %s unavailable", end.Source)),
		}
	}
	return 0, errors.New("clues: the ontology agent found no [enrichments] item where Helix read one")
}

// tables resolves the version's generation's tables to the snapshots the
// job pinned, and its table files still uploaded in the version's sets to
// their reads (documentTables), as local files under the agent's files root.
// A table its mappings read that is no longer synced fails the load for good,
// naming it, as a mapped table file that is gone does, before anything is
// pinned or written: a refresh that fails so leaves the current load serving
// as it was. A table they don't read is left out.
// The job's first call pins the newest snapshot of each table, before
// downloading any (SnapshotCache.Pinned), and sets job.Sources; every later
// call, in that attempt or another, reads those. So a load's People
// enrichment step and its Ingest read the same rows, however long the job
// parks while its people are looked up: a parked job is queued, and the
// sweep keeps the snapshots a queued or running job pins.
func (r *runner) tables(ctx context.Context, job *model.FoundryGraphJob, version *model.OntologyVersion, def engine.Definition) ([]engine.Source, error) {
	if version.GenerationID == nil {
		return nil, permanent("the version has no generation to name its tables", nil)
	}
	gen, err := r.db.GetOntologyGeneration(ctx, job.OntologyID, *version.GenerationID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return nil, permanent("the version's generation is gone", err)
	}
	if err != nil {
		return nil, retry("could not read the synced data; Helix will retry", err)
	}
	mapped, err := model.MappedSources(def.MappingsTOML)
	if err != nil {
		return nil, permanent("the version's mappings can't be read", err)
	}
	files, err := r.documentTables(ctx, job, version, mapped, gen)
	if err != nil {
		return nil, err
	}
	// The first attempt pins the snapshots it reads, so a sync that lands
	// before a retry can't change the data under the load.
	pin := func(pins []model.FoundryLoadSource) error {
		if err := r.db.SetFoundryGraphJobSources(ctx, job.ID, r.workerID, pins); errors.Is(err, foundrystore.ErrNotFound) {
			return &drafting.Failure{Message: "the load moved to another worker", Err: err}
		} else if err != nil {
			return &drafting.Failure{Message: "could not record the synced data the load reads; Helix will retry", Err: err}
		}
		return nil
	}
	tables, record := gen.Input.Tables, pin
	if job.Kind == model.FoundryGraphJobReload {
		// A reload reads exactly what it was queued with: the generation's
		// tables it pinned, and none it didn't (one no mapping reads that the
		// load holds no snapshot of), never a newest snapshot in their place.
		tables, record = reloadTables(gen.Input.Tables, job.Sources), nil
	}
	sources, pins, err := r.snapshots.Pinned(ctx, job.WorkspaceID, tables, files, mapped, job.Sources, record)
	var genFailure *drafting.Failure
	if errors.As(err, &genFailure) {
		var missing *engine.MissingSnapshotError
		if job.Kind == model.FoundryGraphJobReload && genFailure.Permanent && errors.As(err, &missing) {
			return nil, permanent(reloadSnapshotGone(missing), err)
		}
		return nil, &failure{Message: clip(genFailure.Message), Permanent: genFailure.Permanent, Err: genFailure.Err}
	}
	if err != nil {
		return nil, retry("could not read the synced data; Helix will retry", err)
	}
	job.Sources = pins
	return sources, nil
}

// serve binds the job's ontology's database and serves a proxy to it for the
// attempt. Every kind of job writes the database, so with
// foundry.graph.load_rate_limit set it first lifts the database's rate limit
// for the attempt (boost). The stop it returns closes the proxy, then lowers
// the limit again; the caller runs it however the attempt ends. The proxy
// lives as long as the attempt: a lease that may lapse ends ctx, and with it
// every write. A query the gateway turns away before running it is sent
// again for up to a third of the agent's Helix timeout, which leaves the
// rest to the query itself. The attempt keeps the proxy, which says once it
// ends whether a database still starting turned it away (attempt.starting).
func (r *runner) serve(ctx context.Context, job *model.FoundryGraphJob, a *attempt) (graphproxy.Binding, engine.HelixTarget, func(), error) {
	binding, err := graphproxy.Bind(ctx, r.db, r.dbs, job.WorkspaceID, job.OntologyID, job.Kind)
	switch code := status.Code(err); {
	case err == nil:
	case code == codes.NotFound:
		return binding, engine.HelixTarget{}, nil, permanent(status.Convert(err).Message(), err)
	case code == codes.FailedPrecondition:
		// Paused queries or a cluster mid-change: either can lift before the attempts run out.
		return binding, engine.HelixTarget{}, nil, retry(status.Convert(err).Message(), err)
	default:
		return binding, engine.HelixTarget{}, nil, retry("the ontology's database can't be reached; Helix will retry", err)
	}
	release := func() {}
	if r.cfg.Foundry.Graph.LoadRateLimit.Enabled() {
		boostStart := r.now()
		release, err = r.boost(ctx, job, binding.TenantID)
		r.timeStep("boost", boostStart)
		if err != nil {
			return binding, engine.HelixTarget{}, nil, err
		}
	}
	helixTimeout := time.Duration(r.cfg.Foundry.Graph.HelixTimeoutSecs) * time.Second
	proxy, err := graphproxy.Serve(ctx, binding, r.gateway, func(ctx context.Context) error {
		_, err := graphproxy.Bind(ctx, r.db, r.dbs, job.WorkspaceID, job.OntologyID, job.Kind)
		return err
	}, helixTimeout/3)
	if err != nil {
		release()
		return binding, engine.HelixTarget{}, nil, retry("the database proxy could not start; Helix will retry", err)
	}
	a.proxy, a.ontologyCreated, a.endpoint = proxy, binding.CreatedAt, binding.Endpoint
	stop := func() {
		_ = proxy.Close() // best-effort: the next attempt has its own
		release()         // after the proxy closes: no write of the attempt outlives its boost
	}
	return binding, engine.HelixTarget{
		URL: proxy.URL(), Token: proxy.Token(), MaxRequestBytes: graphproxy.MaxRequestBytes,
		TimeoutSecs: uint64(r.cfg.Foundry.Graph.HelixTimeoutSecs),
	}, stop, nil
}

// documentTables are the table files the version's generation recorded that
// are still uploaded, read and in the version's sets, which the load reads
// as tables. A file its mappings read (mapped, model.MappedSources) that is
// gone fails the load for good: the version maps a table that is no longer
// there, until it is revised.
func (r *runner) documentTables(ctx context.Context, job *model.FoundryGraphJob, version *model.OntologyVersion, mapped []string,
	gen *model.OntologyGeneration) ([]engine.DocumentTable, error) {
	if len(gen.Input.Documents) == 0 {
		return nil, nil
	}
	scope, err := r.db.GetOntologyVersionScope(ctx, job.OntologyID, version.ID)
	if err != nil {
		return nil, retry("could not read the version's document sets; Helix will retry", err)
	}
	files, gone, err := engine.ResolveDocumentTables(ctx, r.db, job.WorkspaceID, gen.Input.Documents, scope)
	if err != nil {
		return nil, retry("could not read the version's files; Helix will retry", err)
	}
	for _, g := range gone {
		if slices.Contains(mapped, g.ID) {
			return nil, permanent(clip(engine.GoneFileWords(g.Name)), nil)
		}
	}
	return files, nil
}
