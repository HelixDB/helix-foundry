package foundrygraphworker

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"

	"github.com/helixdb/helix-foundry/backend/internal/graphproxy"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// resend sends the engine what the job's load owes it again. The documents
// the load owes a resend (ListFoundryLoadResends) go to Extract, each with
// the load's decisions of it and no artifact, with nothing to spend: the
// load holds them, so the engine commits none again and takes none out.
// Since contract 4.17.0 it writes what each release names from the load's
// held review, its statement at its place with its score, and asks no
// model, whatever prompt or model the load was built under; each document's
// event says what became of every decision (recordDocument). So a person's
// approval of a held claim is a fact of the load within one job, at no model
// cost, and the document is never out of the load.
//
// They go in one Extract where one takes them. A mass of approvals, as the
// first carry after a deploy or a large Approve all brings, may be past what
// one request takes in decisions or bytes (failure.TooLarge): its documents
// then go in halves, in the load's order, each split again while it is too
// large, so no approval fails for the company it keeps. A single document
// too large for an Extract is not sent: its approvals are refused as
// too_large, and the resend goes on with the rest.
//
// A document the engine sends no event for, though the run ended, would
// have needed a model call the run has no money for, so the run ended
// budget_exhausted: its approvals are refused as not_replayed, as a new
// load is what applies them. Through contract 4.16.0 that was a document
// whose saved extraction didn't replay (the models or the engine's prompts
// changed since); since 4.17.0 a document the load holds needs none. A
// document the load holds with other text than it sends ends failed, and
// the engine refuses its releases as document_changed (contract 4.17.0):
// only a new load reads the new text. One the load can no
// longer send refuses them as document_gone (deleted, out of the load, or
// its text gone) or as document_unread (the load holds it, but no extraction
// of it to replay), one the engine failed as document_failed, one too large
// to send as too_large. Each ends its request, so a job never sends a
// document twice for one request, and one owed again while the job ran stays
// owed for the job that follows (EndFoundryLoadResend). A run that stops
// ends nothing it hadn't heard of, and the retry sends those again: the
// engine writes a release once, and a decision sent again finds no review
// (model.FoundryDecisionApplied.After).
//
// A document owed for a name (model.FoundryResendName: a resolve settled
// since its commit, of it or, as an alias, of a name its reviews ask about)
// goes with its saved model work, still with nothing to spend: the engine
// settles the name by replaying the commit's calls (contract 4.22.0), and
// says what became of each resolve of the document in its event's names,
// recorded on the load's copy (store recordFoundryNameOutcomes). Under a
// load read before prompt 9 the saved work lacks calls settling asks, so the
// names read not_replayed and the next load applies them. A document owed
// for several reasons goes once, and each request ends; one the engine sent
// no event for refuses each request's decisions, a name's its resolves. An
// alias carried to the load from another time (store carryFoundryResolves)
// owes, before anything owed is read, the documents of this load whose
// reviews ask about its name (oweAskingDocuments), which go the same way;
// until it has, its own document's name is not listed as owed. A name whose
// read fails waits, the rest is sent, and then the attempt is retried.
//
// The load's own decisions (model.FoundryResendDecisions) are owed when a
// person chose a value of a property or took a choice back. Every Extract
// carries all of the load's value decisions, and the engine sets each one's
// value and withdraws those it is no longer sent, before it reads any
// document: so the Extracts above answer that request too, and when none was
// sent (no document is owed, or none could be sent: each was gone, unread or
// too large), one of no documents does. If that one is too large, the value
// decisions alone are more than an Extract takes, and the job fails. The
// request is read before the first
// Extract and ended after one succeeds, and ends only if no decision changed
// meanwhile (EndFoundryLoadResend), so every value decision it marks applied
// was in an Extract that ended. That is all the job knows of one: the engine
// reports nothing of a value decision.
//
// Every reason so far spends nothing (model.FoundryResendApproval,
// model.FoundryResendDecisions). A reason that may spend, as a backfill of
// documents whose model calls a new version changes, passes its budget where
// this passes none.
func (r *runner) resend(ctx context.Context, job *model.FoundryGraphJob, def engine.Definition,
	binding graphproxy.Binding, target engine.HelixTarget, ontologyVersion model.LoadLabel, providers []string, a *attempt) error {
	if err := r.update(ctx, job, model.FoundryGraphJobDocuments, a); err != nil {
		return err
	}
	// What an alias carried to the load owes, before what is owed is read.
	unread, err := r.oweAskingDocuments(ctx, job, binding)
	if err != nil {
		return err
	}
	// Before the documents, and so before any Extract reads the decisions.
	decisions, err := r.db.FoundryLoadDecisionsOwed(ctx, job.LoadID)
	if err != nil {
		return retry("could not read what the load owes; Helix will retry", err)
	}
	owed, err := r.db.ListFoundryLoadResends(ctx, job.LoadID)
	if err != nil {
		return retry("could not list the documents to send again; Helix will retry", err)
	}
	// unsaid is a document an Extract carried to a run that reached its
	// documents and said nothing of its withdraws: they wait, unconfirmed
	// (model.FoundryResendEnd.Unsaid).
	end := func(o *model.FoundryLoadResend, refused string, unsaid bool) error {
		err := r.db.EndFoundryLoadResend(ctx, job.ID, r.workerID, model.FoundryResendEnd{
			DocumentID: o.DocumentID, Reason: o.Reason, Requests: o.Requests, Refused: refused, Unsaid: unsaid,
		})
		if errors.Is(err, foundrystore.ErrNotFound) {
			return retry("the job's lease was lost", err)
		}
		if err != nil {
			return retry("could not record a document sent again; Helix will retry", err)
		}
		if refused != "" {
			resendsRefused.WithLabelValues(refused).Inc()
			log.From(ctx).Warn("graph job: a document's approvals were not applied", "job", job.ID, "document", o.DocumentID, "reason", refused)
		}
		return nil
	}
	a.resends, a.resendFailed = map[string][]*model.FoundryLoadResend{}, map[string]bool{}
	// endAll ends every request of a document, each refused as refused.
	endAll := func(doc, refused string, unsaid bool) error {
		for _, o := range a.resends[doc] {
			// A name's request says nothing of withdraws; with no event of its
			// document, no word came of its resolves.
			why, unsaidHere := refused, unsaid
			if o.Reason == model.FoundryResendName {
				unsaidHere = false
				if refused == model.FoundryReleaseNotReplayed {
					why = model.FoundryNameNoWord
				}
			}
			if err := end(o, why, unsaidHere); err != nil {
				return err
			}
		}
		delete(a.resends, doc)
		return nil
	}
	// named are the documents owed for a name, which go with their saved
	// model work: the engine settles the name by replaying it.
	named := map[string]bool{}
	var docs []*model.FoundryDocument
	for _, o := range owed {
		if o.Document == nil {
			if err := end(o, cmp.Or(o.Unsendable, model.FoundryReleaseDocumentGone), false); err != nil {
				return err
			}
			continue
		}
		if a.resends[o.DocumentID] == nil {
			docs = append(docs, o.Document)
		}
		a.resends[o.DocumentID] = append(a.resends[o.DocumentID], o)
		named[o.DocumentID] = named[o.DocumentID] || o.Reason == model.FoundryResendName
	}
	var documents []engine.ExtractDocument
	if len(docs) > 0 {
		jobDir := filepath.Join(jobsDir, job.ID)
		if err := os.RemoveAll(filepath.Join(r.snapshots.WorkDir, jobDir)); err != nil {
			return retry("could not prepare the documents; Helix will retry", err)
		}
		defer func() { _ = os.RemoveAll(filepath.Join(r.snapshots.WorkDir, jobDir)) }() // best-effort: the next attempt starts afresh
		if documents, err = r.stage(ctx, job, jobDir, docs, func(doc string) bool { return named[doc] }, a); err != nil {
			return err
		}
	}
	staged := map[string]bool{}
	for _, d := range documents {
		staged[d.DocID] = true
	}
	// stage leaves out a document whose text is gone.
	for _, doc := range docs {
		if staged[doc.ID] {
			continue
		}
		if err := endAll(doc.ID, model.FoundryReleaseDocumentGone, false); err != nil {
			return err
		}
	}
	// sent counts the Extracts sent: each has its own request id and call.
	sent := 0
	var sendAll func(batch []engine.ExtractDocument) error
	sendAll = func(batch []engine.ExtractDocument) error {
		requestID, call := job.ID, "resend"
		if sent > 0 {
			n := strconv.Itoa(sent + 1)
			requestID, call = job.ID+":"+n, "resend:"+n
		}
		_, err := r.send(ctx, job, def, binding, target, ontologyVersion, requestID, call, batch, nil, 0, providers, a)
		var f *failure
		switch {
		case err == nil:
			sent++
			return nil
		case !errors.As(err, &f) || !f.TooLarge:
			return err
		case len(batch) > 1:
			if err := sendAll(batch[:len(batch)/2]); err != nil {
				return err
			}
			return sendAll(batch[len(batch)/2:])
		case len(batch) == 0:
			// The load's value decisions alone are past what an Extract
			// takes: there is no document to leave out, so the job fails, as
			// a load of them would, and they are left unconfirmed.
			return err
		}
		// One document no Extract takes: failing the job for it would leave
		// every document after it unsent, and their approvals unconfirmed.
		return endAll(batch[0].DocID, model.FoundryReleaseTooLarge, false)
	}
	if len(documents) > 0 {
		if err := sendAll(documents); err != nil {
			return err
		}
	}
	// Each run reached its end: what it sent no event for needed a model call.
	// The engine decided its withdraws before it read any document, and said
	// nothing of them: they wait, unconfirmed.
	for _, d := range documents {
		if _, waiting := a.resends[d.DocID]; !waiting {
			continue
		}
		refused := model.FoundryReleaseNotReplayed
		if a.resendFailed[d.DocID] {
			refused = model.FoundryReleaseDocumentFailed
		}
		if err := endAll(d.DocID, refused, true); err != nil {
			return err
		}
	}
	if decisions != nil {
		// JSON [], as the sweep's Extract of no documents sends.
		if sent == 0 {
			if err := sendAll([]engine.ExtractDocument{}); err != nil {
				return err
			}
		}
		if err := end(decisions, "", false); err != nil {
			return err
		}
	}
	// Then the documents a fill owes, bounded, under the fill's budget.
	if err := r.fill(ctx, job, def, binding, target, ontologyVersion, providers, a); err != nil {
		return err
	}
	// What else was owed went; a name whose read failed is read again.
	if unread != nil {
		return unread
	}
	return r.update(ctx, job, model.FoundryGraphJobFinishing, a)
}
