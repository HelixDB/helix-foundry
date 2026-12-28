package foundrygraphworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/helixdb/helix-foundry/backend/internal/graphproxy"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

// move sends the move in place the job's load owes, if any
// (model.FoundryResendMove, a suggestion's "Add this link"): one Extract of
// no documents and no decisions, with fold, which spends nothing, at
// the version the load moves to. The engine moves its marker if the change
// only adds (contract 4.33.0), and its fold event says what came of it, which
// RecordFoundryLoadMove records in one transaction with the load's and the
// job's version. moved reports the load, and job, records the new version
// now. The engine's move is idempotent: sent again after its event was lost,
// it finds the marker moved and says so.
//
// The fold names the version it moves from by the load's own label, its
// marker's, which is not the fill's from version's where set-current moved
// the load in place since the graph recorded it. Where that label is already
// the target's (the load's row records the target while the fill still
// moves, as ReconcileFoundryLoadMarker leaves it after an attempt moved the
// marker and ended before its record), the fold names the fill's own from
// version, as it did before: the engine refuses a from_version equal to
// ontology_version before it reads the marker, and with the fill's it finds
// the marker at the target and says moved, with the links.
func (r *runner) move(ctx context.Context, job *model.FoundryGraphJob, binding graphproxy.Binding, target engine.HelixTarget,
	providers []string, a *attempt) (moved bool, err error) {
	fill, err := r.db.FoundryLoadMoveOwed(ctx, job.LoadID)
	if err != nil {
		return false, retry("could not read the load's move; Helix will retry", err)
	}
	if fill == nil {
		return false, nil
	}
	read := func(id string) (*model.OntologyVersion, engine.Definition, error) {
		var def engine.Definition
		v, err := r.db.GetOntologyVersion(ctx, job.OntologyID, id)
		if errors.Is(err, foundrystore.ErrNotFound) {
			return nil, def, permanent("a version of the load's move is gone", err)
		}
		if err != nil {
			return nil, def, retry("could not read the load's move; Helix will retry", err)
		}
		if err := json.Unmarshal(v.Definition, &def); err != nil || v.Format != model.OntologyFormatAgentBundle {
			return nil, def, permanent("a version of the load's move is not an ontology agent draft", err)
		}
		return v, def, nil
	}
	from, fromDef, err := read(fill.FromVersionID)
	if err != nil {
		return false, err
	}
	to, toDef, err := read(fill.ToVersionID)
	if err != nil {
		return false, err
	}
	resolved, err := r.ai.ResolveServed(ctx, job.WorkspaceID, providers)
	if err != nil {
		c := ai.ResolveFailure(err).Logged(ctx, err)
		return false, &failure{Message: c.Message, Permanent: c.Permanent, Err: err}
	}
	fromLabel, err := r.loadLabel(ctx, job)
	if err != nil {
		return false, err
	}
	if fromLabel == to.LoadLabel() {
		fromLabel = from.LoadLabel()
	}
	body, err := json.Marshal(engine.ExtractRequest{
		RequestID: job.ID + ":move", Database: binding.TenantID, Load: job.LoadID, OntologyTOML: toDef.OntologyTOML,
		OntologyVersion: to.LoadLabel(), MappingsTOML: toDef.MappingsTOML, Helix: target, Documents: []engine.ExtractDocument{},
		// A move in place does nothing else (contract 4.33.0): no decision goes
		// with it, so none is applied that this call wouldn't record.
		Limits: engine.ExtractLimits{
			MaxUSD: 0, DocumentsInFlight: uint64(r.cfg.Foundry.Graph.DocumentsInFlight), MaxTextBytes: uint64(r.cfg.Foundry.Documents.MaxBytes),
		},
		Models: resolved.Extract(),
		Fold: &engine.ExtractFold{
			FromVersion: fromLabel, FromOntologyTOML: fromDef.OntologyTOML, FromMappingsTOML: fromDef.MappingsTOML,
		},
	})
	if err != nil {
		return false, fmt.Errorf("encode the move's extract request: %w", err)
	}
	var folded *engine.FoldEvent
	a.sentExtract, a.moveSent = true, true
	streamed := false
	raw, err := r.agent.Extract(ctx, body, resolved.Key, func(e json.RawMessage) error {
		streamed = true
		if name, _ := engine.EventName(e); name == "fold" {
			folded = &engine.FoldEvent{}
			if err := json.Unmarshal(e, folded); err != nil {
				return permanent("the ontology agent's word on the move can't be read", err)
			}
		}
		return nil
	})
	if err != nil {
		return false, callFailure("move the load to its new version", err, streamed)
	}
	a.results["move"] = raw
	if folded == nil {
		result, err := engine.DecodeExtractResult(raw)
		if err == nil && result.Status == engine.ExtractLoadUnknown {
			return false, permanent("the database does not hold this load, or it is being deleted; make another load current or start a new one", nil)
		}
		return false, retry("the ontology agent said nothing of the load's move; Helix will retry", err)
	}
	var outcome model.FoundryFoldOutcome
	switch folded.Outcome.Kind {
	case engine.FoldMoved:
		outcome = model.FoundryFoldOutcome{State: model.FoundryFillMoved, LinksAdded: folded.Outcome.LinksAdded}
	case engine.FoldNotAdditive:
		outcome = model.FoundryFoldOutcome{State: model.FoundryFillNeedsLoad, Why: folded.Outcome.Why}
	case engine.FoldMarkerElsewhere:
		// A move Foundry recorded and whose row never followed its marker:
		// put right, the job tries again at that version.
		switch reconciled, err := r.db.ReconcileFoundryLoadMarker(ctx, job.LoadID, folded.Outcome.Version); {
		case err != nil:
			return false, retry("could not read the load's version; Helix will retry", err)
		case reconciled:
			return false, retry(fmt.Sprintf("the load moved to %s in place; Helix will retry at it", folded.Outcome.Version), nil)
		}
		outcome = model.FoundryFoldOutcome{State: model.FoundryFillNeedsLoad,
			Why: []model.FoundryFoldWhy{{Kind: engine.FoldMarkerElsewhere, Item: folded.Outcome.Version}}}
	default:
		return false, retry("the ontology agent's word on the load's move can't be read; Helix will retry",
			fmt.Errorf("fold outcome %q", folded.Outcome.Kind))
	}
	switch err := r.db.RecordFoundryLoadMove(ctx, job.ID, r.workerID, fill, outcome); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return false, retry("the job's lease was lost", err)
	case err != nil:
		return false, retry("could not record the load's move; Helix will retry", err)
	}
	log.From(ctx).Info("graph job: a move in place", "job", job.ID, "load", job.LoadID, "from", fromLabel, "to", to.LoadLabel(),
		"outcome", folded.Outcome.Kind, "links", folded.Outcome.LinksAdded)
	if outcome.State != model.FoundryFillMoved {
		return false, nil
	}
	job.VersionID = fill.ToVersionID
	return true, nil
}

// carriedAliasesPerJob is the most aliases carried to a load whose asking
// documents one resend job owes (oweAskingDocuments), and
// askingDocumentsPerJob how many documents it owes them before it stops
// reading names: each document it owes is sent with its saved work, so a
// load that became current with many is worked through by job after job,
// each queued as the last ends (their documents' requests stay owed), rather
// than holding one job back for all of them. Each name's read is one lookup
// of the engine's index of reviews by name (contract 4.24.0), and owes every
// document that asks, so a job owes at most askingDocumentsPerJob - 1 plus
// one name's documents.
const (
	carriedAliasesPerJob  = 100
	askingDocumentsPerJob = 10000
)

// oweAskingDocuments owes the job's load, for a name
// (model.FoundryResendName), the documents whose reviews ask about the name
// of each alias carried to it (store ListFoundryCarriedAliases: a resolve
// that chose an entity, saved while another load was current), at most
// carriedAliasesPerJob of them and until askingDocumentsPerJob are owed, as
// store.SettleFoundryReviews owes them for one settled against the load; the
// store, in its transaction, has no Helix to read them from. One read of the
// load's reviews a type and name (engine.AskingQuery, the read the
// API makes, one lookup of the engine's index of reviews by name), every
// document that asks. They are owed under the ontology's lock while the load
// is current (store OweFoundryAskingResends), so the documents are this
// load's and the job reads them next, with the aliases' own documents; with
// the load no longer current none is owed, and the aliases wait, their
// documents' names held back, until a resend of the load owes them when it
// is current again.
// Owing a document again is harmless: a send whose reviews no longer ask
// about the name writes nothing (not_asked).
//
// A read that fails (an error, a status other than 200, an answer it can't
// read) leaves its aliases carried and their documents held back, and reads
// no other name: each goes to the same graph, and would fail the same way.
// The job goes on and sends what else is owed, so approvals and values never
// wait on a name's read, and unread says the attempt is retried once it has
// (Task.outcome's backoff); the store's failFoundryResends leaves an alias
// still unread when the attempts run out, for the next resend of the load.
// err is a failure of the store's, which retries the attempt at once.
func (r *runner) oweAskingDocuments(ctx context.Context, job *model.FoundryGraphJob, binding graphproxy.Binding) (unread, err error) {
	carried, err := r.db.ListFoundryCarriedAliases(ctx, job.LoadID, carriedAliasesPerJob)
	if err != nil {
		return nil, retry("could not read the names carried to the load; Helix will retry", err)
	}
	// The copies of each name, in the order first read.
	var names [][2]string
	copies := map[[2]string][]string{}
	for _, d := range carried {
		name := [2]string{d.Type, *d.NormName}
		if copies[name] == nil {
			names = append(names, name)
		}
		copies[name] = append(copies[name], d.ID)
	}
	owedDocuments := 0
	for _, name := range names {
		if owedDocuments >= askingDocumentsPerJob {
			log.From(ctx).Info("graph job: the names carried to the load owe more documents than a job sends; the rest wait for the next",
				"job", job.ID, "documents", owedDocuments)
			return nil, nil
		}
		body, err := engine.AskingQuery(job.LoadID, name[0], name[1])
		if err != nil {
			return nil, permanent("could not build the read of a name's reviews", err)
		}
		resp, err := r.gateway.Query(ctx, binding.Endpoint, binding.TenantID, body, nil)
		if err == nil && resp.StatusCode != 200 {
			err = fmt.Errorf("the database answered %d", resp.StatusCode)
		}
		var docs []string
		var past bool
		if err == nil {
			docs, past, err = engine.AskingDocuments(resp.Body)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, retry("the attempt stopped while reading a name's reviews", ctx.Err())
			}
			log.From(ctx).Warn("graph job: could not read which documents ask about a carried name; it waits, and the rest go",
				"job", job.ID, "aliases", len(carried), "err", err)
			return retry("could not read which documents ask about a name; Helix will retry", err), nil
		}
		if past {
			log.From(ctx).Warn("graph job: a carried name has more reviews in the load than one read returns; the rest of its documents wait for the next load",
				"job", job.ID, "documents", len(docs), "reviews", engine.AskingReviewsMax)
		}
		owed, err := r.db.OweFoundryAskingResends(ctx, job, r.workerID, copies[name], docs)
		if errors.Is(err, foundrystore.ErrNotFound) {
			return nil, retry("the job's lease was lost", err)
		}
		if err != nil {
			return nil, retry("could not owe the documents that ask about a name; Helix will retry", err)
		}
		if !owed {
			log.From(ctx).Info("graph job: the load is no longer current; its carried names wait until it is", "job", job.ID)
			return nil, nil
		}
		owedDocuments += len(docs)
	}
	return nil, nil
}
