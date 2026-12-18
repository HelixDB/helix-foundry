package store

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/pkg/log"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// A load owes the engine a document again (foundry_load_resends) when
// something of the document that the load holds changed after its commit: a
// person's approval of a claim its review holds back, which joins the load's
// decisions as it is settled (settleRelease). A resend job sends each
// owed document again, and the engine writes what the approval releases from
// the review the load keeps, asking no model (contract 4.17.0; through
// 4.16.0 it replayed the document's saved extraction); the document never
// leaves the load. One
// job at a time writes an ontology's database, so an approval that lands
// while a job is live stays owed, and that job's end queues the resend
// (queueAfterFoundryGraphJob).
//
// A load owes the engine its own decisions again (model.FoundryResendDecisions,
// a row that names no document) when its list of value decisions changed: a
// person chose a value of a property (settleValue) or took a choice
// back (DeleteFoundryReviewDecision). Every Extract of a load carries all of
// its value decisions, and the engine sets each and withdraws those it is no
// longer sent, so the same job answers it, with an Extract of no documents
// when no document is owed. The engine reports nothing of a value decision:
// one is applied (model.FoundryValueApplied) once an Extract that carried the
// list has ended, and that is all a load says of it. A value decision is a
// statement of its property from when it was decided, weighed by date and
// never by the order it arrived in, so a load it was applied to in place
// holds what a rebuild with the same decisions holds. The engine keeps a
// decision once, by its id, so a property decided again with another value
// is a new decision (settleValue). One taken back stays in the list,
// marked removed and sent in no Extract, until the request ends: the load
// holds its value until then, and the access rules read the list.
//
// From contract 4.14.0 a load brought up to date this way holds what a
// rebuild given the same decisions makes, on a link that holds one value
// too: of the link's approvals the last decided (decided_at, the same in
// every Extract that sends it) is a decision of the link, which outranks
// commit order. It takes effect from its quote's date, the one the quote
// gives or else its document's, and from decided_at's day only for a quote
// with neither; a quote dated after the load recorded it beats nothing until
// that date. It beats undated statements and those dated up to then,
// whichever commits first; a statement dated later, an earlier approval's
// quote included, still holds the link. Each load still says what it made of
// an approval (applied_status).
//
// From contract 4.16.0 an approval a load may have written is taken back from
// it when its decision goes (a person took it back, approved the claim anew
// under another id, or rejected it): the load's copy becomes a withdraw
// (model.FoundryReviewWithdraw, withdrawFoundryReleases), owed with its
// document as an approval is, and the same resend sends it. The engine takes
// back what the release wrote, before any document is read and with no model
// call, so the load holds what one that never had the approval holds, and
// says what it did (withdrawn, not_written, or refused). A copy the load
// never wrote is only deleted, as before: there is nothing to take back.

// foundryResendIn is the SQL condition that column (a request's reason, such
// as w.reason) is one of reasons, which are this binary's own constants.
func foundryResendIn(column string, reasons []model.FoundryResendReason) string {
	quoted := make([]string, len(reasons))
	for i, r := range reasons {
		quoted[i] = "'" + string(r) + "'"
	}
	return column + " IN (" + strings.Join(quoted, ", ") + ")"
}

// foundryResendsPerInsert is the most documents one statement of
// oweFoundryResends owes: three placeholders each, well under MySQL's 65,535
// a statement, as every document that asks about a name (a read the engine
// indexes from contract 4.24.0) may be owed at once.
const foundryResendsPerInsert = 5000

// oweFoundryResends owes each of documentIDs a resend into loadID for reason,
// or owes it again: a request a running job hasn't read stays owed when that
// job ends the one it did read. One statement for each
// foundryResendsPerInsert of them, in the caller's transaction. The caller
// holds the ontology's lock.
func (s *mysqlDB) oweFoundryResends(ctx context.Context, loadID string, reason model.FoundryResendReason, documentIDs []string) error {
	for part := range slices.Chunk(documentIDs, foundryResendsPerInsert) {
		args := make([]any, 0, 3*len(part))
		for _, doc := range part {
			args = append(args, loadID, doc, string(reason))
		}
		rows := strings.TrimSuffix(strings.Repeat("(?, ?, ?), ", len(part)), ", ")
		if _, err := s.db.ExecContext(ctx, `INSERT INTO foundry_load_resends (load_id, document_id, reason) VALUES `+rows+`
ON DUPLICATE KEY UPDATE status='owed', requests=requests+1, requested_at=NOW(6), ended_at=NULL, job_id=NULL`, args...); err != nil {
			return err
		}
	}
	return nil
}

// foundryMayHaveWritten is the SQL condition that a load's copy (alias t) of
// a release may be written in that load: the engine said so; the job that
// sent it failed before its word was recorded (unconfirmed); the load copied
// it when it was created and holds its document extracted, with no job's
// word on it (an engine before contract 4.12.0 said nothing of releases);
// or a job of the load is in flight (foundryInFlight), whatever the copy's
// status: it may be sending the copy now, a copy made with the load and not
// yet sent included, or have sent it in an attempt whose word was never
// recorded. Any other copy is written nowhere: no job sent it, or the engine
// refused it or found no claim for it. It is never NULL, so NOT of it holds
// of every copy it doesn't: a copy no job reported on has no status.
func foundryMayHaveWritten(t string) string {
	return `COALESCE(` + t + `.applied_status='written'
  OR ` + t + `.applied_status IN ('pending', 'carried') AND ` + t + `.applied_reason IS NOT NULL
  OR ` + t + `.applied_status IS NULL AND EXISTS (SELECT 1 FROM foundry_load_extractions e
    WHERE e.load_id=` + t + `.load_id AND e.document_id=` + t + `.doc_id AND e.status='extracted')
  OR ` + foundryInFlight(t+".load_id") + `, FALSE)`
}

// foundryInFlight is the SQL condition that a job of the load `load` (a
// column or a placeholder), of one of kinds or of any kind, is in flight: the
// ontology's live job, of this load, running, or queued again after an
// attempt started (a retry, or one requeued for documents that came during
// it); or a job of this load cancelled while an attempt ran, until that
// attempt's lease ends (cancelLiveFoundryGraphJob). An attempt may have sent
// the engine the load's decisions, and the engine written some, with no word
// of it recorded: the next attempt sends what the list then holds, and
// absence never takes anything back. Two lookups by key, whatever the number
// of jobs the load has had: the live job through the ontology's live-job key
// (foundry_load_jobs_active_uq), a cancelled one through
// foundry_load_jobs_writing_idx.
func foundryInFlight(load string, kinds ...model.FoundryGraphJobKind) string {
	kind := ""
	if len(kinds) > 0 {
		names := make([]string, 0, len(kinds))
		for _, k := range kinds {
			names = append(names, "'"+string(k)+"'")
		}
		kind = ` AND j.kind IN (` + strings.Join(names, ", ") + `)`
	}
	return `(EXISTS (SELECT 1 FROM foundry_loads fl JOIN foundry_load_jobs j ON j.ontology_id=fl.ontology_id AND j.active_key=1
    WHERE fl.id=` + load + ` AND j.load_id=fl.id AND (j.status='running' OR j.status='queued' AND j.started_at IS NOT NULL)` + kind + `)
  OR EXISTS (SELECT 1 FROM foundry_load_jobs j WHERE j.load_id=` + load + ` AND j.status='cancelled' AND j.lease_until > NOW(6)` + kind + `))`
}

// withdrawFoundryReleases takes the releases of load loadID that where (SQL
// over alias t, with args) names out of its list: each the load may have
// written (foundryMayHaveWritten) becomes a withdraw of
// it, waiting (pending), and its document is owed a resend
// (model.FoundryResendApproval), which sends it to the engine; the others
// are deleted, as nothing of them is in the load. A withdraw keeps the
// release's id, time, claim and statement, as the engine takes back what
// that decision wrote, so the list never holds both for one id. It keeps
// whether the load had recorded the release written (was_written), which
// tells what the engine's later word, or its silence, means
// (model.FoundryDecisionApplied.After, EndFoundryLoadResend). withdrew
// reports a withdraw made here. Its caller queues the resend
// (queueFoundryResendBehind), or is the carry that comes before one. The
// caller holds the ontology's lock.
func (s *mysqlDB) withdrawFoundryReleases(ctx context.Context, loadID, where string, args []any) (withdrew bool, err error) {
	scope := append([]any{loadID}, args...)
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT t.doc_id FROM foundry_load_decisions t
WHERE t.load_id=? AND t.kind='release' AND (`+where+`) AND `+foundryMayHaveWritten("t")+` ORDER BY t.doc_id`, scope...)
	if err != nil {
		return false, err
	}
	var documents []string
	for rows.Next() {
		var doc string
		if err := rows.Scan(&doc); err != nil {
			_ = rows.Close()
			return false, err
		}
		documents = append(documents, doc)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	if len(documents) > 0 {
		// was_written first: MySQL assigns left to right, and it reads the
		// release's status before the withdraw's replaces it.
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_load_decisions t
SET t.was_written=(t.applied_status <=> 'written'), t.kind=?, t.applied_status=?, t.applied_reason=NULL, t.applied_at=NULL
WHERE t.load_id=? AND t.kind='release' AND (`+where+`) AND `+foundryMayHaveWritten("t"),
			append([]any{string(model.FoundryReviewWithdraw), string(model.FoundryReleasePending)}, scope...)...); err != nil {
			return false, err
		}
	}
	if _, err := s.db.ExecContext(ctx, `DELETE t FROM foundry_load_decisions t WHERE t.load_id=? AND t.kind='release' AND (`+where+`)`, scope...); err != nil {
		return false, err
	}
	return len(documents) > 0, s.oweFoundryResends(ctx, loadID, model.FoundryResendApproval, documents)
}

// carryFoundryReleases brings the ontology's current load the release
// decisions saved for claims its list has no word on: those settled while
// another load was current, as during this one's writing, which its creation
// could not copy. Each whose document the load holds an extraction of joins
// the list as carried, and that document is owed a resend. One whose
// document the load has not extracted (it is a duplicate there, out of the
// load's scope, failed, deleted, or yet to be read) stays out of the list:
// nothing could say what became of it, and a decision in the list that waits
// is one a reader waits for. It is carried by the first job end that finds
// its document extracted, as after the extract that reads it. A claim the
// list already has a decision for, by its key or by the statement at its
// place (as the engine binds a release), is left as it is, whatever its id;
// so is a decision the list holds a copy of under the key its claim had
// before it was approved again (settleRelease).
//
// A release of a claim the ontology holds a rejection of (foundryClaimAt) is
// never carried, and a copy of one the list has not written goes: the load
// list never sends it (ListFoundryLoadDecisions), so it would wait for good,
// owing its document a resend at every job's end. Only rows saved before a
// rejection took a claim's approvals under every key, or by an older binary,
// are such.
//
// First the list gives up the releases whose decision is gone, or whose
// claim the ontology holds a rejection of (withdrawFoundryReleases): one the
// load may have written becomes a withdraw, which the resend sends, and the
// rest are deleted. Removing or replacing a decision takes it from the load
// that is current then (DeleteFoundryReviewDecision, settleRelease),
// so a copy is left behind in a load that was not: one being written then,
// which copied the approval as it was created and may have written it, or
// one made current again later. So is a copy an older binary's removal
// left, written or not: from contract 4.16.0 a written one is taken back
// here, as a removal now takes it back. A resend sends every release its
// load's list holds of a document, and every resend job is queued through
// here (queueFoundryResend), so none sends an approval a person took back.
// A withdraw that waits with nothing owed for it (its job failed, and the
// end of the next job of the ontology cleared that: FinishFoundryGraphJob)
// is owed again here, so none waits for good. The caller holds the
// ontology's lock, and no job is live.
func (s *mysqlDB) carryFoundryReleases(ctx context.Context, o *model.FoundryOntology) error {
	if o.CurrentLoadID == nil {
		return nil
	}
	loadID := *o.CurrentLoadID
	if _, err := s.withdrawFoundryReleases(ctx, loadID, `t.id NOT IN (SELECT id FROM foundry_review_decisions WHERE ontology_id=?) OR `+
		foundryRejected("t", "?"), []any{o.ID, o.ID}); err != nil {
		return err
	}
	// Two anti-joins, each on an index (the list's primary key, and its
	// documents' index), where one with an OR would scan the list for each
	// decision.
	columns := "r." + strings.ReplaceAll(foundryReviewDecisionColumns, ", ", ", r.")
	if _, err := s.db.ExecContext(ctx, `INSERT INTO foundry_load_decisions (load_id, `+foundryReviewDecisionColumns+`, applied_status)
SELECT ?, `+columns+`, 'carried' FROM foundry_review_decisions r
JOIN foundry_load_extractions e ON e.load_id=? AND e.document_id=r.doc_id AND e.status='extracted'
WHERE r.ontology_id=? AND r.kind='release' AND NOT `+foundryRejected("r", "r.ontology_id")+`
  AND NOT EXISTS (SELECT 1 FROM foundry_load_decisions l WHERE l.load_id=? AND l.id=r.id)
  AND NOT EXISTS (SELECT 1 FROM foundry_load_decisions l WHERE l.load_id=? AND l.kind='release' AND l.doc_id=r.doc_id
    AND l.claim_section=r.claim_section AND l.claim_start=r.claim_start AND l.claim_end=r.claim_end
    AND (l.claim_key=r.claim_key OR l.statement_hash=r.statement_hash))`, loadID, loadID, o.ID, loadID, loadID); err != nil {
		return err
	}
	// A document whose row left extracted since (a failure recorded over it)
	// is owed nothing until it is extracted again, and a decision whose job
	// failed (applied_reason) is not sent again unasked.
	_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_load_resends (load_id, document_id, reason)
SELECT DISTINCT l.load_id, l.doc_id, ? FROM foundry_load_decisions l
JOIN foundry_load_extractions e ON e.load_id=l.load_id AND e.document_id=l.doc_id AND e.status='extracted'
WHERE l.load_id=? AND l.kind='release' AND l.applied_status='carried' AND l.applied_reason IS NULL
  AND NOT EXISTS (SELECT 1 FROM foundry_load_resends w WHERE w.load_id=l.load_id AND w.document_id=l.doc_id AND w.reason=? AND w.status='owed')
ON DUPLICATE KEY UPDATE status='owed', requests=requests+1, requested_at=NOW(6), ended_at=NULL, job_id=NULL`,
		string(model.FoundryResendApproval), loadID, string(model.FoundryResendApproval))
	if err != nil {
		return err
	}
	// A withdraw is owed whether or not its document is extracted: the
	// resend refuses one it can't send (document_unread, document_gone), so
	// it never waits for good.
	_, err = s.db.ExecContext(ctx, `INSERT INTO foundry_load_resends (load_id, document_id, reason)
SELECT DISTINCT l.load_id, l.doc_id, ? FROM foundry_load_decisions l
WHERE l.load_id=? AND l.kind='withdraw' AND l.applied_status='pending' AND l.applied_reason IS NULL
  AND NOT EXISTS (SELECT 1 FROM foundry_load_resends w WHERE w.load_id=l.load_id AND w.document_id=l.doc_id AND w.reason=? AND w.status='owed')
ON DUPLICATE KEY UPDATE status='owed', requests=requests+1, requested_at=NOW(6), ended_at=NULL, job_id=NULL`,
		string(model.FoundryResendApproval), loadID, string(model.FoundryResendApproval))
	return err
}

// carryFoundryValues brings the ontology's current load the value decisions
// saved while another load was current, as during this one's writing, which
// its creation could not copy: each the list lacks joins it as carried, and
// one the list holds of a property since decided anew, under another id,
// gives way to what was chosen last, so the list never decides a property
// twice, which the engine refuses; so does one a person took back that the
// load was not yet told of (model.FoundryValueRemoved). The decision that
// takes a copy's place keeps the documents that copy was decided from, so
// the property is withheld from no fewer readers. Then the load owes the
// engine its decisions again (model.FoundryResendDecisions). A value decision
// names no document, so there is none to wait for: the resend that follows
// carries every one, and none is left waiting.
//
// A copy under the id of the decision that stands, from another time, is
// left as it is: before a changed value had a new id the load read another
// value under that id, and the engine, which keeps a decision once by its
// id, would set nothing if it were sent the new one. That load says nothing
// of the decision (ListFoundryDecisionsApplied) until it is chosen again
// there, as a new decision.
//
// A value that waits, or one taken back, with nothing owed for it is owed
// here: an older binary ends the load's own request unsent (it reads it as a
// document that is gone), and a job that was requeued in place of its end
// queued nothing. One whose job failed is not owed again until the next job
// ends (FinishFoundryGraphJob). The caller holds the ontology's lock.
func (s *mysqlDB) carryFoundryValues(ctx context.Context, o *model.FoundryOntology) error {
	if o.CurrentLoadID == nil {
		return nil
	}
	loadID := *o.CurrentLoadID
	if _, err := s.db.ExecContext(ctx, `INSERT IGNORE INTO foundry_review_decision_documents (decision_id, document_id)
SELECT r.id, dd.document_id FROM foundry_load_decisions l
JOIN foundry_review_decisions r ON r.ontology_id=? AND r.kind='prop' AND r.type=l.type AND r.entity_key=l.entity_key AND r.prop=l.prop AND r.id<>l.id
JOIN foundry_review_decision_documents dd ON dd.decision_id=l.id
WHERE l.load_id=? AND l.kind='prop'`, o.ID, loadID); err != nil {
		return err
	}
	replaced, err := s.db.ExecContext(ctx, `DELETE l FROM foundry_load_decisions l
JOIN foundry_review_decisions r ON r.ontology_id=? AND r.kind='prop' AND r.type=l.type AND r.entity_key=l.entity_key AND r.prop=l.prop
WHERE l.load_id=? AND l.kind='prop' AND r.id<>l.id`, o.ID, loadID)
	if err != nil {
		return err
	}
	columns := "r." + strings.ReplaceAll(foundryReviewDecisionColumns, ", ", ", r.")
	carried, err := s.db.ExecContext(ctx, `INSERT INTO foundry_load_decisions (load_id, `+foundryReviewDecisionColumns+`, applied_status)
SELECT ?, `+columns+`, 'carried' FROM foundry_review_decisions r
LEFT JOIN foundry_load_decisions l ON l.load_id=? AND l.id=r.id
WHERE r.ontology_id=? AND r.kind='prop' AND l.id IS NULL`, loadID, loadID, o.ID)
	if err != nil {
		return err
	}
	var changed int64
	for _, res := range []sql.Result{replaced, carried} {
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		changed += n
	}
	if changed == 0 {
		var unowed bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM foundry_load_decisions
  WHERE load_id=? AND kind='prop' AND applied_status IN ('pending', 'carried', 'removed') AND applied_reason IS NULL)
AND NOT EXISTS (SELECT 1 FROM foundry_load_resends WHERE load_id=? AND document_id='' AND reason=? AND status='owed')`,
			loadID, loadID, string(model.FoundryResendDecisions)).Scan(&unowed); err != nil || !unowed {
			return err
		}
	}
	return s.oweFoundryResends(ctx, loadID, model.FoundryResendDecisions, []string{""})
}

// makeFoundryLoadCurrent makes loadID the ontology's current load, the load
// reads go to, and, when it was not, stops the fill the load it replaces
// had under way (model.FoundryFillLoadReplaced), asks for a full pass of its
// review cards and brings it the resolves its list lacks
// (carryFoundryResolves); a staged load becomes a user's (its origin user):
// every path that makes a load current comes here (a
// load job's end, SetCurrentFoundryLoad, an enrichment purge). The caller
// holds the ontology's lock, and has locked the live job's row, if any,
// before: a worker recording what became of a decision holds its job's row,
// then the decision's.
func (s *mysqlDB) makeFoundryLoadCurrent(ctx context.Context, o *model.FoundryOntology, loadID string) error {
	was := o.CurrentLoadID
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_ontologies SET current_load_id=? WHERE id=?`, loadID, o.ID); err != nil {
		return err
	}
	// A staged load made current is one a person loaded: no load staged and
	// pending is ever current.
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_loads SET origin='user' WHERE id=? AND origin='staged'`, loadID); err != nil {
		return err
	}
	o.CurrentLoadID = &loadID
	if was != nil && *was == loadID {
		return nil
	}
	// A fill applies to the current load only: the one it replaces stops
	// filling, ending what it owes, so it never resumes if made current again;
	// and a collect of its that saved a cursor starts over if it is, what its
	// pages owed ended (a fill of it applying stopped already).
	if was != nil {
		if err := s.stopFoundryFill(ctx, *was, "", model.FoundryFillLoadReplaced, ""); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_load_resends SET status='done', ended_at=NOW(6)
WHERE load_id=? AND reason=? AND status='owed'`, *was, string(model.FoundryResendLink)); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_heal_fills SET `+clearFoundryFillCursor+` WHERE load_id=? AND collect_after IS NOT NULL`,
			*was); err != nil {
			return err
		}
	}
	// The decisions and stored values its review cards were built against
	// may have changed while it was not current.
	if err := s.requestFoundryReviewPass(ctx, o.ID, loadID); err != nil {
		return err
	}
	// Its cards may have been indexed while a job wrote it, owing advice
	// that waited for it to be current.
	if err := s.oweFoundryReviewAdvice(ctx, o.WorkspaceID, o.ID, loadID); err != nil {
		return err
	}
	return s.carryFoundryResolves(ctx, o)
}

// carryFoundryResolves brings a load as it becomes the ontology's current
// one the resolve decisions (a person's choice of what a name of a document
// is) its list lacks: those saved while another load was current, as during
// this one's writing, which its creation could not copy. It runs only as a
// load becomes current (makeFoundryLoadCurrent). A resolve that asks about a
// name, settled while this load was current, joined the list then
// (settleResolve) and is held by id. One of a name this load links
// already, settled while it was current, was the next load's then
// (settleResolve, a name its load links already) and its list holds no copy of it as chosen:
// nothing records which load was current when, so made current again
// (another load current between) the load gets it as any other it lacks.
// The engine refuses it on its own document (bound), which its card shows,
// and, as an alias, it links the name in the load's other documents whose
// reviews ask about it.
//
// Each resolve the list holds no copy of by id joins it, with its name key,
// as a settle against this load would: the load owes its document a resend
// for a name (model.FoundryResendName). One that chose an entity (an alias of
// every document) joins as carried, and its document is owed whether or not
// the load holds it extracted: the resend job that sends that request first
// owes the documents of this load whose reviews ask about the name, which the
// store, in its transaction, has no Helix to read (ListFoundryCarriedAliases,
// OweFoundryAskingResends), and then the copy waits as pending, or, where the
// load holds no extraction of its document, with no status, as a copy the
// load was created with: the document's Extract carries it. A resolve of "not
// in data" reaches only its document: pending with its document owed where
// the load holds it extracted, else with no status.
//
// First the list gives up what a removal or a changed choice made while the
// load was not current left there, as each does to the current load: a copy
// whose decision is gone that waits or was refused goes (one the engine wrote
// stays, as what it wrote stays, and so does one the load was created with:
// DeleteFoundryReviewDecision); and a copy of a name of a document (type,
// document and name) that is not the decision that stands goes, whatever
// became of it, as the engine refuses an Extract that decides a name twice:
// one under another id (settleResolve), or under its id with another
// entity (a name the load links already, chosen again: its decision keeps its
// id, SettleFoundryReviewDecision). A copy the list holds by id of the same
// choice is left as it is.
//
// What it costs is the ontology's resolves, each probed on the list's
// primary key and its documents' index, once each time a load becomes
// current, as the load's creation copies every decision once. The caller
// holds the ontology's lock.
func (s *mysqlDB) carryFoundryResolves(ctx context.Context, o *model.FoundryOntology) error {
	loadID := *o.CurrentLoadID
	if _, err := s.db.ExecContext(ctx, `DELETE l FROM foundry_load_decisions l
LEFT JOIN foundry_review_decisions r ON r.ontology_id=? AND r.id=l.id
WHERE l.load_id=? AND l.kind='resolve' AND l.applied_status IN ('pending', 'carried', 'refused') AND r.id IS NULL`, o.ID, loadID); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE l FROM foundry_review_decisions r
JOIN foundry_load_decisions l ON l.load_id=? AND l.kind='resolve' AND l.doc_id=r.doc_id AND l.type=r.type AND l.norm_name=r.norm_name
WHERE r.ontology_id=? AND r.kind='resolve' AND (l.id<>r.id OR NOT (l.entity_key <=> r.entity_key))`, loadID, o.ID); err != nil {
		return err
	}
	// Owed before the copies join, so only what this carry brings is owed.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO foundry_load_resends (load_id, document_id, reason)
SELECT DISTINCT ?, r.doc_id, ? FROM foundry_review_decisions r
LEFT JOIN foundry_load_extractions e ON e.load_id=? AND e.document_id=r.doc_id AND e.status='extracted'
LEFT JOIN foundry_load_decisions h ON h.load_id=? AND h.id=r.id
WHERE r.ontology_id=? AND r.kind='resolve' AND h.id IS NULL AND (r.entity_key IS NOT NULL OR e.document_id IS NOT NULL)
ON DUPLICATE KEY UPDATE status='owed', requests=requests+1, requested_at=NOW(6), ended_at=NULL, job_id=NULL`,
		loadID, string(model.FoundryResendName), loadID, loadID, o.ID); err != nil {
		return err
	}
	columns := "r." + strings.ReplaceAll(foundryReviewDecisionColumns, ", ", ", r.")
	_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_load_decisions (load_id, `+foundryReviewDecisionColumns+`, name_key, applied_status)
SELECT ?, `+columns+`, r.name_key,
  CASE WHEN r.entity_key IS NOT NULL THEN 'carried' WHEN e.document_id IS NOT NULL THEN 'pending' END FROM foundry_review_decisions r
LEFT JOIN foundry_load_extractions e ON e.load_id=? AND e.document_id=r.doc_id AND e.status='extracted'
LEFT JOIN foundry_load_decisions h ON h.load_id=? AND h.id=r.id
WHERE r.ontology_id=? AND r.kind='resolve' AND h.id IS NULL`, loadID, loadID, loadID, o.ID)
	return err
}

// foundryAliasUnread is the SQL condition, with alias w's columns of a
// load's request (foundry_load_resends), that its document holds an alias
// carried to the load whose asking documents are yet to be owed
// (carryFoundryResolves): a resend sends no name of that document until they
// are (ListFoundryLoadResends). Driven by the request, on the index of the
// list's documents.
const foundryAliasUnread = `EXISTS (SELECT 1 FROM foundry_load_decisions c WHERE c.load_id=w.load_id AND c.kind='resolve'
  AND c.doc_id=w.document_id AND c.applied_status='carried' AND c.applied_reason IS NULL AND c.entity_key IS NOT NULL)`

// ListFoundryCarriedAliases reads at most limit aliases carried to a load
// whose asking documents are yet to be owed (carryFoundryResolves,
// settleResolve from another load), in
// id order: resolves that chose
// an entity, carried, with no job's word on them, whose document is owed a
// resend for a name. A resend job of the load reads them before it reads
// what is owed, and owes the documents of the load whose reviews ask about
// each one's name (OweFoundryAskingResends), which moves each on; the rest
// wait for the next job, their documents' names held back meanwhile
// (ListFoundryLoadResends). Driven by the load's owed requests
// (foundry_load_resends_owed_idx), each matched on the index of the list's
// documents: what it costs is bounded by what the load owes, not by its list.
func (s *mysqlDB) ListFoundryCarriedAliases(ctx context.Context, loadID string, limit int) ([]*model.FoundryReviewDecision, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT l."+strings.ReplaceAll(foundryReviewDecisionColumns, ", ", ", l.")+` FROM foundry_load_resends w
JOIN foundry_load_decisions l ON l.load_id=w.load_id AND l.kind='resolve' AND l.doc_id=w.document_id
WHERE w.load_id=? AND w.status='owed' AND w.reason=? AND l.applied_status='carried' AND l.applied_reason IS NULL AND l.entity_key IS NOT NULL
ORDER BY l.id LIMIT ?`, loadID, string(model.FoundryResendName), limit)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanFoundryReviewDecision)
}

// OweFoundryAskingResends owes the job's load a resend for a name
// (model.FoundryResendName) of each of documentIDs, the documents whose
// reviews ask about the name of the aliases aliasIDs carried to it
// (ListFoundryCarriedAliases), while workerID holds the job's lease and the
// load is the ontology's current one: owed reports it was. Each of those
// copies then waits as one settled against the load does: pending, its
// document's request sent next, or, where the load holds no extraction of
// its document, with no status, as a copy the load was created with (the
// document's Extract carries it, and its request ends refusing nothing). A
// load no longer current is owed none, as reads go to another load, and its
// copies stay carried, their documents' names held back, until it is current
// again and a resend of it owes them. Under the ontology's lock, then the
// job's row, the order a settle takes them, so the current load is the same
// throughout. ErrNotFound means the lease was lost or the ontology is gone,
// and nothing was owed.
func (s *mysqlDB) OweFoundryAskingResends(ctx context.Context, job *model.FoundryGraphJob, workerID string, aliasIDs, documentIDs []string) (owed bool, err error) {
	err = s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		o, err := tx.lockLiveFoundryOntology(ctx, job.WorkspaceID, job.OntologyID)
		if err != nil {
			return err
		}
		var loadID string
		if err := tx.db.QueryRowContext(ctx, `SELECT load_id FROM foundry_load_jobs`+ownedFoundryGraphJob+` FOR UPDATE`, job.ID, workerID).
			Scan(&loadID); err != nil {
			if err == sql.ErrNoRows {
				return ErrNotFound
			}
			return err
		}
		if o.CurrentLoadID == nil || *o.CurrentLoadID != loadID {
			return nil
		}
		owed = true
		if err := tx.oweFoundryResends(ctx, loadID, model.FoundryResendName, documentIDs); err != nil || len(aliasIDs) == 0 {
			return err
		}
		_, err = tx.db.ExecContext(ctx, `UPDATE foundry_load_decisions l
LEFT JOIN foundry_load_extractions e ON e.load_id=l.load_id AND e.document_id=l.doc_id AND e.status='extracted'
SET l.applied_status=IF(e.document_id IS NULL, NULL, 'pending')
WHERE l.load_id=? AND l.kind='resolve' AND l.applied_status='carried' AND l.applied_reason IS NULL AND l.id IN (`+idPlaceholders(len(aliasIDs))+`)`,
			append([]any{loadID}, toAnySlice(aliasIDs)...)...)
		return err
	})
	return owed, err
}

// queueFoundryResend queues job, a resend into the ontology's current load,
// when that load owes the engine one, first carrying over the approvals and
// the value decisions the load hasn't read (carryFoundryReleases,
// carryFoundryValues; resolves are carried as the load becomes current,
// carryFoundryResolves); queued reports whether it did. With unread a
// document's request held back for an alias carried to the load whose asking
// documents are yet to be owed (foundryAliasUnread) is owed as any other: a
// job reads that alias first. Without, it waits for a resend something else
// is owed, as after a resend of the load that failed (FinishFoundryGraphJob).
// The job is due after wait, which a request that comes meanwhile puts off
// again (queueFoundryResendBehind). The caller holds the ontology's lock and
// no job is live.
func (s *mysqlDB) queueFoundryResend(ctx context.Context, o *model.FoundryOntology, job *model.FoundryGraphJob, wait time.Duration,
	unread bool) (queued bool, err error) {
	if o.CurrentLoadID == nil {
		return false, nil
	}
	if err := s.carryFoundryReleases(ctx, o); err != nil {
		return false, err
	}
	if err := s.carryFoundryValues(ctx, o); err != nil {
		return false, err
	}
	loadID := *o.CurrentLoadID
	held := ""
	if !unread {
		// After a failed resend a move waits too: queued for it alone, a
		// move that fails would follow itself (failFoundryResends gives up
		// on one that keeps failing).
		held = ` AND NOT (w.reason='` + string(model.FoundryResendName) + `' AND ` + foundryAliasUnread + `) AND w.reason<>'` +
			string(model.FoundryResendMove) + `'`
	}
	var owed bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM foundry_load_resends w WHERE w.load_id=? AND w.status='owed' AND `+
		foundryResendIn("w.reason", model.FoundryResendKnown)+` AND NOT `+foundryResendIn("w.reason", model.FoundryResendExtracted)+held+
		` AND `+foundryResendLive+`)`,
		loadID).Scan(&owed); err != nil || !owed {
		return false, err
	}
	if job == nil || job.ID == "" {
		return false, fmt.Errorf("a load that owes a resend needs the resend job's id")
	}
	var versionID string
	if err := s.db.QueryRowContext(ctx, `SELECT version_id FROM foundry_loads WHERE id=?`, loadID).Scan(&versionID); err != nil {
		return false, err
	}
	job.WorkspaceID, job.OntologyID, job.VersionID, job.LoadID = o.WorkspaceID, o.ID, versionID, loadID
	job.Kind, job.Phase = model.FoundryGraphJobResend, model.FoundryGraphJobDocuments
	if err := s.insertFoundryGraphJob(ctx, job); err != nil {
		return false, err
	}
	if wait <= 0 {
		return true, nil
	}
	_, err = s.db.ExecContext(ctx, `UPDATE foundry_load_jobs SET next_attempt_at=NOW(6) + INTERVAL ? MICROSECOND WHERE id=?`,
		wait.Microseconds(), job.ID)
	return true, err
}

// queueFoundryResendBehind queues resend for what the ontology's current
// load was just owed, where no job is in its way. With no job live it is
// queued as a resend job of the load, due after model.FoundryResendSettle; a
// queued resend of the load is put off by as much instead, so requests that
// come together go in one job; a live delete gives way, as to a new load,
// and resumes after; any other live job's end queues the resend
// (queueAfterFoundryGraphJob). live is the ontology's live job, read before
// any decision's row was written: a worker recording what became of a
// decision holds its job's row first, so the two never wait on each other.
// queued reports a job queued here. The caller holds the ontology's lock.
func (s *mysqlDB) queueFoundryResendBehind(ctx context.Context, o *model.FoundryOntology, live, resend *model.FoundryGraphJob) (queued bool, err error) {
	switch {
	case live == nil:
	case live.Kind == model.FoundryGraphJobDelete:
		if err := s.cancelLiveFoundryGraphJob(ctx, o.ID, "a decision went first; the delete resumes after it"); err != nil {
			return false, err
		}
	case live.Kind == model.FoundryGraphJobResend && o.CurrentLoadID != nil && live.LoadID == *o.CurrentLoadID &&
		live.Status == model.FoundryGraphJobQueued:
		_, err := s.db.ExecContext(ctx, `UPDATE foundry_load_jobs
SET next_attempt_at=GREATEST(next_attempt_at, NOW(6) + INTERVAL ? MICROSECOND) WHERE id=? AND status='queued'`,
			model.FoundryResendSettle.Microseconds(), live.ID)
		return false, err
	default:
		return false, nil
	}
	return s.queueFoundryResend(ctx, o, resend, model.FoundryResendSettle, true)
}

// FoundryLoadDecisionsOwed returns the request a load owes the engine its
// value decisions for (model.FoundryResendDecisions), or nil when it owes
// none. A job reads it before it sends an Extract, so the request it ends is
// one every decision it sent was part of (EndFoundryLoadResend).
func (s *mysqlDB) FoundryLoadDecisionsOwed(ctx context.Context, loadID string) (*model.FoundryLoadResend, error) {
	r := &model.FoundryLoadResend{LoadID: loadID, Reason: model.FoundryResendDecisions}
	err := s.db.QueryRowContext(ctx, `SELECT requests FROM foundry_load_resends
WHERE load_id=? AND document_id='' AND reason=? AND status='owed'`, loadID, string(model.FoundryResendDecisions)).Scan(&r.Requests)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return r, err
}

// ListFoundryLoadResends returns the documents a load owes a resend, in the
// order a load sends its documents (ListPendingFoundryDocuments), so a
// resend's releases go in the order a fresh load's would; those that can't be
// sent (FoundryLoadResend.Document is nil) come last, each saying whether the
// load still holds its document (FoundryLoadResend.Unsendable). A document's
// request for a name waits, left out, while the document holds an alias
// carried to the load whose asking documents are yet to be owed
// (foundryAliasUnread): sent first, the engine's word on the alias would end
// its copy's wait before those documents were owed, and a load made current
// again would never owe them (OweFoundryAskingResends).
func (s *mysqlDB) ListFoundryLoadResends(ctx context.Context, loadID string) ([]*model.FoundryLoadResend, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT document_id, reason, requests FROM foundry_load_resends w
WHERE load_id=? AND status='owed' AND `+foundryResendIn("reason", model.FoundryResendDocuments)+` AND NOT (reason=? AND `+
		foundryAliasUnread+`) ORDER BY document_id, reason`,
		loadID, string(model.FoundryResendName))
	if err != nil {
		return nil, err
	}
	owed := map[string][]*model.FoundryLoadResend{}
	total := 0
	for rows.Next() {
		r := &model.FoundryLoadResend{LoadID: loadID}
		var reason string
		if err := rows.Scan(&r.DocumentID, &reason, &r.Requests); err != nil {
			_ = rows.Close()
			return nil, err
		}
		r.Reason = model.FoundryResendReason(reason)
		owed[r.DocumentID] = append(owed[r.DocumentID], r)
		total++
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil || total == 0 {
		return nil, err
	}
	// The documents the load can send again: uploaded, of its membership, and
	// extracted into it.
	docRows, err := s.db.QueryContext(ctx, "SELECT "+strings.Replace(foundryDocumentColumns, "d.set_id", "m.set_id", 1)+
		foundryLoadDocuments+`
 JOIN foundry_load_extractions e ON e.load_id=m.load_id AND e.document_id=d.id AND e.status='extracted'
 WHERE d.status='uploaded' AND EXISTS (SELECT 1 FROM foundry_load_resends w WHERE w.load_id=m.load_id AND w.document_id=d.id AND w.status='owed'
   AND `+foundryResendIn("w.reason", model.FoundryResendDocuments)+`)
 ORDER BY d.external_id IS NOT NULL, d.source_at DESC, d.created_at, d.id`, loadID)
	if err != nil {
		return nil, err
	}
	docs, err := scanAll(docRows, scanFoundryDocument)
	if err != nil {
		return nil, err
	}
	out := make([]*model.FoundryLoadResend, 0, total)
	for _, doc := range docs {
		for _, r := range owed[doc.ID] {
			r.Document = doc
			out = append(out, r)
		}
		delete(owed, doc.ID)
	}
	var unsendable []*model.FoundryLoadResend
	for _, rs := range owed {
		unsendable = append(unsendable, rs...)
	}
	if len(unsendable) == 0 {
		return out, nil
	}
	// Of those, the load still holds the uploaded ones of its membership:
	// what they lack is an extraction the load recorded, so the engine may
	// hold no review of them to write from.
	ids := make([]any, 0, len(owed))
	for id := range owed {
		ids = append(ids, id)
	}
	heldRows, err := s.db.QueryContext(ctx, `SELECT d.id FROM foundry_documents d
JOIN foundry_load_documents m ON m.document_id=d.id AND m.load_id=?
WHERE d.status='uploaded' AND d.id IN (`+idPlaceholders(len(ids))+`)`, append([]any{loadID}, ids...)...)
	if err != nil {
		return nil, err
	}
	held := map[string]bool{}
	for heldRows.Next() {
		var id string
		if err := heldRows.Scan(&id); err != nil {
			_ = heldRows.Close()
			return nil, err
		}
		held[id] = true
	}
	_ = heldRows.Close()
	if err := heldRows.Err(); err != nil {
		return nil, err
	}
	for _, r := range unsendable {
		r.Unsendable = model.FoundryReleaseDocumentGone
		if held[r.DocumentID] {
			r.Unsendable = model.FoundryReleaseDocumentUnread
		}
	}
	// Map order is random: by document, so two attempts end them alike.
	slices.SortFunc(unsendable, func(a, b *model.FoundryLoadResend) int {
		return cmp.Or(cmp.Compare(a.DocumentID, b.DocumentID), cmp.Compare(a.Reason, b.Reason))
	})
	return append(out, unsendable...), nil
}

// EndFoundryLoadResend ends a document's resend into the job's load, or the
// load's own (model.FoundryResendDecisions, no document), while workerID
// holds the job's lease; ErrNotFound means it lost it, and nothing was
// written. The row ends only if it is still the request the job read
// (end.Requests): one owed again meanwhile stays owed, and the job's end
// queues another resend. Ending the load's own request marks every value
// decision of the load that waited applied (model.FoundryValueApplied), one
// left unconfirmed by a failed job included: no value was decided or removed
// since the job read the request, so the Extract that just ended carried
// each of them. The ones taken back (model.FoundryValueRemoved) leave the
// list then: that Extract carried none of them, so the engine has withdrawn
// each, and the load no longer holds a value to withhold. With end.Unsaid
// the document's withdraws that wait stay waiting, unconfirmed with
// end.Refused as their reason: the run said nothing of them, and the engine
// may have refused one as well as taken it back
// (model.FoundryDecisionApplied.Unconfirmed says when a word can still
// come). With end.Refused,
// the document's release decisions, and withdraws never sent,
// that wait for the request are refused for that reason, as the engine said
// nothing of them; a request owed again since is not this job's to answer,
// so its decisions go on waiting for the job that sends them all. One left
// unconfirmed by a job that failed stays so: it may be written, which this
// refusal knows nothing of.
func (s *mysqlDB) EndFoundryLoadResend(ctx context.Context, jobID, workerID string, end model.FoundryResendEnd) error {
	if end.Unsaid && end.Refused == "" {
		return fmt.Errorf("a document's resend that said nothing of its withdraws needs the reason it gives them")
	}
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		var loadID string
		if err := tx.db.QueryRowContext(ctx, `SELECT load_id FROM foundry_load_jobs`+ownedFoundryGraphJob+` FOR UPDATE`, jobID, workerID).
			Scan(&loadID); err != nil {
			if err == sql.ErrNoRows {
				return ErrNotFound
			}
			return err
		}
		ended, err := tx.db.ExecContext(ctx, `UPDATE foundry_load_resends SET status='done', ended_at=NOW(6), job_id=?
WHERE load_id=? AND document_id=? AND reason=? AND requests=? AND status='owed'`, jobID, loadID, end.DocumentID, string(end.Reason), end.Requests)
		if err != nil {
			return err
		}
		n, err := ended.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		if end.Unsaid {
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_load_decisions SET applied_reason=?
WHERE load_id=? AND kind='withdraw' AND doc_id=? AND applied_status IN ('pending', 'carried') AND applied_reason IS NULL`,
				end.Refused, loadID, end.DocumentID); err != nil {
				return err
			}
		}
		if end.Reason == model.FoundryResendDecisions {
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_load_decisions SET applied_status=?, applied_reason=NULL, applied_at=NOW(6)
WHERE load_id=? AND kind='prop' AND applied_status IN ('pending', 'carried')`, string(model.FoundryValueApplied), loadID); err != nil {
				return err
			}
			_, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_load_decisions WHERE load_id=? AND kind='prop' AND applied_status=?`,
				loadID, string(model.FoundryValueRemoved))
			return err
		}
		if end.Refused == "" {
			return nil
		}
		// A name's request refuses the document's resolves that wait, and an
		// approval's its releases and withdraws: each its own.
		kinds := "'release', 'withdraw'"
		if end.Reason == model.FoundryResendName {
			kinds = "'resolve'"
		}
		_, err = tx.db.ExecContext(ctx, `UPDATE foundry_load_decisions SET applied_status='refused', applied_reason=?, applied_at=NOW(6)
WHERE load_id=? AND kind IN (`+kinds+`) AND doc_id=? AND applied_status IN ('pending', 'carried') AND applied_reason IS NULL`,
			end.Refused, loadID, end.DocumentID)
		return err
	})
}

// failFoundryResends ends what a resend job that ended without succeeding
// left owed of its load. The approvals that still wait are marked
// unconfirmed (model.FoundryDecisionApplied.Unconfirmed): the job may have
// failed after the engine wrote one and before its event was recorded, so
// nothing here says a claim stays held. They keep their status, so the next
// resend of their document records the engine's word as for any that waits
// (a pending one the engine no longer holds a review for was written), and
// their reason says the job failed, so their cards say so rather than wait
// for a job that won't come. The rows end, so the job's end queues no other.
// Approving again owes the document anew. A withdraw that still waits is
// unconfirmed the same way, and has no card to send it from: as a value
// decision is, it is sent again once the next job of the ontology ends
// (FinishFoundryGraphJob, carryFoundryReleases). The value decisions that still
// wait are unconfirmed the same way, and so are the ones taken back that the
// load was to be told of: the load's list holds them, so its next Extract of
// any kind carries the first and none of the second, and the next resend
// that ends the load's own request marks the first applied and drops the
// second. Choosing a value again queues that resend, and so does the end of
// the ontology's next job, which owes the list again
// (FinishFoundryGraphJob): the engine keeps a value decision once and
// withdraws one it is not sent, so sending the list again costs nothing and
// changes nothing it already did, and a withdrawal has no card a person
// could send it from. An alias carried to the load that the job never read
// is left as it was, its document owed: that job's end queues no resend of
// its load (FinishFoundryGraphJob), so a failure never follows itself, and
// the next resend any later job's end or settle queues reads it. The caller
// holds the ontology's lock.
func (s *mysqlDB) failFoundryResends(ctx context.Context, job *model.FoundryGraphJob, moveSent bool) error {
	if err := s.failFoundryLoadMove(ctx, job, moveSent); err != nil {
		return err
	}
	if err := s.failFoundryFill(ctx, job); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_load_decisions SET applied_reason=?
WHERE load_id=? AND kind='prop' AND applied_status IN ('pending', 'carried', 'removed')`, model.FoundryReleaseJobFailed, job.LoadID); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_load_decisions SET applied_reason=?
WHERE load_id=? AND kind IN ('release', 'withdraw') AND applied_status IN ('pending', 'carried')
  AND doc_id IN (SELECT document_id FROM foundry_load_resends WHERE load_id=? AND reason=? AND status='owed')`,
		model.FoundryReleaseJobFailed, job.LoadID, job.LoadID, string(model.FoundryResendApproval)); err != nil {
		return err
	}
	// A resolve that waits on its document's resend is unconfirmed the same
	// way: choosing again owes the document anew. An alias still carried is
	// one the job never read (its asking documents yet to be owed, past
	// carriedAliasesPerJob, or with the load no longer current), so the job
	// can have sent nothing of it: it stays carried, and its document's
	// request for a name stays owed, held back as before
	// (foundryAliasUnread), for the next resend of the load.
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_load_decisions SET applied_reason=?
WHERE load_id=? AND kind='resolve' AND applied_status='pending'
  AND doc_id IN (SELECT document_id FROM foundry_load_resends WHERE load_id=? AND reason=? AND status='owed')`,
		model.FoundryReleaseJobFailed, job.LoadID, job.LoadID, string(model.FoundryResendName)); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE foundry_load_resends w SET w.status='done', w.ended_at=NOW(6), w.job_id=?
WHERE w.load_id=? AND w.status='owed' AND `+foundryResendIn("w.reason", model.FoundryResendFailEnds)+` AND NOT (w.reason=? AND `+
		foundryAliasUnread+`)`,
		job.ID, job.LoadID, string(model.FoundryResendName))
	return err
}

// recordFoundryReleaseOutcomes records what the engine said of the release
// decisions and withdraws a job sent with document docID of loadID, each on
// the decision as the load holds it, of the kind and under the hash the job
// sent (model.FoundryDecisionApplied.After). Each withdraw that takes back
// what the load recorded written moves the document's counts back
// (MovesBack). kept is that the document's row adds up what each run wrote
// (a run that found it already ingested, or one that failed and left the
// row as it was): there, a release written by a run whose word was lost
// moves the counts forward (MovesForward), so was_written, once a removal
// turns its copy into a withdraw, means its counts moved forward. A fresh
// commit's counts are its own. The caller runs it in the transaction that
// records the document, or RecordFoundryReleaseOutcomes does.
func (s *mysqlDB) recordFoundryReleaseOutcomes(ctx context.Context, loadID, docID string, outcomes []model.FoundryReleaseOutcome, kept bool) error {
	moved := 0
	for _, o := range outcomes {
		kind := model.FoundryReviewRelease
		if o.Withdraw {
			kind = model.FoundryReviewWithdraw
		}
		var current, currentReason sql.NullString
		var wasWritten sql.NullBool
		err := s.db.QueryRowContext(ctx, `SELECT applied_status, applied_reason, was_written FROM foundry_load_decisions
WHERE load_id=? AND id=? AND kind=? AND statement_hash=? FOR UPDATE`, loadID, o.DecisionID, string(kind), o.StatementHash).
			Scan(&current, &currentReason, &wasWritten)
		if err == sql.ErrNoRows {
			// A decision removed, or approved as it reads now, after the job
			// read it. A release the load may have written then became a
			// withdraw (withdrawFoundryReleases), which the next resend sends,
			// so a fact no decision accounts for is taken back. Made while
			// this job was in flight, it waits with was_written unset: the
			// word that the job wrote the release, which this run counted
			// (recordDocument), sets it, so the take-back moves the counts
			// back. Any other word is dropped.
			if !o.Withdraw && o.Kind == model.FoundryReleaseOutcomeWritten {
				marked, err := s.db.ExecContext(ctx, `UPDATE foundry_load_decisions SET was_written=TRUE
WHERE load_id=? AND id=? AND kind='withdraw' AND statement_hash=? AND applied_status IN ('pending', 'carried')`,
					loadID, o.DecisionID, o.StatementHash)
				if err != nil {
					return err
				}
				n, err := marked.RowsAffected()
				if err != nil {
					return err
				}
				if n > 0 {
					continue
				}
			}
			log.From(ctx).Warn("graph job: the engine's word on a release the load's list no longer holds was dropped",
				"load", loadID, "decision", o.DecisionID, "outcome", string(o.Kind))
			continue
		}
		if err != nil {
			return err
		}
		applied := model.FoundryDecisionApplied{Status: model.FoundryReleaseStatus(current.String), Reason: currentReason.String,
			WasWritten: wasWritten.Bool}
		status, reason, ok := applied.After(o)
		if !ok {
			continue
		}
		switch {
		case o.Withdraw && applied.MovesBack(status):
			moved--
		case kept && applied.MovesForward(o, status):
			moved++
		}
		var why any
		if reason != "" {
			why = reason
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_load_decisions SET applied_status=?, applied_reason=?, applied_at=NOW(6)
WHERE load_id=? AND id=?`, string(status), why, loadID, o.DecisionID); err != nil {
			return err
		}
	}
	return s.moveFoundryCounts(ctx, loadID, docID, moved)
}

// moveFoundryCounts moves n of a document's reviews to its facts: n
// releases written whose run's word was lost, or, negative, -n take-backs of
// what its load recorded written, a fact fewer and a review more each. Each
// count stays at least 0.
func (s *mysqlDB) moveFoundryCounts(ctx context.Context, loadID, docID string, n int) error {
	if n == 0 {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE foundry_load_extractions SET facts=GREATEST(facts+?, 0), reviews=GREATEST(reviews-?, 0)
WHERE load_id=? AND document_id=?`, n, n, loadID, docID)
	return err
}

// recordFoundryNameOutcomes records what the engine said of the resolve
// decisions of document docID that the load waits to settle in place
// (settleResolve): each on the load's copy, by its id, of that
// document, while it waits (model.FoundryNameApplied). Only a run that read
// the document with its saved model work says it
// (FoundryDocumentExtraction.SettlesNames); a failed event leaves the copy
// to the end of the document's request. A changed choice is a new decision
// under a new id, so the word on an earlier choice finds no copy. An alias's
// word on another document is the document's (its row's names), not the
// decision's. A copy the load was created with waits on nothing, and is
// left as it is. The caller runs it in the transaction that records the
// document.
func (s *mysqlDB) recordFoundryNameOutcomes(ctx context.Context, loadID, docID string, names []model.FoundryDocumentName) error {
	for _, n := range names {
		if n.Decision != model.FoundryNameResolve || n.DecisionID == nil {
			continue
		}
		status, reason := model.FoundryNameApplied(n)
		// applied_reason is VARCHAR(32); a later engine's refusal may be longer.
		reason = reason[:min(len(reason), 32)]
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_load_decisions SET applied_status=?, applied_reason=NULLIF(?, ''), applied_at=NOW(6)
WHERE load_id=? AND id=? AND kind='resolve' AND doc_id=? AND applied_status IN ('pending', 'carried')`,
			string(status), reason, loadID, *n.DecisionID, docID); err != nil {
			return err
		}
	}
	return nil
}

// RecordFoundryReleaseOutcomes records what the engine said of the decisions
// a job sent with document docID, where the job keeps no row of the
// document's own event: a document sent again whose event is failed still
// lists what became of each withdraw, taken back before the document was
// read (contract 4.16.0), and what its settling wrote of its names before
// it failed (contract 4.22.0), which join the row's names
// (mergeFoundryDocumentNames). The job's load is the one its row names, while
// workerID holds its lease; ErrNotFound means it lost it, and nothing was
// written. The document's review cards are owed a rebuild in the same
// transaction.
func (s *mysqlDB) RecordFoundryReleaseOutcomes(ctx context.Context, jobID, workerID, docID string, outcomes []model.FoundryReleaseOutcome,
	names []model.FoundryDocumentName) error {
	if len(outcomes) == 0 && len(names) == 0 {
		return nil
	}
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		var ontologyID, loadID string
		if err := tx.db.QueryRowContext(ctx, `SELECT ontology_id, load_id FROM foundry_load_jobs`+ownedFoundryGraphJob+` FOR UPDATE`, jobID, workerID).
			Scan(&ontologyID, &loadID); err != nil {
			if err == sql.ErrNoRows {
				return ErrNotFound
			}
			return err
		}
		if err := tx.mergeFoundryDocumentNames(ctx, loadID, docID, names); err != nil {
			return err
		}
		reviewed, err := tx.foundryDocumentReviewed(ctx, loadID, docID)
		if err != nil {
			return err
		}
		if err := tx.recordFoundryReleaseOutcomes(ctx, loadID, docID, outcomes, true); err != nil {
			return err
		}
		if err := tx.rewindFoundryFillCollectsBehind(ctx, loadID, docID, reviewed); err != nil {
			return err
		}
		// A withdraw taken back, or a name settled, changed the document's
		// reviews in the graph: its cards are owed a rebuild.
		return tx.oweFoundryReviewDocument(ctx, ontologyID, loadID, docID)
	})
}

// ListFoundryDecisionsApplied returns what became of the given release,
// resolve and value decisions, and withdraws, in the ontology's current load,
// by decision id, and of each release whether removing it takes it back from
// that load (TakesBack: foundryMayHaveWritten, the rule the removal applies);
// a decision that load's list doesn't hold is absent, and one it holds that
// no job has reported on has the empty status (a resolve the load was
// created with). A resolve the list holds from another time (chosen again
// since) is not that decision, and is absent too. One that waits with a
// reason is unconfirmed (model.FoundryDecisionApplied.Unconfirmed). A value
// the list holds under the decision's id from another time is not that
// decision (carryFoundryValues), and is absent too.
func (s *mysqlDB) ListFoundryDecisionsApplied(ctx context.Context, ontologyID string, ids []string) (map[string]model.FoundryDecisionApplied, error) {
	out := map[string]model.FoundryDecisionApplied{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT l.id, l.applied_status, l.applied_reason, l.applied_at,
  l.kind='release' AND `+foundryMayHaveWritten("l")+` FROM foundry_ontologies o
JOIN foundry_load_decisions l ON l.load_id=o.current_load_id
WHERE o.id=? AND l.id IN (`+idPlaceholders(len(ids))+`) AND (l.kind IN ('release', 'withdraw') OR l.kind IN ('prop', 'resolve') AND EXISTS (
  SELECT 1 FROM foundry_review_decisions r WHERE r.ontology_id=o.id AND r.id=l.id AND r.decided_at=l.decided_at))`,
		append([]any{ontologyID}, toAnySlice(ids)...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var status, reason sql.NullString
		var at sql.NullTime
		var takesBack bool
		if err := rows.Scan(&id, &status, &reason, &at, &takesBack); err != nil {
			return nil, err
		}
		applied := model.FoundryDecisionApplied{Status: model.FoundryReleaseStatus(status.String), Reason: reason.String, TakesBack: takesBack}
		if at.Valid {
			applied.At = &at.Time
		}
		out[id] = applied
	}
	return out, rows.Err()
}
