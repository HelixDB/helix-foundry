package foundrygraphworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/data/document"
	"github.com/helixdb/helix-foundry/backend/internal/graphproxy"
	"github.com/helixdb/helix-foundry/backend/onboarding/sample"
	"github.com/helixdb/helix-foundry/backend/ontology/engine"
	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/pkg/namewords"
	foundrystore "github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/ai"
	"github.com/helixdb/helix-foundry/backend/workspace/allowance"
)

// extractGrantMicros is how much of a workspace's AI an Extract on Helix's key
// asks for at a time: its job's whole cap would keep every question of the
// workspace waiting behind one load.
const extractGrantMicros = 2_000_000

// send extracts documents into the job's load, spending at most maxUSD, under
// requestID, its result kept in the job's report as call. An Extract that is
// granted less than that (sendOnce) and runs out is followed by another of the
// documents it didn't end, numbered after it, until they have all ended or the
// whole of maxUSD was granted. One that ended none of what it was granted asks
// for twice as much, as a document may need more than a grant.
//
// Exhausted means the run ended with maxUSD spent, what it did not finish
// waiting. Any other end is the attempt's failure: one short of documents for
// the workspace's AI (used up, or a grant smaller than it asked for that ended
// none) is a failure.Allowance.
func (r *runner) send(ctx context.Context, job *model.FoundryGraphJob, def engine.Definition, binding graphproxy.Binding,
	target engine.HelixTarget, ontologyVersion model.LoadLabel, requestID, call string, documents []engine.ExtractDocument, remove []string,
	maxUSD float64, providers []string, a *attempt) (exhausted bool, err error) {
	left, ask, id, name := int64(math.Round(maxUSD*1e6)), int64(extractGrantMicros), requestID, call
	for n := 2; ; n++ {
		ran, err := r.sendOnce(ctx, job, def, binding, target, ontologyVersion, id, name, documents, remove, left, ask, providers, a)
		if err != nil || !ran.exhausted {
			return false, err
		}
		none := len(ran.rest) == len(documents)
		if len(ran.rest) == 0 || ran.granted == left || ran.spent >= left {
			return true, nil
		}
		if none && ran.granted < ask {
			return false, &failure{Budget: true, Allowance: true,
				Message: "What is left of this workspace's AI is too little for the next document. Helix goes on once there is more."}
		}
		if none {
			ask *= 2
		}
		left -= ran.spent
		// They are sent again, and were counted.
		a.progress.DocumentsTotal -= len(ran.rest)
		waiting := map[string]bool{}
		for _, d := range ran.rest {
			waiting[d.DocID] = true
		}
		documents = ran.rest
		remove = slices.DeleteFunc(slices.Clone(remove), func(doc string) bool { return !waiting[doc] })
		id, name = fmt.Sprintf("%s:more%d", requestID, n), fmt.Sprintf("%s:more%d", call, n)
	}
}

// extractEnd is how an Extract that ended well did.
type extractEnd struct {
	// exhausted means it ran out of what it was granted, in millionths of a
	// dollar, and rest are the documents it didn't end.
	exhausted bool
	granted   int64
	rest      []engine.ExtractDocument
	// spent is what its model calls cost, those for a document it didn't end
	// included.
	spent int64
}

// sendOnce is one Extract of documents, granted at most ask of the left
// millionths of a dollar it may spend, or all of them on a key that isn't
// Helix's. It runs on the models and key the workspace's AI setting resolves
// to just before the call, of one of providers, the ones the agent calls.
//
// What its calls cost is recorded as the agent says it (the ledger,
// allowance.Meter), so an Extract cut short has recorded it too. With nothing
// left to spend it opens nothing there. With the workspace's AI used up it
// goes with nothing to spend, as what replays costs nothing, and ends the job
// in the allowance's words if that wasn't all; while running work holds the
// rest of it, the attempt is given back.
// Each artifact the agent sends is saved before its document commits, and
// each document's end is recorded as it comes, with what became of each
// release decision sent with it. A done run must
// have ended every document it was sent. A request past the agent's message limit, or with more
// decisions than an Extract takes, fails for good before it is sent
// (failure.TooLarge).
func (r *runner) sendOnce(ctx context.Context, job *model.FoundryGraphJob, def engine.Definition, binding graphproxy.Binding,
	target engine.HelixTarget, ontologyVersion model.LoadLabel, requestID, call string, documents []engine.ExtractDocument, remove []string,
	left, ask int64, providers []string, a *attempt) (ran extractEnd, err error) {
	decisions, err := r.decisions(ctx, job, def.OntologyTOML, documents, a)
	if err != nil {
		return ran, err
	}
	resolved, err := r.ai.ResolveServed(ctx, job.WorkspaceID, providers)
	if err != nil {
		c := ai.ResolveFailure(err).Logged(ctx, err)
		return ran, &failure{Message: c.Message, Permanent: c.Permanent, Err: err}
	}
	payer := resolved.Source.Payer()
	if payer != model.AIPayerHelix {
		ask = left
	}
	// spend is where the Extract records what it costs, nil with nothing to
	// spend; usedUp is why, when the workspace's AI is used up.
	var spend *allowance.Spend
	var usedUp *failure
	if left > 0 {
		opened, err := r.meter.Open(ctx, allowance.Run{
			WorkspaceID: job.WorkspaceID, SubjectID: job.ID, Work: model.AIWorkLoad, Payer: payer, HoldMicros: min(ask, left), Partial: true,
			Always: a.withdraws,
		})
		if err != nil {
			return ran, retry("could not read the workspace's AI allowance; Helix will retry", err)
		}
		switch opened := opened.(type) {
		case allowance.Held:
			return ran, &failure{Message: allowance.HeldWords, Busy: true}
		case allowance.UsedUp:
			usedUp = &failure{Budget: true, Allowance: true, Message: opened.Words(allowance.ReaderMember)}
		case allowance.Admitted:
			spend, ran.granted = opened.Spend, opened.GrantMicros
			defer func() { spend.Close(ctx, ran.spent) }()
		}
	}
	body, err := json.Marshal(engine.ExtractRequest{
		RequestID: requestID, Database: binding.TenantID, Load: job.LoadID, OntologyTOML: def.OntologyTOML, OntologyVersion: ontologyVersion,
		MappingsTOML: def.MappingsTOML, Helix: target, Documents: documents, Decisions: decisions,
		Limits: engine.ExtractLimits{
			MaxUSD: float64(ran.granted) / 1e6, DocumentsInFlight: uint64(r.cfg.Foundry.Graph.DocumentsInFlight),
			MaxTextBytes: uint64(r.cfg.Foundry.Documents.MaxBytes),
		},
		Models:     resolved.Extract(),
		Remove:     remove,
		AskedApart: a.askedApart,
	})
	if err != nil {
		return ran, fmt.Errorf("encode extract request: %w", err)
	}
	if len(body) > r.maxRequestBytes {
		// gRPC would refuse it as a full agent, and every retry would too.
		return ran, &failure{Message: "this version reads more documents than one load can send", Permanent: true, TooLarge: true, Bytes: true,
			Err: fmt.Errorf("the extract request is %d bytes; the agent takes %d", len(body), r.maxRequestBytes)}
	}
	// The job's total counts the documents of the Extracts it sends: one too
	// large to send, which a resend splits, counts none.
	a.progress.DocumentsTotal += len(documents)
	if err := r.update(ctx, job, model.FoundryGraphJobDocuments, a); err != nil {
		return ran, err
	}
	// sent are the documents that haven't ended yet.
	sent := map[string]bool{}
	for _, d := range documents {
		sent[d.DocID] = true
	}
	// released is each release decision and withdraw sent, by its id.
	released := map[string]sentRelease{}
	for _, d := range decisions {
		if d.Kind == model.FoundryReviewRelease || d.Kind == model.FoundryReviewWithdraw {
			released[d.DecisionID] = sentRelease{doc: d.DocID, hash: d.StatementHash, withdraw: d.Kind == model.FoundryReviewWithdraw}
		}
	}
	artifacts := map[string]string{}
	done := a.progress.DocumentsDone
	// removing are the documents of remove not yet recorded as taken out:
	// not those documents also lists, which the engine replaces in place.
	removing := map[string]bool{}
	for _, docID := range remove {
		removing[docID] = !sent[docID]
	}
	// From here the engine may change the load's reviews: its sweep at the
	// run's end, the value decisions sent.
	a.sentExtract = true
	streamed := false
	raw, err := r.agent.Extract(ctx, body, resolved.Key, func(e json.RawMessage) error {
		streamed = true
		switch name, _ := engine.EventName(e); name {
		case "spent":
			usage, err := engine.DecodeExtractSpentEvent(e)
			if err != nil || spend == nil {
				log.From(ctx).Error("graph job: what an Extract spent wasn't recorded", "job", job.ID, "event", string(e), "err", err)
				return nil
			}
			ran.spent = usage.USDMicros
			spend.Record(ctx, ran.spent)
		case "artifact":
			r.saveArtifact(ctx, job, e, sent, artifacts)
		case "filled":
			filled, err := engine.DecodeFilledEvent(e)
			if err != nil || !sent[filled.DocID] {
				log.From(ctx).Warn("graph job: ignored a fill Helix didn't send", "job", job.ID, "err", err)
				return nil
			}
			if a.filled != nil {
				a.filled[filled.DocID] = filled
			}
		case "document":
			return r.recordDocument(ctx, job, e, sent, artifacts, released, resolved, a)
		case "document_removed":
			var removed engine.DocumentRemoved
			switch err := json.Unmarshal(e, &removed); {
			case err == nil && sent[removed.DocID]:
				// A replacement, out before it is read again: its event follows.
				log.From(ctx).Info("graph job: a document left the load to be read again", "job", job.ID, "document", removed.DocID)
				return nil
			case err != nil || !removing[removed.DocID]:
				log.From(ctx).Warn("graph job: the ontology agent removed a document Helix didn't send", "job", job.ID, "event", string(e))
				return nil
			}
			log.From(ctx).Info("graph job: a document left the load", "job", job.ID, "document", removed.DocID,
				"facts", removed.FactsRemoved, "entities", removed.EntitiesRemoved)
			return r.recordRemoval(ctx, job, removed.DocID, removing)
		}
		return nil
	})
	if err != nil {
		return ran, callFailure("extract the documents", err, streamed)
	}
	a.results[call] = raw
	result, err := engine.DecodeExtractResult(raw)
	if err != nil {
		return ran, permanent("the ontology agent returned a result Helix can't read", err)
	}
	switch result.Status {
	case engine.ExtractDone:
		// Done took out every document of remove, those the load didn't hold included.
		for _, docID := range remove {
			if err := r.recordRemoval(ctx, job, docID, removing); err != nil {
				return ran, err
			}
		}
		// Done means every document ended; one that didn't would be sent, and merged, forever.
		if ended := a.progress.DocumentsDone - done; ended < len(documents) {
			return ran, retry("the ontology agent left documents unfinished; Helix will retry",
				fmt.Errorf("%d of %d documents ended", ended, len(documents)))
		}
		return ran, nil
	case engine.ExtractBudgetExhausted:
		if usedUp != nil {
			return ran, usedUp
		}
		ran.exhausted = true
		for _, d := range documents {
			if sent[d.DocID] {
				ran.rest = append(ran.rest, d)
			}
		}
		return ran, nil
	case engine.ExtractLoadMismatch:
		return ran, r.mismatch(ctx, job, result.StoredVersion, "")
	case engine.ExtractLoadUnknown:
		return ran, permanent("the database does not hold this load, or it is being deleted; make another load current or start a new one", nil)
	case engine.ExtractIndexesPending:
		return ran, &failure{Uncounted: true, Message: "the database is still indexing its data; Helix will retry",
			Err: fmt.Errorf("index on %s still building", result.Label)}
	case engine.ExtractCancelled:
		return ran, retry("the load was stopped; Helix will retry", nil)
	case engine.ExtractOutcomeUnknown:
		if err := conflictFailure(result.Error); err != nil {
			return ran, err
		}
		if err := hostFailure(result.Error); err != nil {
			return ran, err
		}
		return ran, retry("a document's write may not have landed; Helix will retry once the database settles",
			fmt.Errorf("document %s: %s", result.DocID, result.Error))
	default:
		if err := conflictFailure(result.Error); err != nil {
			return ran, err
		}
		if err := hostFailure(result.Error); err != nil {
			return ran, err
		}
		return ran, retry("the database refused a write; Helix will retry", errors.New(result.Error))
	}
}

// sentRelease is a release decision an Extract sent, or a withdraw of one:
// its document, and the statement it binds.
type sentRelease struct {
	doc, hash string
	withdraw  bool
}

// recordRemoval forgets a document the agent took out of the job's load,
// once: a lost lease ends the attempt, and any other failure leaves it for
// the next extract to send again, which changes nothing in the graph.
func (r *runner) recordRemoval(ctx context.Context, job *model.FoundryGraphJob, docID string, removing map[string]bool) error {
	if !removing[docID] {
		return nil
	}
	delete(removing, docID)
	switch err := r.db.RecordFoundryDocumentRemoval(ctx, job.ID, r.workerID, docID); {
	case errors.Is(err, foundrystore.ErrNotFound):
		return retry("the job's lease was lost", err)
	case err != nil:
		log.From(ctx).Warn("graph job: record a document's removal failed", "job", job.ID, "document", docID, "err", err)
		return nil
	}
	documentsRemoved.Inc()
	return nil
}

// stage downloads each pending document's text under jobDir, for the agent,
// which reads the work directory, and, where replay says so, every artifact
// saved for it, whose model calls the agent replays at no cost: a document a
// run may commit, or a held one a name is settled in (contract 4.22.0),
// which replays its commit's model work. A resend's documents owed only
// approvals are held by its load, which writes them from what its reviews
// keep and reads no artifact (contract 4.17.0), so those stage none. Each
// artifact is a few kilobytes gzipped (1-5 KB for the 493 documents of a
// real load), stored once in the bucket and staged as a file the agent
// reads: no request carries one. A sample document, by its bytes' SHA-256,
// also gets the extraction shipped with the sample (sample.Extraction) as
// shippedArtifact, after its own, wherever saved work goes: a load of the
// sample replays it rather than paying the model for it again. The text is
// a text document's original, or what a PDF's read stored
// (model.FoundryDocument.TextKey), staged as engine.StageText writes
// it: a PDF is plain_text. A document whose text is gone is left out and
// marked deleted: a delete that removed its prefix but not the row would
// otherwise be owed, and merged, forever. A document with no text to send is never sent, and is recorded
// failed, which no later job sends again: a PDF whose read failed with the
// read's code (the document's read says why), anything else as unsupported.
// A PDF still being read never gets here: it is not pending until its read
// ends.
func (r *runner) stage(ctx context.Context, job *model.FoundryGraphJob, jobDir string, pending []*model.FoundryDocument,
	replay func(docID string) bool, a *attempt) ([]engine.ExtractDocument, error) {
	root := r.snapshots.WorkDir
	var out []engine.ExtractDocument
	for _, doc := range pending {
		key, ok := doc.TextKey()
		if !ok {
			code := model.FoundryExtractionUnsupported
			if doc.Read != nil && doc.Read.Error != nil {
				code = model.FoundryExtractionErrorCode(doc.Read.Error.Code)
			}
			err := r.db.RecordFoundryDocumentExtraction(ctx, job.ID, r.workerID, &model.FoundryDocumentExtraction{
				DocumentID: doc.ID, Status: model.FoundryExtractionFailed,
				Error: &model.FoundryExtractionError{Code: code, Retryable: false},
			}, false)
			if errors.Is(err, foundrystore.ErrNotFound) {
				return nil, retry("the job's lease was lost", err)
			}
			if err != nil {
				return nil, retry("could not record a document; Helix will retry", err)
			}
			continue
		}
		body, err := r.documents.Open(ctx, key)
		if errors.Is(err, document.ErrMissing) {
			if err := r.db.DeleteFoundryDocument(ctx, doc.WorkspaceID, doc.ID); err != nil && !errors.Is(err, foundrystore.ErrNotFound) {
				return nil, retry("could not read a document; Helix will retry", err)
			}
			continue
		}
		if err != nil {
			return nil, retry("could not read a document; Helix will retry", err)
		}
		stored, err := io.ReadAll(body)
		_ = body.Close() // best-effort: only read
		if err != nil {
			return nil, retry("could not read a document; Helix will retry", err)
		}
		media, ext, text, _ := engine.StageText(doc.MediaType, stored) // a document with text, checked above
		docPath := path.Join(jobDir, "docs", doc.ID+ext)
		if err := writeFile(filepath.Join(root, docPath), bytes.NewReader(text)); err != nil {
			return nil, retry("could not prepare the documents; Helix will retry", err)
		}
		if a.aliases[doc.ID], err = r.documentAliases(ctx, job, a, text); err != nil {
			return nil, err
		}
		prefix := document.ArtifactPrefix(job.WorkspaceID, doc.ID)
		var keys []string
		if replay(doc.ID) {
			if a.replayed == nil {
				a.replayed = map[string]bool{}
			}
			a.replayed[doc.ID] = true
			if keys, err = r.documents.List(ctx, prefix); err != nil {
				return nil, retry("could not read a document's saved extraction; Helix will retry", err)
			}
		}
		saved := []string{}
		for _, key := range keys {
			name, ok := strings.CutSuffix(strings.TrimPrefix(key, prefix), ".json.gz")
			if !ok || strings.Contains(name, "/") {
				continue
			}
			raw, err := r.documents.OpenArtifact(ctx, key)
			if err != nil {
				return nil, retry("could not read a document's saved extraction; Helix will retry", err)
			}
			artifactPath := path.Join(jobDir, "artifacts", doc.ID, name+".json")
			if err := writeFile(filepath.Join(root, artifactPath), bytes.NewReader(raw)); err != nil {
				return nil, retry("could not prepare the documents; Helix will retry", err)
			}
			saved = append(saved, artifactPath)
		}
		// A sample document's shipped extraction goes wherever saved work does,
		// last, so the document's own answers first.
		if shipped, ok := sample.Extraction(doc.SHA256); ok && a.replayed[doc.ID] {
			artifactPath := path.Join(jobDir, "artifacts", doc.ID, shippedArtifact)
			if err := writeFile(filepath.Join(root, artifactPath), bytes.NewReader(shipped)); err != nil {
				return nil, retry("could not prepare the documents; Helix will retry", err)
			}
			saved = append(saved, artifactPath)
			if a.sample == nil {
				a.sample = map[string]bool{}
			}
			a.sample[doc.ID] = true
		}
		out = append(out, engine.ExtractDocument{
			DocID: doc.ID, Set: doc.SetID, URI: "s3://" + r.bucket + "/" + doc.S3Key, Path: docPath, MediaType: media, Artifacts: saved,
		})
	}
	return out, nil
}

// shippedArtifact is the file a sample document's shipped extraction is
// staged as: no saved artifact's (a key, document.ArtifactKey, has no dot).
const shippedArtifact = "sample.shipped.json"

// documentAliases are the aliases of job's load that a document whose staged
// text is text writes (contract 4.23.0: an alias acts only on a document
// whose text writes its name): the load's resolves that chose an entity
// whose name the text's words hold (namewords.Text.Writes), every row of
// each, found by the keys of the text's words through the load's name index
// (store.ListFoundryLoadAliasesNamed), store.FoundryAliasKeysPerRead keys a
// read, each alias once (a type, name and entity). What it reads is bounded
// by the document, at most namewords.KeyWords keys a word, and not by how
// many names the ontology links. The first call of an attempt keys the
// load's aliases that have no key yet (store.FillFoundryLoadNameKeys) and
// asks whether the load holds any: with none, nothing more is read.
func (r *runner) documentAliases(ctx context.Context, job *model.FoundryGraphJob, a *attempt, text []byte) ([]*model.FoundryReviewDecision, error) {
	if !a.keyed {
		started := time.Now()
		filled, err := r.db.FillFoundryLoadNameKeys(ctx, job.LoadID)
		if err != nil {
			return nil, retry("could not read review decisions; Helix will retry", err)
		}
		if filled > 0 {
			log.From(ctx).Info("graph job: keyed the names of settled resolves", "job", job.ID, "load", job.LoadID, "count", filled,
				"seconds", time.Since(started).Seconds())
		}
		if a.hasAliases, err = r.db.FoundryLoadHasAliases(ctx, job.LoadID); err != nil {
			return nil, retry("could not read review decisions; Helix will retry", err)
		}
		a.keyed = true
	}
	if !a.hasAliases {
		return nil, nil
	}
	words := namewords.NewText(string(text))
	var out []*model.FoundryReviewDecision
	for keys := range slices.Chunk(words.Keys(), foundrystore.FoundryAliasKeysPerRead) {
		page, err := r.db.ListFoundryLoadAliasesNamed(ctx, job.LoadID, keys)
		if err != nil {
			return nil, retry("could not read review decisions; Helix will retry", err)
		}
		for _, d := range page {
			if words.Writes(*d.NormName) {
				out = append(out, d)
			}
		}
	}
	return out, nil
}

// sendSplit sends documents in one Extract, as send does, or, past what one
// takes (failure.TooLarge: more decisions of their documents than an Extract
// takes, their aliases included, or more bytes), in halves, in their order,
// each split again while it is too large: since contract 4.23.0 an Extract
// carries the aliases its documents write, so fewer documents carry fewer,
// and a load needs any number of Extracts but never one past the caps. The
// first goes as requestID and call, each later one numbered after them
// (requestID:2, call:2, ...). Each may spend what the earlier ones left of
// maxUSD, and every one goes, with nothing left to spend if need be, as one
// Extract of them all would have read every document. Each Extract's remove
// is its documents replace names, which the engine takes out and reads
// again in place. A document with saved
// work commits at $0 (exhausted says some Extract's budget ran out). A
// single document whose own decisions (its resolves, approvals and the
// aliases it writes) are past the caps is recorded failed, too_large, never
// retried (one replace names, a remap's read again, keeps what the load read
// of it, and its read again ends), and the rest go on: an ontology links any number of names, and
// one document that writes more than an Extract carries must not stop the
// load. One past the agent's message limit, or past it with what every
// Extract carries (the version, its value decisions), fails the job, as no
// smaller Extract sends less of that. sent says an Extract went: one that
// recorded every document too_large sent none, so the run's sweep is owed.
func (r *runner) sendSplit(ctx context.Context, job *model.FoundryGraphJob, def engine.Definition, binding graphproxy.Binding,
	target engine.HelixTarget, ontologyVersion model.LoadLabel, requestID, call string, documents []engine.ExtractDocument,
	replace map[string]bool, maxUSD float64, providers []string, a *attempt) (exhausted, sent bool, err error) {
	count, start := 0, a.spent
	var each func(batch []engine.ExtractDocument) error
	each = func(batch []engine.ExtractDocument) error {
		id, name := requestID, call
		if count > 0 {
			n := strconv.Itoa(count + 1)
			id, name = requestID+":"+n, call+":"+n
		}
		left := max(maxUSD-float64(a.spent-start)/1e6, 0)
		var remove []string
		for _, d := range batch {
			if replace[d.DocID] {
				remove = append(remove, d.DocID)
			}
		}
		ran, err := r.send(ctx, job, def, binding, target, ontologyVersion, id, name, batch, remove, left, providers, a)
		var f *failure
		switch {
		case err == nil:
			count++
			exhausted = exhausted || ran
			return nil
		case !errors.As(err, &f) || !f.TooLarge:
			return err
		case len(batch) > 1:
			if err := each(batch[:len(batch)/2]); err != nil {
				return err
			}
			return each(batch[len(batch)/2:])
		case len(batch) == 0 || f.Bytes:
			// The load's value decisions alone are past what an Extract takes,
			// or the request past the agent's message limit.
			return err
		}
		if _, shared := r.decisions(ctx, job, def.OntologyTOML, nil, a); shared != nil {
			return shared
		}
		doc := batch[0].DocID
		if replace[doc] {
			// The load holds what it read of it before: it keeps that, and
			// the read again it was owed ends, as no Extract takes it.
			log.From(ctx).Warn("graph job: a document to read again is too large for an Extract; the load keeps what it read",
				"job", job.ID, "document", doc, "err", f.Message)
			return r.endRemap(ctx, job, doc, a)
		}
		log.From(ctx).Warn("graph job: a document is too large for an Extract", "job", job.ID, "document", doc, "err", f.Message)
		err = r.db.RecordFoundryDocumentExtraction(ctx, job.ID, r.workerID, &model.FoundryDocumentExtraction{
			DocumentID: doc, Status: model.FoundryExtractionFailed,
			Error: &model.FoundryExtractionError{Code: model.FoundryExtractionTooLarge, Retryable: false},
		}, false)
		if errors.Is(err, foundrystore.ErrNotFound) {
			return retry("the job's lease was lost", err)
		}
		if err != nil {
			return retry("could not record a document; Helix will retry", err)
		}
		return nil
	}
	err = each(documents)
	return exhausted, count > 0, err
}

// everyDocument stages every document's saved model work (stage), as a load
// or an extract does: what replays costs nothing.
func everyDocument(string) bool { return true }

// saveArtifact stores a document's model output so a later run replays it.
// A failure costs only a later run's model calls, so it is logged, not fatal.
func (r *runner) saveArtifact(ctx context.Context, job *model.FoundryGraphJob, e json.RawMessage, sent map[string]bool, saved map[string]string) {
	artifact, err := engine.DecodeArtifact(e)
	if err != nil || !sent[artifact.DocID] {
		log.From(ctx).Warn("graph job: ignored an artifact", "job", job.ID, "err", err)
		return
	}
	key, ok := document.ArtifactKey(job.WorkspaceID, artifact.DocID, artifact.Key)
	if !ok {
		log.From(ctx).Warn("graph job: ignored an artifact with an unusable key", "job", job.ID, "document", artifact.DocID)
		return
	}
	if err := r.documents.PutArtifact(ctx, key, []byte(artifact.JSON)); err != nil {
		log.From(ctx).Warn("graph job: save artifact failed", "job", job.ID, "document", artifact.DocID, "err", err)
		return
	}
	saved[artifact.DocID] = key
}

// recordDocument stores how a document of sent, which it then leaves, ended, with what it spent, which
// the attempt counts, and ends the read again a remap owed it
// (attempt.remaps), whatever its outcome. A document whose model call failed keeps the code
// model; when the failure is the workspace's own provider's that every
// document would meet (its key, account, models or endpoint), the load then
// stops as partial, worded as ai.DocumentFailure says, and the documents it
// didn't reach wait for the next load.
//
// What the run did with each release decision sent with the document
// (released) is recorded on the load's decisions with it. A document a resend
// job sent ends its request too (attempt.resends), and one the engine failed
// there is recorded nowhere but on its decisions: its row says what its
// commit put in the load, which a failure to send it again doesn't change,
// and resend ends its request once the run has. A decision a resend sent that the engine's event says
// nothing of is refused as unanswered, so its card never waits for a word
// that isn't coming.
func (r *runner) recordDocument(ctx context.Context, job *model.FoundryGraphJob, e json.RawMessage, sent map[string]bool,
	artifacts map[string]string, released map[string]sentRelease, resolved ai.Resolved, a *attempt) error {
	event, err := engine.DecodeDocumentEvent(e)
	if err != nil {
		return permanent("the ontology agent sent a document Helix can't read", err)
	}
	if !sent[event.DocID] {
		log.From(ctx).Warn("graph job: ignored a document it did not send", "job", job.ID, "document", event.DocID)
		return nil
	}
	delete(sent, event.DocID)
	if o := a.fills[event.DocID]; o != nil {
		return r.recordFill(ctx, job, event, o, resolved, a)
	}
	c, u := event.Counts, event.Usage
	if c.ReleaseRefused+c.ReleaseMissed > 0 {
		log.From(ctx).Warn("graph job: an approved claim wasn't written", "job", job.ID, "document", event.DocID,
			"refused", c.ReleaseRefused, "missed", c.ReleaseMissed)
	}
	// A release moved these from the reviews the commit counted. What they
	// became is counted below, by decision: c.Released counts reviews, and
	// several can hold one claim, which is written as one fact. An
	// already_ingested event counts nothing, whatever it released.
	moved := min(c.Released, c.Reviews)
	extraction := &model.FoundryDocumentExtraction{
		DocumentID: event.DocID, Status: model.FoundryExtractionExtracted,
		Counts: model.FoundryExtractionCounts{
			Attributes: int(c.Attributes), AttributeReviews: int(c.AttributeReviews), PropConflicts: int(c.PropConflicts),
			Created: int(c.Created), IdentifiersUnverified: int(c.IdentifiersUnverified), AttributesOverEntries: int(c.AttributesOverEntries),
			ResolvedUser: int(c.Resolved.User), ResolvedAdjudicated: int(c.Resolved.Adjudicated),
			ResolvedIdentifier: int(c.Resolved.Identifier), ResolvedName: int(c.Resolved.Name),
			ResolvedAlias: int(c.Resolved.Alias), ResolvedCreated: int(c.Resolved.Created), ResolvedCarried: int(c.Resolved.Carried),
			Sections: int(event.Sections), Entities: int(c.Entities), Mentions: int(c.Mentions), Facts: int(c.Facts),
			Reviews: int(c.Reviews - moved), Unresolved: int(c.Unresolved), Rejected: int(c.Rejected),
		},
		USDMicros: int64(u.USDMicros), InputTokens: int64(u.InputTokens), OutputTokens: int64(u.OutputTokens),
		Released: int(c.Released),
	}
	if key, ok := artifacts[event.DocID]; ok {
		extraction.ArtifactKey = &key
	}
	extraction.SettlesNames = a.replayed[event.DocID]
	if a.sample[event.DocID] {
		sampleDocuments.WithLabelValues(strconv.FormatBool(u.Replayed)).Inc()
	}
	// What became of each name decision is the document's, kept on its row;
	// the store also records a resolve's word on its own document on the
	// load's copy the load waits to settle (store.SettleFoundryReviews).
	refused := 0
	for _, n := range event.Names {
		nameOutcomes.WithLabelValues(string(n.Decision), string(n.Outcome.Kind), string(n.Outcome.Reason)).Inc()
		if n.Outcome.Kind == model.FoundryNameRefused {
			refused++
		}
		extraction.Names = append(extraction.Names, model.FoundryDocumentName{
			Decision: n.Decision, Type: n.Type, NormName: n.NormName, DecisionID: n.DecisionID, Outcome: n.Outcome.Kind, Reason: n.Outcome.Reason,
		})
	}
	if refused > 0 {
		log.From(ctx).Info("graph job: a document's names were not settled", "job", job.ID, "document", event.DocID,
			"refused", refused, "names", len(event.Names))
	}
	said := map[string]bool{}
	for _, release := range event.Releases {
		of, ok := released[release.DecisionID]
		if !ok || of.doc != event.DocID {
			log.From(ctx).Warn("graph job: the ontology agent said what became of a release Helix didn't send with the document", "job", job.ID,
				"document", event.DocID, "decision", release.DecisionID)
			continue
		}
		said[release.DecisionID] = true
		releases.WithLabelValues(string(release.Outcome.Kind), release.Outcome.Reason).Inc()
		// A decision written is one claim written: one fact, however many
		// reviews held it. One taken back moves that back as the store
		// records it, knowing whether the load had recorded it written.
		if !of.withdraw && release.Outcome.Kind == model.FoundryReleaseOutcomeWritten {
			extraction.Counts.Facts++
		}
		extraction.Releases = append(extraction.Releases, model.FoundryReleaseOutcome{
			DecisionID: release.DecisionID, StatementHash: of.hash, Withdraw: of.withdraw, Kind: release.Outcome.Kind, Reason: release.Outcome.Reason,
		})
	}
	owed := a.resends[event.DocID]
	if owed != nil && event.Outcome.Kind != engine.OutcomeFailed {
		for id, of := range released {
			if of.doc != event.DocID || said[id] {
				continue
			}
			log.From(ctx).Error("graph job: the ontology agent said nothing of a release sent with a document", "job", job.ID,
				"document", event.DocID, "decision", id)
			extraction.Releases = append(extraction.Releases, model.FoundryReleaseOutcome{
				DecisionID: id, StatementHash: of.hash, Withdraw: of.withdraw, Kind: model.FoundryReleaseOutcomeRefused, Reason: model.FoundryReleaseUnanswered,
			})
		}
	}
	if owed != nil && event.Outcome.Kind == engine.OutcomeFailed {
		log.From(ctx).Warn("graph job: the ontology agent failed a document sent again", "job", job.ID, "document", event.DocID,
			"code", event.Outcome.Code, "retryable", event.Outcome.Retryable)
		// Its row stays as the load wrote it. The engine took back its
		// withdraws before it read the document, and its event says what
		// became of each (contract 4.16.0); one it failed because the load
		// holds the document with other text refuses each of its releases
		// as document_changed (contract 4.17.0). Approvals it says nothing
		// of wait to be refused as document_failed. What a stopped run's
		// settling wrote of its names joins the row's (contract 4.22.0).
		err := r.db.RecordFoundryReleaseOutcomes(ctx, job.ID, r.workerID, event.DocID, extraction.Releases, extraction.Names)
		if errors.Is(err, foundrystore.ErrNotFound) {
			return retry("the job's lease was lost", err)
		}
		if err != nil {
			return retry("could not record a document sent again; Helix will retry", err)
		}
		a.resendFailed[event.DocID] = true
		a.progress.DocumentsDone++
		return r.update(ctx, job, model.FoundryGraphJobDocuments, a)
	}
	switch event.Outcome.Kind {
	case engine.OutcomeOutOfScope:
		extraction.Status = model.FoundryExtractionOutOfScope
	case engine.OutcomeDuplicate:
		of := event.Outcome.Of
		extraction.Status, extraction.DuplicateOf = model.FoundryExtractionDuplicate, &of
	case engine.OutcomeFailed:
		extraction.Status = model.FoundryExtractionFailed
		extraction.Error = &model.FoundryExtractionError{
			Code: model.FoundryExtractionErrorCode(event.Outcome.Code), Retryable: event.Outcome.Retryable,
			ModelFailure: string(event.Outcome.ModelFailure),
		}
	}
	keep := event.Outcome.Kind == engine.OutcomeAlreadyIngested
	err = r.db.RecordFoundryDocumentExtraction(ctx, job.ID, r.workerID, extraction, keep)
	if errors.Is(err, foundrystore.ErrNotFound) {
		return retry("the job's lease was lost", err)
	}
	if err != nil {
		return retry("could not record a document; Helix will retry", err)
	}
	for _, o := range owed {
		err := r.db.EndFoundryLoadResend(ctx, job.ID, r.workerID, model.FoundryResendEnd{
			DocumentID: o.DocumentID, Reason: o.Reason, Requests: o.Requests,
		})
		if errors.Is(err, foundrystore.ErrNotFound) {
			return retry("the job's lease was lost", err)
		}
		if err != nil {
			return retry("could not record a document sent again; Helix will retry", err)
		}
	}
	delete(a.resends, event.DocID)
	if err := r.endRemap(ctx, job, event.DocID, a); err != nil {
		return err
	}
	a.progress.DocumentsDone++
	a.spent += extraction.USDMicros
	if err := r.update(ctx, job, model.FoundryGraphJobDocuments, a); err != nil {
		return err
	}
	if f := event.Outcome.ModelFailure; f != "" {
		cause := fmt.Errorf("document %s: the model failed: %s", event.DocID, f)
		c, stop := ai.DocumentFailure(resolved, f)
		if stop {
			// Ends the load as partial, as a spent budget does: what is in stays.
			return &failure{Budget: true, Model: true, Message: c.Message, Err: cause}
		}
		c.Logged(ctx, cause)
	}
	return nil
}

// writeFile writes body to path whole, making its directory.
func writeFile(path string, body io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, body); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
