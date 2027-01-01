package foundrygraphworker

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/helixdb/helix-foundry/backend/internal/graphproxy"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// attempt is what one attempt did, kept whether or not it succeeded.
type attempt struct {
	// ingestDone means the version's tables are in the load.
	ingestDone bool
	// unsavedReport means this attempt's Ingest is done and no update has
	// recorded its result yet: the next one does (update), since an attempt
	// after a worker killed later never runs Ingest again.
	unsavedReport bool
	// askedApart are the links every Extract of the attempt asks apart: those
	// moves in place along the version's chain added (FoundryAskedApart).
	askedApart []string
	// applied is what an apply's or a reload's Ingest did to each stream,
	// once it is done, and settled what it did beyond them.
	applied []engine.AppliedStream
	settled engine.Settled
	// remaps are the documents a remap owes a read again (model.FoundryResendRemap)
	// that an Extract of the attempt was sent and has not ended yet, each
	// with the request it read (extract): its event ends that request.
	remaps map[string]*model.FoundryLoadResend
	// mayHaveWritten means the attempt sent its load an Ingest that may have
	// written it: set as each Ingest is sent, cleared when the engine
	// answers it with a refusal it gives before it writes (prewrite). A
	// reload ends untouched only when no attempt of it did (reloadUntouched).
	mayHaveWritten bool
	// version is the number of the version the job writes, once read: a
	// reload's endings name it.
	version int
	// sentExtract means the attempt sent the agent an Extract.
	sentExtract bool
	// wroteChunk means an Ingest of the attempt wrote a chunk the load did
	// not hold, so the next attempt starts further on.
	wroteChunk bool
	// ingestViolations is how many violation records this attempt's Ingest
	// left open, once its report counted them: every update records it on
	// the load (FoundryGraphJobUpdate.IngestViolations).
	ingestViolations *uint64
	progress         model.FoundryGraphJobProgress
	// rows are the table rows the attempt's chunks covered, for its finish log.
	rows uint64
	// results are the agent's results by call, kept as the job's report.
	results map[string]json.RawMessage
	// spent is what the documents this attempt recorded spent, in
	// millionths of a dollar, which the job's spend its claim read lacks.
	spent int64
	// held are the sets with an allowance whose documents a budget stop of
	// the attempt left unrecorded (extract), which its outcome hands on.
	held []string
	// resends are the documents a resend job's Extract was sent and has not
	// ended yet, each with the requests it read (resend), one a reason; nil
	// in any other job.
	resends map[string][]*model.FoundryLoadResend
	// resendFailed are those of resends the engine failed.
	resendFailed map[string]bool
	// fills are the documents a resend job's Extract sent to be filled and
	// has not ended yet, each with the request it read (fill); filled is
	// each one's "filled" event, which comes just before its "document"
	// event (contract 4.33.0); fillID is the fill they were sent for, which
	// alone counts them and is booked what they spent.
	fills  map[string]*model.FoundryLoadResend
	filled map[string]engine.FilledEvent
	fillID string
	// fillAwaits means the workspace's AI allowance stopped the fill, whose
	// documents wait for more of it (FoundryGraphJobOutcome.AwaitsAllowance).
	fillAwaits bool
	// moveSent means the attempt sent its load's move in place (move), so
	// its failure counts against the move (FoundryGraphJobOutcome.MoveSent).
	moveSent bool
	// aliases are the load's aliases each staged document writes, by its id
	// (documentAliases): an Extract sends those of its documents.
	aliases map[string][]*model.FoundryReviewDecision
	// withdraws means the load takes withdrawn People enrichment out of the
	// graph, so the workspace's AI being used up never cuts it short.
	withdraws bool
	// replayed are the staged documents that went with their saved model
	// work (stage): only such a send can settle a name in place, so only its
	// word on a resolve is the decision's (recordDocument).
	replayed map[string]bool
	// sample are the staged documents that went with the sample's shipped
	// extraction (stage).
	sample map[string]bool
	// keyed means the load's aliases all have their name keys
	// (store.FillFoundryLoadNameKeys), as the alias reads need, and
	// hasAliases that the load holds one (store.FoundryLoadHasAliases).
	keyed, hasAliases bool
	// proxy is the attempt's proxy to the database, once serve started it,
	// ontologyCreated when the ontology it serves was created (starting), and
	// endpoint the database's query URL (refusals).
	proxy           *graphproxy.Proxy
	ontologyCreated time.Time
	endpoint        string
	// grant gives back what the attempt holds of its workspace's month
	// (budget), or is nil.
	grant func()
}

// letGo gives back what the attempt holds of its workspace's month.
func (a *attempt) letGo() {
	if a.grant != nil {
		a.grant()
		a.grant = nil
	}
}

const (
	// startingWindow is how long after its ontology was created a database
	// may still be starting: Helix's gateway takes a new database on within
	// its first minutes (the site's STARTING_MS,
	// src/web/areas/explore/database-query.ts).
	startingWindow = 15 * time.Minute
	// startingRetry is how soon an attempt a database still starting turned
	// away is tried again. Its proxy already sent each query again for a third
	// of the Helix timeout; this only lets another gateway sync land.
	startingRetry = 10 * time.Second
	// busyRetry is how soon an attempt the agent turned away for being busy
	// is tried again: a call of another job, or a draft, ends any moment, and
	// a job this one preempted stops at its next lease renewal.
	busyRetry = 10 * time.Second
	// unreachableWait is how long a database this worker can't connect to
	// is taken for one opening its store or restarting (refusals): a local
	// HelixDB opens a large store in a minute or two. unreachableRetry is how
	// soon an attempt that met only that is tried again.
	unreachableWait  = 15 * time.Minute
	unreachableRetry = 10 * time.Second
)

// refusals is, per database endpoint, since when this worker's attempts have
// found no connection to it, with nothing of theirs reaching it
// (graphproxy.Proxy.Unreachable); an attempt that reached it ends the streak.
// It is the worker's own, so a worker started anew starts every streak anew:
// as it starts beside the database it can't reach, more often than not.
type refusals struct {
	mu    sync.Mutex
	since map[string]time.Time
}

// note records how the attempt found its database, and reports, for one that
// found no connection to it and reached nothing, since when the streak runs.
func (r *refusals) note(a *attempt, now time.Time) (time.Time, bool) {
	if a.proxy == nil {
		return time.Time{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case a.proxy.Reached():
		delete(r.since, a.endpoint)
	case a.proxy.Unreachable():
		since, ok := r.since[a.endpoint]
		if !ok {
			if r.since == nil {
				r.since = map[string]time.Time{}
			}
			since = now
			r.since[a.endpoint] = since
		}
		return since, true
	}
	return time.Time{}, false
}

// starting reports whether, at now, the attempt met a database its gateway
// had not taken on yet, with nothing of it reaching the database
// (graphproxy.Proxy.Starting), within the database's first minutes. Past them
// the same refusal is a gateway that can't reach its limiter, which backs off
// as any failure does.
func (a *attempt) starting(now time.Time) bool {
	return a.proxy != nil && a.proxy.Starting() && now.Before(a.ontologyCreated.Add(startingWindow))
}

// reindexReviews reports whether the attempt may have changed the load's
// reviews past the documents it recorded: it sent an Extract, or an apply's
// Ingest changed rows (stored values and entities a value or a name card
// reads).
func (a *attempt) reindexReviews() bool {
	if a.sentExtract {
		return true
	}
	for _, s := range a.applied {
		if s.Added+s.Changed+s.Removed > 0 {
			return true
		}
	}
	return false
}

// report is the job's report: each call's result, each cut to its status,
// what it settled (an apply's or a reload's Ingest) and the rows its tables
// left out (engine.KeptRowErrors) when the whole would pass maxReportBytes,
// the last without why when they would too.
func (a *attempt) report() json.RawMessage {
	if len(a.results) == 0 {
		return nil
	}
	raw, err := json.Marshal(a.results)
	if err == nil && len(raw) <= maxReportBytes {
		return raw
	}
	for _, examples := range []int{3, 0} {
		trimmed := map[string]json.RawMessage{}
		for call, result := range a.results {
			var kept struct {
				Status  string          `json:"status"`
				Settled json.RawMessage `json:"settled,omitempty"`
				Report  json.RawMessage `json:"report,omitempty"`
			}
			_ = json.Unmarshal(result, &kept) // best-effort: an unreadable result keeps no status
			kept.Report = engine.KeptRowErrors(result, examples)
			trimmed[call], _ = json.Marshal(kept)
		}
		if raw, _ = json.Marshal(trimmed); len(raw) <= maxReportBytes {
			break
		}
	}
	return raw
}
