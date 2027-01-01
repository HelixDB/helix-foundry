package foundrygraphworker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/helixdb/helix-foundry/backend/internal/graphproxy"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
)

// monthGrants is what the Extracts this process runs hold of each
// workspace's month, in millionths of a dollar. An Extract is granted what
// it may spend only once the month, less what the others hold, covers all of
// it, and otherwise waits for one to give its grant back: loads at once (a
// local install's slots all run its one workspace's) never spend past the
// month together, and none stops short for money another holds and doesn't
// spend. A grant still counts what its Extract has recorded of it, so the
// wait is conservative. It is per process: a workspace whose loads run on
// several workers at once can pass its month, by what each but one of them was
// granted. Its zero value holds none.
type monthGrants struct {
	mu   sync.Mutex
	held map[string]int64
	// released is closed, and replaced, whenever a grant is given back.
	released chan struct{}
}

// take grants want of workspace ws's month, of which left is unspent, when
// what the others hold leaves room for it: release gives it back, once. Else
// release is nil and released closes when another grant is given back.
func (m *monthGrants) take(ws string, want, left int64) (release func(), released <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.released == nil {
		m.released = make(chan struct{})
	}
	if m.held[ws] > left-want {
		return nil, m.released
	}
	if m.held == nil {
		m.held = map[string]int64{}
	}
	m.held[ws] += want
	var once sync.Once
	return func() {
		once.Do(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.held[ws] -= want; m.held[ws] == 0 {
				delete(m.held, ws)
			}
			close(m.released)
			m.released = make(chan struct{})
		})
	}, nil
}

// reachedBudget ends a run the job's or the month's budget stopped.
const reachedBudget = "the load reached its budget; documents it did not finish wait for the next load"

// allowanceSet is one set's pending documents, newest first, which a job no
// person started extracts within the set's allowance: what such work may
// spend this UTC month on the set, and on its workspace's sets of its
// connector's kind together.
type allowanceSet struct {
	id        string
	allowance model.FoundrySetAllowance
	docs      []*model.FoundryDocument
}

// extract sends the documents the job's load waits for to Extract, each
// with every artifact saved for it (run, step 5). A job no person started
// splits them (partition): the rest go first, in one Extract under the
// job's and the month's budget (budget); then each set with an allowance,
// in an Extract of its own. Just before a set's Extract its spend is read
// again: with nothing left of its allowance or of its workspace's
// (model.FoundryDocumentSetSpend.Left), its documents are held, never
// downloaded or recorded (helix_foundry_graph_documents_held_total);
// otherwise the Extract spends at most the least of what the budget leaves
// after what the attempt recorded and what the allowance leaves, so a call
// overshoots it by at most the documents in flight. An Extract the
// allowance stops goes on to the next set; one the job's or the month's
// budget stops ends the run, as the first Extract's does. A held or stopped
// set then ends the job budget_exhausted, naming its source: ended
// succeeded with documents it never recorded, the job would be requeued at
// once (FinishFoundryGraphJob). Any budget stop, the allowance's, the
// job's or the month's, hands the sets it left unfinished to the job's
// outcome (HeldSets), so a refresh that held a source's pieces never
// replaces the load it refreshed with less of that source than it had. An
// attempt that owes the sweep and sent nothing sends an empty Extract,
// which spends nothing.
func (r *runner) extract(ctx context.Context, job *model.FoundryGraphJob, def engine.Definition,
	binding graphproxy.Binding, target engine.HelixTarget, ontologyVersion model.LoadLabel, providers []string, a *attempt) (err error) {
	if err := r.update(ctx, job, model.FoundryGraphJobDocuments, a); err != nil {
		return err
	}
	if a.withdraws, err = r.db.FoundryLoadWithdraws(ctx, job.OntologyID, job.LoadID); err != nil {
		return retry("could not read the load; Helix will retry", err)
	}
	pending, err := r.db.ListPendingFoundryDocuments(ctx, job.LoadID)
	if err != nil {
		return retry("could not list the documents; Helix will retry", err)
	}
	// A re-read Foundry queued on its own (store.QueueFoundryReread) sends
	// what a failure that passes left unread (ai.Rereads), and what no job
	// recorded: a document the model failed for good (too long, refused)
	// would be paid for again on every re-read, for nothing. The next job
	// anything else queues sends it.
	if job.ClientToken != nil && strings.HasPrefix(*job.ClientToken, model.FoundryRereadToken) && len(pending) > 0 {
		ids := make([]string, len(pending))
		for i, d := range pending {
			ids[i] = d.ID
		}
		rows, err := r.db.ListFoundryDocumentExtractions(ctx, job.LoadID, ids)
		if err != nil {
			return retry("could not read the documents' extractions; Helix will retry", err)
		}
		pending = slices.DeleteFunc(slices.Clone(pending), func(d *model.FoundryDocument) bool {
			e, ok := rows[d.ID]
			return ok && (e.Error == nil || e.Error.Code != model.FoundryExtractionModel ||
				!ai.Rereads(engine.ModelFailure(e.Error.ModelFailure)))
		})
	}
	// What a remap owes a read again (model.FoundryResendRemap) goes with
	// the rest, under the same budget: a document waiting anyway goes as it
	// is, any other as a replacement (replace: its id also in its Extract's
	// remove), which the engine places first and reads again in place.
	owed, err := r.db.ListFoundryRemapResends(ctx, job.ID, r.workerID)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return retry("the job's lease was lost", err)
	}
	if err != nil {
		return retry("could not list the documents to read again; Helix will retry", err)
	}
	replace := map[string]bool{}
	a.remaps = map[string]*model.FoundryLoadResend{}
	waiting := make(map[string]bool, len(pending))
	for _, d := range pending {
		waiting[d.ID] = true
	}
	for _, o := range owed {
		a.remaps[o.DocumentID] = o
		if !waiting[o.DocumentID] {
			pending = append(pending, o.Document)
			replace[o.DocumentID] = true
		}
	}
	removed, err := r.db.ListRemovedFoundryDocuments(ctx, job.LoadID)
	if err != nil {
		return retry("could not list the documents to remove; Helix will retry", err)
	}
	// A previous attempt in documents may have committed every document but
	// stopped before Extract's final sweep. Any Extract finishes it.
	needsSweep := job.Phase == model.FoundryGraphJobDocuments
	if len(pending) == 0 && len(removed) == 0 && !needsSweep {
		return r.update(ctx, job, model.FoundryGraphJobFinishing, a)
	}
	free, sets, err := r.partition(ctx, job, pending)
	if err != nil {
		return err
	}
	// finished are the sets whose Extract ended every document it was sent;
	// a budget stop holds the rest (attempt.held).
	finished := map[string]bool{}
	defer func() {
		var f *failure
		if !errors.As(err, &f) || !f.Budget {
			return
		}
		for _, set := range sets {
			if !finished[set.id] {
				a.held = append(a.held, set.id)
			}
		}
	}()
	jobDir := filepath.Join(jobsDir, job.ID)
	if len(pending) > 0 {
		if err := os.RemoveAll(filepath.Join(r.snapshots.WorkDir, jobDir)); err != nil {
			return retry("could not prepare the documents; Helix will retry", err)
		}
		defer func() { _ = os.RemoveAll(filepath.Join(r.snapshots.WorkDir, jobDir)) }() // best-effort: the next attempt starts afresh
	}
	// swept means an Extract reached the run's end, where the engine sweeps.
	swept := false
	if len(removed) > 0 {
		// Removals go first, in an Extract of their own: they spend nothing.
		if _, err := r.send(ctx, job, def, binding, target, ontologyVersion, job.ID+":remove", "remove", []engine.ExtractDocument{},
			removed, 0, providers, a); err != nil {
			return err
		}
		swept = true
	}
	if len(free) > 0 {
		maxUSD, spent, err := r.budget(ctx, job, a)
		if err != nil {
			return err
		}
		documents, err := r.stage(ctx, job, jobDir, free, everyDocument, a)
		if err != nil {
			return err
		}
		if err := r.endUnstaged(ctx, job, free, documents, a); err != nil {
			return err
		}
		if len(documents) > 0 {
			exhausted, sent, err := r.sendSplit(ctx, job, def, binding, target, ontologyVersion, job.ID, "extract", documents, replace, maxUSD,
				providers, a)
			a.letGo()
			switch {
			case err != nil:
				return err
			case exhausted && spent != nil:
				return spent
			case exhausted:
				return &failure{Budget: true, Message: reachedBudget}
			}
			swept = swept || sent
		}
	}
	// stop is how the first set its allowance held or stopped ends the job.
	var stop *failure
	for _, set := range sets {
		spends, err := r.db.FoundryDocumentSetSpend(ctx, job.WorkspaceID, []string{set.id}, r.now())
		if err != nil {
			return retry("could not read an API source's spend; Helix will retry", err)
		}
		spend, ok := spends[set.id]
		if !ok {
			return retry("could not read an API source's spend; Helix will retry", fmt.Errorf("document set %s is gone", set.id))
		}
		remaining := spend.Left(set.allowance)
		if remaining <= 0 {
			documentsHeld.WithLabelValues("set_allowance").Add(float64(len(set.docs)))
			if stop == nil {
				stop = allowanceSpent(spend, set.allowance)
			}
			continue
		}
		maxUSD, spent, err := r.budget(ctx, job, a)
		if err != nil {
			return err
		}
		documents, err := r.stage(ctx, job, jobDir, set.docs, everyDocument, a)
		if err != nil {
			return err
		}
		if err := r.endUnstaged(ctx, job, set.docs, documents, a); err != nil {
			return err
		}
		if len(documents) == 0 {
			a.letGo()
			finished[set.id] = true
			continue
		}
		remainingUSD := float64(remaining) / 1e6
		exhausted, sent, err := r.sendSplit(ctx, job, def, binding, target, ontologyVersion, job.ID+":"+set.id, "extract:"+set.id, documents,
			replace, min(maxUSD, remainingUSD), providers, a)
		a.letGo()
		switch {
		case err != nil:
			return err
		case !exhausted:
			finished[set.id] = true
		case spent != nil:
			return spent
		case remainingUSD >= maxUSD:
			return &failure{Budget: true, Message: reachedBudget}
		case stop == nil:
			stop = allowanceSpent(spend, set.allowance)
		}
		swept = swept || sent
	}
	if needsSweep && !swept {
		// JSON [] even when staging found only deleted originals.
		exhausted, err := r.send(ctx, job, def, binding, target, ontologyVersion, job.ID, "extract", []engine.ExtractDocument{}, nil, 0,
			providers, a)
		switch {
		case err != nil:
			return err
		case exhausted && stop == nil:
			return &failure{Budget: true, Message: reachedBudget}
		}
	}
	if stop != nil {
		return stop
	}
	return r.update(ctx, job, model.FoundryGraphJobFinishing, a)
}

// partition splits the documents a job sends. For a job no person started,
// those of each set whose connector's kind has an allowance
// (config.Foundry.SetAllowances: an API source's) go to that set's
// own Extract: the sets in the order of their newest pending document, each
// one's documents newest first, as ListPendingFoundryDocuments orders them.
// The rest are free, under the job's and the month's budget alone: uploads,
// other kinds' documents, and the documents a refresh replays, which the
// load it refreshes recorded extracted, duplicate or out of scope. Their
// saved artifacts replay at no cost (unless the engine, its prompts or its
// models changed), and the refresh replaces that load only once it holds
// them all, partial or not (FinishFoundryGraphJob). Any other job replays
// none: an extract's documents are new to its load, and what another
// ontology's loads extracted is theirs. A person's job has no allowance:
// every document is free. One read of the sets' spend, by primary key; a
// refresh also reads its load, and what the load it refreshes recorded of
// the sets' documents.
func (r *runner) partition(ctx context.Context, job *model.FoundryGraphJob, pending []*model.FoundryDocument) (
	free []*model.FoundryDocument, sets []*allowanceSet, err error) {
	if job.RequestedByUserID != nil || len(pending) == 0 {
		return pending, nil, nil
	}
	var setIDs []string
	seen := map[string]bool{}
	for _, doc := range pending {
		if !seen[doc.SetID] {
			seen[doc.SetID] = true
			setIDs = append(setIDs, doc.SetID)
		}
	}
	spend, err := r.db.FoundryDocumentSetSpend(ctx, job.WorkspaceID, setIDs, r.now())
	if err != nil {
		return nil, nil, retry("could not read the document sets' spend; Helix will retry", err)
	}
	allowances := r.cfg.FoundryAt(r.now()).SetAllowances()
	limited := map[string]*allowanceSet{}
	for _, id := range setIDs {
		owned, isOwned := spend[id]
		if allowance, ok := allowances[owned.ConnectorKind]; isOwned && ok {
			limited[id] = &allowanceSet{id: id, allowance: allowance}
			sets = append(sets, limited[id])
		}
	}
	if len(sets) == 0 {
		return pending, nil, nil
	}
	replays := map[string]bool{}
	if job.Kind == model.FoundryGraphJobLoad && job.Origin == model.FoundryLoadByRefresh {
		load, err := r.db.GetFoundryLoad(ctx, job.OntologyID, job.LoadID)
		if err != nil {
			return nil, nil, retry("could not read the load; Helix will retry", err)
		}
		if load.RefreshesLoadID != nil {
			var ids []string
			for _, doc := range pending {
				if limited[doc.SetID] != nil {
					ids = append(ids, doc.ID)
				}
			}
			prior, err := r.db.ListFoundryDocumentExtractions(ctx, *load.RefreshesLoadID, ids)
			if err != nil {
				return nil, nil, retry("could not read what the refreshed load recorded; Helix will retry", err)
			}
			for id, e := range prior {
				switch e.Status {
				case model.FoundryExtractionExtracted, model.FoundryExtractionDuplicate, model.FoundryExtractionOutOfScope:
					replays[id] = true
				}
			}
		}
	}
	for _, doc := range pending {
		if set := limited[doc.SetID]; set != nil && !replays[doc.ID] {
			set.docs = append(set.docs, doc)
		} else {
			free = append(free, doc)
		}
	}
	// A set whose every document replays has no Extract of its own.
	return free, slices.DeleteFunc(sets, func(s *allowanceSet) bool { return len(s.docs) == 0 }), nil
}

// budget is what an Extract of the attempt may spend, in dollars: what is
// left of the job's cap, less what the attempt recorded, and of the
// workspace's month, whichever is less. Once the workspace's AI allowance
// decides (config.Billing.AllowanceDecides) the month has no cap, and
// sendOnce asks the allowance. A job no person started (a refresh,
// or an extract no one asked for) has the month less a job's cap
// (model.FoundryGraphBudget.CapFor), which a person's work keeps. It is the
// attempt's grant of the month (monthGrants) until the attempt's next budget
// or its end, or until letGo; while the others this process runs hold too
// much of the month for it, it waits for them to give some back. With
// nothing left it is 0, and spent is how the run ends if it stops: the
// documents still go, with nothing to spend, so those whose saved artifacts
// replay commit at $0 (a refresh's, mostly), the rest wait, and the run ends
// budget_exhausted, or done when every one replayed. It also reaches the
// run's end, where the engine sweeps what an earlier attempt committed.
func (r *runner) budget(ctx context.Context, job *model.FoundryGraphJob, a *attempt) (maxUSD float64, spent *failure, err error) {
	a.letGo()
	for {
		g := r.cfg.FoundryAt(r.now()).Graph
		month := g.MonthBudget(r.now())
		monthSpent, err := r.db.SumFoundryGraphJobSpend(ctx, job.WorkspaceID, month.Since)
		if err != nil {
			return 0, nil, retry("could not read the month's spend; Helix will retry", err)
		}
		monthCap := month.CapFor(job.RequestedByUserID)
		jobLeft := int64(g.MaxJobUSD*1e6) - job.Spend.USDMicros - a.spent
		monthLeft := monthCap.Left(monthSpent)
		switch {
		case jobLeft <= 0:
			return 0, &failure{Budget: true, Message: fmt.Sprintf("the load spent its $%.2f cap", g.MaxJobUSD)}, nil
		case monthLeft <= 0 && job.RequestedByUserID == nil:
			return 0, &failure{Budget: true, Message: fmt.Sprintf(
				"the workspace spent the $%.2f of this month's $%.2f that work no one started may use; the rest is kept for loads people start",
				float64(monthCap)/1e6, g.MonthlyUSD)}, nil
		case monthLeft <= 0:
			return 0, &failure{Budget: true, Message: fmt.Sprintf("the workspace spent this month's $%.2f of loads", g.MonthlyUSD)}, nil
		}
		want := min(jobLeft, monthLeft)
		release, released := r.grants.take(job.WorkspaceID, want, monthLeft)
		if release != nil {
			a.grant = release
			return float64(want) / 1e6, nil, nil
		}
		select {
		case <-released:
		case <-ctx.Done():
			return 0, nil, retry("the attempt stopped while other loads held the month's budget", ctx.Err())
		}
	}
}
