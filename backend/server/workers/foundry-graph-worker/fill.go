package foundrygraphworker

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/helixdb/helix-foundry/backend/internal/graphproxy"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

// fill sends the documents the load's applying fill owes
// (model.FoundryResendLink, a suggestion's "Add this link" after its move in
// place), with their saved work, the suggestion's link to fill and its
// spellings, whose reviews the fill takes (contract 4.33.0): each document
// is asked that link alone, of those the move added, and written as a later
// transaction of it. Off (foundry.heal.add_in_place), the binary is the
// rollback floor and sends none: it pauses the fill for
// model.FoundryFillOffPause instead, so its rows queue no job meanwhile and
// no job's end queues another that fills nothing. At most model.FoundryFillDocsPerJob a job,
// model.FoundryFillDocsPerExtract an Extract, for model.FoundryFillJobWall:
// what is left stays owed, and the job's end queues the next resend behind
// whatever else is due. Each Extract's budget is fillBudget's; one the fill
// can't afford stops the fill (cap reached) or pauses it (the ontology's
// day, or the workspace's month or AI, spent), its documents still owed. A
// document that can't be sent ends refused; each that ends is recorded by
// recordFill.
func (r *runner) fill(ctx context.Context, job *model.FoundryGraphJob, def engine.Definition, binding graphproxy.Binding,
	target engine.HelixTarget, ontologyVersion model.LoadLabel, providers []string, a *attempt) error {
	fill, err := r.db.FoundryFillApplying(ctx, job.LoadID)
	if err != nil {
		return retry("could not read the load's fill; Helix will retry", err)
	}
	if fill == nil || fill.PausedUntil != nil && fill.PausedUntil.After(r.now()) {
		return nil
	}
	if !r.cfg.Foundry.Heal.AddInPlace {
		// Its rows would stay owed, and each job's end queue another that
		// sends none of them: paused, they queue none.
		err := r.db.PauseFoundryFill(ctx, job.ID, r.workerID, job.LoadID, fill.ID, r.now().Add(model.FoundryFillOffPause))
		if errors.Is(err, foundrystore.ErrNotFound) {
			return retry("the job's lease was lost", err)
		}
		if err != nil {
			return retry("could not pause the load's fill; Helix will retry", err)
		}
		return nil
	}
	if fill.Link == "" || len(fill.Spellings) == 0 || !slices.Contains(fill.LinksAdded, fill.Link) {
		err := r.db.StopFoundryFill(ctx, job.ID, r.workerID, job.LoadID, fill.ID, model.FoundryFillFindingGone)
		if errors.Is(err, foundrystore.ErrNotFound) {
			return retry("the job's lease was lost", err)
		}
		if err != nil {
			return retry("could not record the fill's end; Helix will retry", err)
		}
		return nil
	}
	owed, err := r.db.ListFoundryLinkResends(ctx, job.LoadID, model.FoundryFillDocsPerJob)
	if err != nil {
		return retry("could not list the documents to fill; Helix will retry", err)
	}
	if len(owed) == 0 {
		return nil
	}
	jobDir := filepath.Join(jobsDir, job.ID, "fill")
	if err := os.RemoveAll(filepath.Join(r.snapshots.WorkDir, jobDir)); err != nil {
		return retry("could not prepare the documents; Helix will retry", err)
	}
	defer func() { _ = os.RemoveAll(filepath.Join(r.snapshots.WorkDir, jobDir)) }() // best-effort: the next attempt starts afresh
	ended := func(o *model.FoundryLoadResend, reason string) error {
		err := r.db.EndFoundryFillDocument(ctx, job.ID, r.workerID, fill.ID, o.DocumentID, o.Requests, reason)
		if errors.Is(err, foundrystore.ErrNotFound) {
			return retry("the job's lease was lost", err)
		}
		if err != nil {
			return retry("could not record a document filled; Helix will retry", err)
		}
		return nil
	}
	a.fills, a.filled, a.fillID = map[string]*model.FoundryLoadResend{}, map[string]engine.FilledEvent{}, fill.ID
	started := r.now()
	for n, chunk := 1, owed; len(chunk) > 0 && r.now().Sub(started) < model.FoundryFillJobWall; n++ {
		part := chunk[:min(len(chunk), model.FoundryFillDocsPerExtract)]
		chunk = chunk[len(part):]
		maxUSD, bound, err := r.fillBudget(ctx, job, fill.ID, a)
		if err != nil || bound == fillStopped {
			return err
		}
		var docs []*model.FoundryDocument
		for _, o := range part {
			if o.Document == nil {
				if err := ended(o, o.Unsendable); err != nil {
					return err
				}
				continue
			}
			docs = append(docs, o.Document)
			a.fills[o.DocumentID] = o
		}
		if len(docs) == 0 {
			continue
		}
		documents, err := r.stage(ctx, job, filepath.Join(jobDir, strconv.Itoa(n)), docs, everyDocument, a)
		if err != nil {
			return err
		}
		staged := map[string]bool{}
		for i := range documents {
			documents[i].Fill, documents[i].FillSpellings = []string{fill.Link}, fill.Spellings
			staged[documents[i].DocID] = true
		}
		// stage leaves out a document whose text is gone.
		for _, d := range docs {
			if !staged[d.ID] {
				if err := ended(a.fills[d.ID], model.FoundryReleaseDocumentGone); err != nil {
					return err
				}
				delete(a.fills, d.ID)
			}
		}
		if len(documents) == 0 {
			continue
		}
		exhausted, err := r.send(ctx, job, def, binding, target, ontologyVersion, job.ID+":fill:"+strconv.Itoa(n), "fill:"+strconv.Itoa(n),
			documents, nil, maxUSD, providers, a)
		a.letGo()
		var f *failure
		if errors.As(err, &f) && f.Allowance {
			// Paused, so no job follows another that fills nothing; it goes on
			// as soon as the workspace has more AI (QueueFoundryAllowanceWake).
			a.fillAwaits = true
			return r.fillSpent(ctx, job, fill.ID, fillDay)
		}
		if err != nil {
			return err
		}
		if exhausted {
			// A document needed more than the budget left: what bound it
			// says whether the fill stops (its own cap), pauses (the day's),
			// or goes on in the next job (the job's), so no job follows
			// another that can afford nothing.
			return r.fillSpent(ctx, job, fill.ID, bound)
		}
	}
	return nil
}

// fillBound is which cap bounds a fill's next Extract (fillBudget).
type fillBound int

const (
	// fillStopped: none is left; the fill stopped or paused already.
	fillStopped fillBound = iota
	// fillOwn: the fill's own cap.
	fillOwn
	// fillDay: the ontology's fills' day.
	fillDay
	// fillJob: the job's, or the workspace's month, as budget gives it.
	fillJob
)

// fillBudget is what the next Extract of the load's fill fillID may spend,
// and which cap bounds it: none once another fill applies, or none (a
// dismissal, a stop, another load made current), so a job never carries a
// fill's documents into the next fill's budget. Else the least of what the fill's cap leaves
// (model.FoundryFillCapUSD), what the ontology's fills may still spend
// today (model.FoundryFillDailyCapUSD, its resend jobs' spend over 24 hours,
// this one's so far; no bound once the workspace's AI allowance decides), and the job's and the workspace's month caps
// (budget). A fill that can't go on now is fillStopped: past its cap it
// stops (model.FoundryFillCapReached), its documents no longer owed; past
// the day's, or the month's, it pauses until a day later, still owed, and
// the heal worker resumes it.
func (r *runner) fillBudget(ctx context.Context, job *model.FoundryGraphJob, fillID string, a *attempt) (maxUSD float64, bound fillBound,
	err error) {
	fill, err := r.db.FoundryFillApplying(ctx, job.LoadID)
	if err != nil {
		return 0, fillStopped, retry("could not read the load's fill; Helix will retry", err)
	}
	if fill == nil || fill.ID != fillID {
		return 0, fillStopped, nil
	}
	fillLeft := fill.CapUSD - fill.SpentUSD
	if fillLeft <= 0 {
		return 0, fillStopped, r.fillSpent(ctx, job, fillID, fillOwn)
	}
	day, err := r.db.SumFoundryFillSpend(ctx, job.OntologyID, r.now().Add(-24*time.Hour))
	if err != nil {
		return 0, fillStopped, retry("could not read the day's spend; Helix will retry", err)
	}
	// The job's row counts what its documents spent as each is recorded
	// (store.RecordFoundryFillDocument), this attempt's included.
	dayLeft := model.FoundryFillDailyCapUSD - float64(day)/1e6
	if r.cfg.Billing.AllowanceDecides(r.now()) {
		dayLeft = math.Inf(1)
	}
	jobLeft, spent, err := r.budget(ctx, job, a)
	if err != nil {
		return 0, fillStopped, err
	}
	if dayLeft <= 0 || spent != nil {
		return 0, fillStopped, r.fillSpent(ctx, job, fillID, fillDay)
	}
	switch least := min(fillLeft, dayLeft, jobLeft); least {
	case fillLeft:
		return least, fillOwn, nil
	case dayLeft:
		return least, fillDay, nil
	default:
		return least, fillJob, nil
	}
}

// fillSpent ends what the load's fill fillID may do now, bound spent: its own cap
// stops it (model.FoundryFillCapReached), its documents no longer owed; the
// day's, or the workspace's month, pauses it a day, still owed; the job's
// leaves it to the next job, which has its own.
func (r *runner) fillSpent(ctx context.Context, job *model.FoundryGraphJob, fillID string, bound fillBound) error {
	var err error
	switch bound {
	case fillOwn:
		err = r.db.StopFoundryFill(ctx, job.ID, r.workerID, job.LoadID, fillID, model.FoundryFillCapReached)
		log.From(ctx).Info("graph job: a fill spent its cap", "job", job.ID, "load", job.LoadID)
	case fillDay:
		err = r.db.PauseFoundryFill(ctx, job.ID, r.workerID, job.LoadID, fillID, r.now().Add(24*time.Hour))
		log.From(ctx).Info("graph job: a fill paused for a day", "job", job.ID, "load", job.LoadID)
	default:
		return nil
	}
	if errors.Is(err, foundrystore.ErrNotFound) {
		return retry("the job's lease was lost", err)
	}
	if err != nil {
		return retry("could not record the fill's budget; Helix will retry", err)
	}
	return nil
}

// recordFill records what the engine said of a document it was sent to be
// filled (its "filled" event, then its "document" event), with what it
// spent, which ends its request (store.RecordFoundryFillDocument). One the
// engine failed for its model stays owed, and the attempt ends: a failure
// the workspace's own provider gives every document stops the job as for
// any, another is retried with the job's backoff; a job that fails for good
// backs the fill off (store failFoundryFill), so a model that keeps failing
// never sends job after job. One that ended with no "filled" event, or
// failed otherwise, ends refused.
func (r *runner) recordFill(ctx context.Context, job *model.FoundryGraphJob, event engine.DocumentEvent, o *model.FoundryLoadResend,
	resolved ai.Resolved, a *attempt) error {
	delete(a.fills, event.DocID)
	a.progress.DocumentsDone++
	a.spent += int64(event.Usage.USDMicros)
	u := event.Usage
	if f := event.Outcome.ModelFailure; f != "" {
		// What its calls spent before the failure is paid: the job's, the
		// fill's and the month's, so failures never spend past a cap unseen.
		spent := model.FoundryFillDocument{FillID: a.fillID, DocumentID: event.DocID, Requests: o.Requests, USDMicros: int64(u.USDMicros),
			InputTokens: int64(u.InputTokens), OutputTokens: int64(u.OutputTokens)}
		switch err := r.db.SpendFoundryFillDocument(ctx, job.ID, r.workerID, spent); {
		case errors.Is(err, foundrystore.ErrNotFound):
			return retry("the job's lease was lost", err)
		case err != nil:
			return retry("could not record a document's spend; Helix will retry", err)
		}
		cause := fmt.Errorf("document %s: the model failed: %s", event.DocID, f)
		c, stop := ai.DocumentFailure(resolved, f)
		if stop {
			return &failure{Model: true, Message: c.Message, Err: cause}
		}
		return retry(c.Message, cause)
	}
	d := model.FoundryFillDocument{FillID: a.fillID, DocumentID: event.DocID, Requests: o.Requests, USDMicros: int64(u.USDMicros),
		InputTokens: int64(u.InputTokens), OutputTokens: int64(u.OutputTokens), Outcome: engine.FillRefused,
		Reason: model.FoundryReleaseUnanswered}
	if filled, ok := a.filled[event.DocID]; ok && event.Outcome.Kind != engine.OutcomeFailed {
		d.Outcome, d.Reason, d.Facts, d.Held, d.ReviewsTaken = filled.Outcome.Kind, filled.Outcome.Reason, filled.Facts, filled.Held,
			filled.ReviewsTaken
	} else if event.Outcome.Kind == engine.OutcomeFailed {
		d.Reason = model.FoundryReleaseDocumentFailed
	}
	fillOutcomes.WithLabelValues(d.Outcome, d.Reason).Inc()
	p := event.Usage.Phases
	log.From(ctx).Info("graph job: a document filled", "job", job.ID, "document", event.DocID, "outcome", d.Outcome, "reason", d.Reason,
		"facts", d.Facts, "held", d.Held, "reviews_taken", d.ReviewsTaken, "usd_micros", d.USDMicros,
		"entity_calls", p.Entity.Calls, "link_calls", p.Link.Calls, "verify_calls", p.Verify.Calls,
		"replayed", p.Entity.Replayed+p.Link.Replayed+p.Verify.Replayed+p.Adjudicate.Replayed)
	err := r.db.RecordFoundryFillDocument(ctx, job.ID, r.workerID, d)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return retry("the job's lease was lost", err)
	}
	if err != nil {
		return retry("could not record a document filled; Helix will retry", err)
	}
	return r.update(ctx, job, model.FoundryGraphJobDocuments, a)
}
