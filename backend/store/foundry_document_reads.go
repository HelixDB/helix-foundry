package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/helixdb/helix-foundry/backend/store/model"
	"time"
	"unicode/utf8"
)

// foundryFileReadColumns are a read's columns under the alias r; through
// foundryDocuments' LEFT JOIN they are all NULL for a document with no read.
const foundryFileReadColumns = `r.document_id, r.mode, r.status, r.attempts, r.next_attempt_at, r.claim_token, r.claimed_until, r.job_id,
       r.page_count, r.row_count, r.usd_micros, r.text_sha256, r.artifact_key, r.error_code, r.last_error, r.requested_by_user_id,
       r.created_at, r.finished_at`

// maxFileReadErrorChars bounds last_error, a VARCHAR(1024).
const maxFileReadErrorChars = 1024

// fileReadScan scans foundryFileReadColumns, which may all be NULL.
type fileReadScan struct {
	documentID, mode, status, claimToken, jobID, textSHA256, artifactKey, errorCode, lastError, requestedBy sql.NullString
	attempts, pageCount, rowCount, usdMicros                                                                sql.NullInt64
	nextAttemptAt, claimedUntil, createdAt, finishedAt                                                      sql.NullTime
}

func (f *fileReadScan) dest() []any {
	return []any{&f.documentID, &f.mode, &f.status, &f.attempts, &f.nextAttemptAt, &f.claimToken, &f.claimedUntil, &f.jobID,
		&f.pageCount, &f.rowCount, &f.usdMicros, &f.textSHA256, &f.artifactKey, &f.errorCode, &f.lastError, &f.requestedBy,
		&f.createdAt, &f.finishedAt}
}

// read is the scanned read of a document of workspaceID; nil for none.
func (f *fileReadScan) read(workspaceID string) *model.FoundryFileRead {
	if !f.documentID.Valid {
		return nil
	}
	r := &model.FoundryFileRead{
		DocumentID: f.documentID.String, WorkspaceID: workspaceID, Mode: model.FoundryFileReadMode(f.mode.String),
		Status: model.FoundryFileReadStatus(f.status.String), Attempts: int(f.attempts.Int64), NextAttemptAt: f.nextAttemptAt.Time,
		USDMicros: f.usdMicros.Int64, CreatedAt: f.createdAt.Time,
	}
	for _, s := range []struct {
		src sql.NullString
		dst **string
	}{{f.claimToken, &r.ClaimToken}, {f.jobID, &r.JobID}, {f.textSHA256, &r.TextSHA256}, {f.artifactKey, &r.ArtifactKey},
		{f.lastError, &r.LastError}, {f.requestedBy, &r.RequestedByUserID}} {
		if s.src.Valid {
			v := s.src.String
			*s.dst = &v
		}
	}
	if f.claimedUntil.Valid {
		r.ClaimedUntil = &f.claimedUntil.Time
	}
	if f.finishedAt.Valid {
		r.FinishedAt = &f.finishedAt.Time
	}
	if f.pageCount.Valid {
		pages := int(f.pageCount.Int64)
		r.PageCount = &pages
	}
	if f.rowCount.Valid {
		r.RowCount = &f.rowCount.Int64
	}
	if f.errorCode.Valid {
		r.Error = &model.FoundryFileReadError{Code: model.FoundryFileReadErrorCode(f.errorCode.String), Message: f.lastError.String}
	}
	return r
}

// readAsText are the types that join a load's membership: text documents,
// and PDFs, read as the text their read stored. Table files never do: loads
// read them as tables.
func readAsText() []model.FoundryMediaType {
	return model.FoundryMediaTypesRead(model.FoundryReadText, model.FoundryReadPDF)
}

// pdfReadEnded keeps, of documents joined with their read (r, foundryDocuments),
// every one but a PDF (model.FoundryReadPDF, application/pdf alone) whose
// read has not ended. A load sends only these: a PDF still being read is
// neither sent nor unrecorded, so it requeues nothing, until its read's end
// wakes the loads that hold it (wakeFoundryDocument); one whose read failed
// is sent, to be recorded failed.
const pdfReadEnded = ` (d.media_type<>'` + string(model.FoundryMediaPDF) + `' OR r.status IN ('succeeded', 'failed'))`

// pdfReadSucceeded keeps every one but a PDF whose read has not succeeded:
// those whose text is there to read (model.FoundryDocument.TextKey).
const pdfReadSucceeded = ` (d.media_type<>'` + string(model.FoundryMediaPDF) + `' OR r.status='succeeded')`

// queueFoundryFileRead queues the standard read of each document of ids
// that is a table file or a PDF, which the document worker reads once: an
// upload's, when it completes, and a connector's new documents, as a sync
// publishes them. A read already there stays as it is.
func (s *mysqlDB) queueFoundryFileRead(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	types := model.FoundryMediaTypesRead(model.FoundryReadTable, model.FoundryReadPDF)
	_, err := s.db.ExecContext(ctx, `
INSERT INTO foundry_document_reads (document_id, mode, workspace_id, status)
SELECT id, 'standard', workspace_id, 'queued' FROM foundry_documents
WHERE id IN (`+idPlaceholders(len(ids))+`) AND media_type IN (`+idPlaceholders(len(types))+`)
ON DUPLICATE KEY UPDATE document_id=foundry_document_reads.document_id`, append(toAnySlice(ids), mediaTypeArgs(types)...)...)
	return err
}

// foundryFileReadDue is a read r a worker may claim: a queued one whose time
// has come, or a running one whose claim lapsed. A running read keeps the
// next_attempt_at it was due at, so both kinds fall in the range of
// foundry_document_reads_due_idx. One of a workspace that may start no work
// (Workspaces.Stopped) waits until it may.
func foundryFileReadDue(workspaces Workspaces) string {
	return `r.status IN ('queued', 'running') AND r.next_attempt_at <= NOW(6) AND (r.status='queued' OR r.claimed_until < NOW(6))
  AND NOT ` + workspaces.Stopped("r.workspace_id")
}

// ClaimFoundryFileRead claims a due read of an uploaded document of one of
// mediaTypes, for lease: a queued read whose time has come, or a running one
// whose claim lapsed. The workspace with the fewest files being read goes
// first, then the read due longest, so one that uploads thousands leaves the
// other readers to the rest. Each claim counts an attempt and holds the read
// under token, a new one per claim, which only its holder can renew or end it
// with. A lapsed read whose claims lapsed model.MaxFoundryFileReadLapses
// times in a row is failed as unsupported instead (the file keeps killing the
// worker), and the next is claimed. A failed PDF wakes the loads holding it
// (wake, as FinishFoundryFileRead) in the transaction that fails it, so a
// worker that stops in between leaves the read lapsed, for the next claim to
// fail and wake again. nil means none is due.
//
// The read comes from a query that locks nothing, since a locking one would
// lock every due row it sorts, and is then locked by its key. Workers
// claiming at once may pick the same one: each that finds it taken picks
// again past those it tried.
func (s *mysqlDB) ClaimFoundryFileRead(ctx context.Context, mediaTypes []model.FoundryMediaType, token string, lease time.Duration,
	wake model.FoundryFileReadWake) (*model.FoundryFileReadClaim, error) {
	if s.root == nil || wake.NewJobID == nil {
		return nil, fmt.Errorf("foundry file read claim requires a root database connection and a whole wake")
	}
	if len(mediaTypes) == 0 {
		return nil, nil
	}
	var tried []any
	for {
		pick := `
SELECT r.document_id, r.mode FROM foundry_document_reads r
WHERE ` + foundryFileReadDue(s.workspaces) + `
  AND EXISTS (SELECT 1 FROM foundry_documents d WHERE d.id=r.document_id AND d.status='uploaded'
              AND d.media_type IN (` + idPlaceholders(len(mediaTypes)) + `))`
		if len(tried) > 0 {
			pick += ` AND r.document_id NOT IN (` + idPlaceholders(len(tried)) + `)`
		}
		var documentID, mode string
		switch err := s.root.QueryRowContext(ctx, pick+`
ORDER BY (SELECT COUNT(*) FROM foundry_document_reads o
          WHERE o.workspace_id=r.workspace_id AND o.status='running' AND o.claimed_until >= NOW(6)), r.next_attempt_at, r.document_id
LIMIT 1`, append(mediaTypeArgs(mediaTypes), tried...)...).Scan(&documentID, &mode); {
		case errors.Is(err, sql.ErrNoRows):
			return nil, nil
		case err != nil:
			return nil, fmt.Errorf("select foundry file read claim: %w", err)
		}
		claim, spent, err := s.claimFoundryFileRead(ctx, documentID, mode, token, lease)
		if claim != nil || err != nil {
			return claim, err
		}
		if spent == nil {
			tried = append(tried, documentID)
			continue
		}
		if err := s.failLapsedFoundryFileRead(ctx, spent, wake); err != nil {
			return nil, err
		}
	}
}

// lapsedFileRead is a running read whose claims lapsed
// model.MaxFoundryFileReadLapses times in a row, and its document.
type lapsedFileRead struct {
	document *model.FoundryDocument
	mode     string
	attempts int
}

// claimFoundryFileRead claims documentID's read of mode in one transaction:
// nil for one another worker took, or that is no longer due. spent is a read
// that lapsed too often to claim again, which it leaves as it is for
// failLapsedFoundryFileRead.
func (s *mysqlDB) claimFoundryFileRead(ctx context.Context, documentID, mode, token string, lease time.Duration) (
	_ *model.FoundryFileReadClaim, spent *lapsedFileRead, err error) {
	tx, err := s.root.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("begin foundry file read claim: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	var status string
	var attempts int
	err = tx.QueryRowContext(ctx, `
SELECT r.status, r.attempts FROM foundry_document_reads r
WHERE r.document_id=? AND r.mode=? AND `+foundryFileReadDue(s.workspaces)+` FOR UPDATE SKIP LOCKED`, documentID, mode).Scan(&status, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		_ = tx.Rollback()
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("lock foundry file read claim: %w", err)
	}
	doc, err := scanFoundryDocument(tx.QueryRowContext(ctx, "SELECT "+foundryDocumentColumns+foundryDocuments+` WHERE d.id=?`, documentID))
	if err != nil {
		return nil, nil, fmt.Errorf("read claimed foundry document: %w", err)
	}
	if model.FoundryFileReadStatus(status) == model.FoundryFileReadRunning && attempts >= model.MaxFoundryFileReadLapses {
		_ = tx.Rollback()
		return nil, &lapsedFileRead{document: doc, mode: mode, attempts: attempts}, nil
	}
	if _, err = tx.ExecContext(ctx, `
UPDATE foundry_document_reads
SET status='running', attempts=attempts+1, claim_token=?, claimed_until=NOW(6) + INTERVAL ? MICROSECOND
WHERE document_id=? AND mode=?`, token, lease.Microseconds(), documentID, mode); err != nil {
		return nil, nil, fmt.Errorf("claim foundry file read: %w", err)
	}
	txDB := &mysqlDB{db: tx, workspaces: s.workspaces}
	read, err := txDB.foundryFileRead(ctx, doc.WorkspaceID, documentID, model.FoundryFileReadMode(mode))
	if err != nil {
		return nil, nil, err
	}
	doc.Read = read
	if err = tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("commit foundry file read claim: %w", err)
	}
	return &model.FoundryFileReadClaim{Read: read, Document: doc}, nil, nil
}

// failLapsedFoundryFileRead fails spent as unsupported and, for a PDF,
// wakes the loads holding it, in one transaction that locks in
// FinishFoundryFileRead's order: the workspace's ontologies, the document,
// then the read. A read no longer lapsed (another worker failed it, or its
// holder renewed it) or whose document is no longer uploaded is left alone.
func (s *mysqlDB) failLapsedFoundryFileRead(ctx context.Context, spent *lapsedFileRead, wake model.FoundryFileReadWake) error {
	doc := spent.document
	pdf := doc.MediaType.ReadKind() == model.FoundryReadPDF
	message := fmt.Sprintf("Helix could not finish reading this file in %d tries: it stopped the reader or ran past its time; "+
		"check the file, then upload it again or change it at its source", spent.attempts)
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		var ontologies []*model.FoundryOntology
		if pdf {
			var err error
			if ontologies, err = tx.lockLiveFoundryOntologies(ctx, doc.WorkspaceID); err != nil {
				return err
			}
		}
		var status string
		var uploader sql.NullString
		err := tx.db.QueryRowContext(ctx, `SELECT status, created_by_user_id FROM foundry_documents WHERE id=? FOR SHARE`, doc.ID).
			Scan(&status, &uploader)
		if errors.Is(err, sql.ErrNoRows) || err == nil && model.FoundryDocumentStatus(status) != model.FoundryDocumentUploaded {
			return nil
		}
		if err != nil {
			return err
		}
		res, err := tx.db.ExecContext(ctx, `
UPDATE foundry_document_reads
SET status='failed', error_code=?, last_error=?, claim_token=NULL, claimed_until=NULL, finished_at=NOW(6)
WHERE document_id=? AND mode=? AND status='running' AND claimed_until < NOW(6) AND attempts >= ?`,
			string(model.FoundryFileReadUnsupported), message, doc.ID, spent.mode, model.MaxFoundryFileReadLapses)
		if err != nil {
			return err
		}
		failed, err := res.RowsAffected()
		if err != nil || failed == 0 || !pdf {
			return err
		}
		return tx.wakeFoundryDocument(ctx, ontologies, doc.ID, stringPtr(uploader), wake, false)
	})
	if err != nil {
		return fmt.Errorf("fail lapsed foundry file read: %w", err)
	}
	return nil
}

// foundryFileRead reads one read of a document of workspaceID.
func (s *mysqlDB) foundryFileRead(ctx context.Context, workspaceID, documentID string, mode model.FoundryFileReadMode) (*model.FoundryFileRead, error) {
	var scan fileReadScan
	err := s.db.QueryRowContext(ctx, "SELECT "+foundryFileReadColumns+` FROM foundry_document_reads r WHERE r.document_id=? AND r.mode=?`,
		documentID, string(mode)).Scan(scan.dest()...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read foundry file read: %w", err)
	}
	return scan.read(workspaceID), nil
}

// RenewFoundryFileReadLease extends a running read's claim; ErrNotFound
// means token no longer holds it.
func (s *mysqlDB) RenewFoundryFileReadLease(ctx context.Context, documentID string, mode model.FoundryFileReadMode, token string, lease time.Duration) error {
	return execOrNotFound(ctx, s.db, `
UPDATE foundry_document_reads SET claimed_until=NOW(6) + INTERVAL ? MICROSECOND
WHERE document_id=? AND mode=? AND status='running' AND claim_token=?`, lease.Microseconds(), documentID, string(mode), token)
}

// FinishFoundryFileRead ends token's claim of a read with outcome: read, for
// good; unreadable, for good; back in the queue after a failure that was not
// the file's (the claim ended in order, so attempts starts again); or given
// back as it was. What a deep read's attempt spent is added to the read's
// usd_micros whatever the outcome, and a scan's pages are kept on its
// failed standard read. ErrNotFound means token no longer holds it: its claim
// lapsed and another took it, or its document was deleted.
//
// A PDF's read that ends, read or unreadable, wakes the loads that hold its
// document in the same transaction (wakeFoundryDocument, handed wake): they
// waited for it. A deep read that succeeds also has those loads read again
// the document they recorded failed for its scan (wakeFoundryDocument's
// reread). That transaction locks the workspace's live ontologies, then the
// document, then the read, the order an upload and a delete take them in.
func (s *mysqlDB) FinishFoundryFileRead(ctx context.Context, documentID string, mode model.FoundryFileReadMode, token string,
	outcome model.FoundryFileReadOutcome, wake model.FoundryFileReadWake) error {
	const claimed = ` WHERE document_id=? AND mode=? AND status='running' AND claim_token=?`
	const ended = `claim_token=NULL, claimed_until=NULL`
	key := []any{documentID, string(mode), token}
	var query string
	var args []any
	ends, reread := true, false
	switch o := outcome.(type) {
	case model.FoundryTableRead:
		if o.ArtifactKey == "" || o.Rows < 0 {
			return fmt.Errorf("a table read needs its artifact and a row count; got %q and %d", o.ArtifactKey, o.Rows)
		}
		query = `UPDATE foundry_document_reads
SET status='succeeded', row_count=?, artifact_key=?, last_error=NULL, finished_at=NOW(6), ` + ended + claimed
		args = append([]any{o.Rows, o.ArtifactKey}, key...)
	case model.FoundryPDFRead:
		if o.ArtifactKey == "" || o.Pages < 1 || len(o.TextSHA256) != 64 {
			return fmt.Errorf("a PDF read needs its artifact, its pages and its text's SHA-256; got %q, %d and %q", o.ArtifactKey, o.Pages, o.TextSHA256)
		}
		query = `UPDATE foundry_document_reads
SET status='succeeded', page_count=?, text_sha256=?, artifact_key=?, usd_micros=usd_micros+?, last_error=NULL, finished_at=NOW(6), ` + ended + claimed
		args = append([]any{o.Pages, o.TextSHA256, o.ArtifactKey, max(o.USDMicros, 0)}, key...)
		reread = mode == model.FoundryFileReadDeep
	case model.FoundryFileUnreadable:
		if o.Error.Code != model.FoundryFileReadTooLarge && o.Error.Code != model.FoundryFileReadUnsupported {
			return fmt.Errorf("a read fails as too_large or unsupported, not %q", o.Error.Code)
		}
		var pages any
		if o.Pages > 0 {
			pages = o.Pages
		}
		query = `UPDATE foundry_document_reads
SET status='failed', error_code=?, last_error=?, page_count=COALESCE(?, page_count), usd_micros=usd_micros+?, finished_at=NOW(6), ` + ended + claimed
		args = append([]any{string(o.Error.Code), clipChars(o.Error.Message, maxFileReadErrorChars), pages, max(o.USDMicros, 0)}, key...)
	case model.FoundryFileReadRetry:
		ends = false
		query = `UPDATE foundry_document_reads
SET status='queued', attempts=0, next_attempt_at=?, last_error=?, usd_micros=usd_micros+?, ` + ended + claimed
		args = append([]any{o.At.UTC(), clipChars(o.Message, maxFileReadErrorChars), max(o.USDMicros, 0)}, key...)
	case model.FoundryFileReadReleased:
		ends = false
		query = `UPDATE foundry_document_reads
SET status='queued', attempts=GREATEST(attempts-1, 0), next_attempt_at=NOW(6), ` + ended + claimed
		args = key
	default:
		return fmt.Errorf("unknown foundry file read outcome %T", outcome)
	}
	if !ends {
		return execOrNotFound(ctx, s.db, query, args...)
	}
	var workspaceID string
	var mediaType model.FoundryMediaType
	err := s.db.QueryRowContext(ctx, `SELECT workspace_id, media_type FROM foundry_documents WHERE id=?`, documentID).Scan(&workspaceID, &mediaType)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if mediaType.ReadKind() != model.FoundryReadPDF {
		return execOrNotFound(ctx, s.db, query, args...)
	}
	if s.root == nil || wake.NewJobID == nil {
		return fmt.Errorf("finishing a PDF's read requires a root database connection and a whole wake")
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		ontologies, err := tx.lockLiveFoundryOntologies(ctx, workspaceID)
		if err != nil {
			return err
		}
		var status string
		var uploader sql.NullString
		err = tx.db.QueryRowContext(ctx, `SELECT status, created_by_user_id FROM foundry_documents WHERE id=? FOR SHARE`, documentID).
			Scan(&status, &uploader)
		if errors.Is(err, sql.ErrNoRows) || err == nil && model.FoundryDocumentStatus(status) != model.FoundryDocumentUploaded {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if err := execOrNotFound(ctx, tx.db, query, args...); err != nil {
			return err
		}
		return tx.wakeFoundryDocument(ctx, ontologies, documentID, stringPtr(uploader), wake, reread)
	})
}

// wakeFoundryDocument has every ontology of ontologies, the workspace's live
// ones, whose load holds docID read it, now that its read has ended. As an
// upload's completion does (fanOutFoundryDocuments): with a job live, the
// job's end owes an extract (the job may be past listing its documents);
// otherwise an extract of the current load is queued (wake.NewJobID) when
// it waits for documents and the month has budget for uploader, the
// person who uploaded it (nil for none), whom the extract is requested by,
// as the upload's own would have been (model.FoundryGraphBudget.CapFor). A
// load holds the document when it joined its membership, which an upload
// into a set the load reads, or the load's own start, makes; an ontology
// whose loads don't hold it reads it at its next load. With reread (a deep
// read's text is there), each of those loads that recorded the document
// failed for its read (too_large or unsupported, for good) has that failure
// read again (made retryable), so the load waits for it once more: nothing
// else would send it again. The caller holds the ontologies' locks.
func (s *mysqlDB) wakeFoundryDocument(ctx context.Context, ontologies []*model.FoundryOntology, docID string, uploader *string,
	wake model.FoundryFileReadWake, reread bool) error {
	for _, o := range ontologies {
		live, err := s.liveFoundryGraphJob(ctx, o.ID)
		if err != nil {
			return err
		}
		var loads []string
		if live != nil && live.Kind != model.FoundryGraphJobDelete {
			loads = append(loads, live.LoadID)
		}
		if o.CurrentLoadID != nil {
			loads = append(loads, *o.CurrentLoadID)
		}
		for _, l := range loads {
			if !reread {
				break
			}
			if _, err := s.db.ExecContext(ctx, `UPDATE foundry_load_extractions SET error_retryable=TRUE
WHERE load_id=? AND document_id=? AND status='failed' AND error_retryable=FALSE AND error_code IN (?, ?)`,
				l, docID, string(model.FoundryExtractionTooLarge), string(model.FoundryExtractionUnsupported)); err != nil {
				return err
			}
		}
		holds := false
		for _, l := range loads {
			if holds, err = s.FoundryLoadHoldsDocument(ctx, l, docID); err != nil || holds {
				break
			}
		}
		switch {
		case err != nil:
			return err
		case !holds:
			continue
		case live != nil:
			if _, err := s.db.ExecContext(ctx, `UPDATE foundry_ontologies SET extract_owed=TRUE WHERE id=?`, o.ID); err != nil {
				return err
			}
			continue
		}
		extract := &model.FoundryGraphJob{ID: wake.NewJobID(), RequestedByUserID: uploader}
		if _, err := s.queueFoundryExtract(ctx, o, extract, wake.Budget); err != nil {
			return err
		}
	}
	return nil
}

// clipChars cuts s to at most n characters.
func clipChars(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// ListReadFoundryTableDocuments returns the workspace's uploaded table files
// in the given sets whose read succeeded, oldest first: what a generation
// drafts from beside the synced tables.
func (s *mysqlDB) ListReadFoundryTableDocuments(ctx context.Context, workspaceID string, setIDs []string) ([]*model.FoundryDocument, error) {
	if len(setIDs) == 0 {
		return nil, nil
	}
	tables := model.FoundryMediaTypesRead(model.FoundryReadTable)
	args := append(append([]any{workspaceID}, toAnySlice(setIDs)...), mediaTypeArgs(tables)...)
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundryDocumentColumns+foundryDocuments+`
WHERE d.workspace_id=? AND d.status='uploaded' AND d.set_id IN (`+idPlaceholders(len(setIDs))+`)
  AND d.media_type IN (`+idPlaceholders(len(tables))+`) AND r.status='succeeded' AND`+foundryDocumentOwnerLive+`
ORDER BY d.created_at, d.id`, args...)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanFoundryDocument)
}

// CountReadableFoundryTextDocuments counts the workspace's uploaded documents
// in the given sets that a generation stages as text: text documents, and
// PDFs whose read succeeded, as ListUploadedFoundryDocuments lists them. The
// two must agree, or a generation would be accepted with nothing to stage.
func (s *mysqlDB) CountReadableFoundryTextDocuments(ctx context.Context, workspaceID string, setIDs []string) (int, error) {
	if len(setIDs) == 0 {
		return 0, nil
	}
	text := readAsText()
	args := append(append([]any{workspaceID}, toAnySlice(setIDs)...), mediaTypeArgs(text)...)
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*)`+foundryDocuments+`
WHERE d.workspace_id=? AND d.status='uploaded' AND d.set_id IN (`+idPlaceholders(len(setIDs))+`)
  AND d.media_type IN (`+idPlaceholders(len(text))+`) AND`+pdfReadSucceeded+` AND`+foundryDocumentOwnerLive, args...).Scan(&n)
	return n, err
}

// ListFoundryDocumentsByID returns the workspace's documents with the given
// ids, deleted or not, by id; ids it has no document for are absent.
func (s *mysqlDB) ListFoundryDocumentsByID(ctx context.Context, workspaceID string, ids []string) (map[string]*model.FoundryDocument, error) {
	out := map[string]*model.FoundryDocument{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundryDocumentColumns+foundryDocuments+`
WHERE d.workspace_id=? AND d.id IN (`+idPlaceholders(len(ids))+`) AND`+foundryDocumentOwnerLive,
		append([]any{workspaceID}, toAnySlice(ids)...)...)
	if err != nil {
		return nil, err
	}
	docs, err := scanAll(rows, scanFoundryDocument)
	for _, d := range docs {
		out[d.ID] = d
	}
	return out, err
}

// RequestFoundryDeepRead queues the deep read of a workspace's uploaded PDF
// whose standard read found it a scan, requested by userID, under the
// workspace's lock so two requests can't pass the month's budget together.
// Its pages are the scan's (budget.MaxPages where the standard read counted
// none), and its worst case, those pages at budget.WorstPageMicros, must
// fit what the month has left (SumFoundryDeepReadSpend); ErrLimitExceeded
// when it doesn't. A deep read already queued, running or read is left as
// it is and the document returned; one that failed is queued again, its
// spend kept and counted in this month, from which it is requested again.
// ErrNotFound is no such uploaded document; ErrNotScanned one that isn't a
// scan.
func (s *mysqlDB) RequestFoundryDeepRead(ctx context.Context, workspaceID, documentID, userID string,
	budget model.FoundryDeepReadBudget) (*model.FoundryDocument, error) {
	var out *model.FoundryDocument
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.workspaces.Lock(ctx, tx.db, workspaceID); err != nil {
			return err
		}
		doc, err := tx.GetFoundryDocument(ctx, workspaceID, documentID)
		if err != nil {
			return err
		}
		if doc.Status != model.FoundryDocumentUploaded || doc.MediaType.ReadKind() != model.FoundryReadPDF {
			return ErrNotScanned
		}
		if doc.Read != nil && doc.Read.Mode == model.FoundryFileReadDeep && doc.Read.Status != model.FoundryFileReadFailed {
			out = doc
			return nil
		}
		standard, err := tx.foundryFileRead(ctx, workspaceID, documentID, model.FoundryFileReadStandard)
		if errors.Is(err, ErrNotFound) || err == nil && !standard.Scanned() {
			return ErrNotScanned
		}
		if err != nil {
			return err
		}
		pages := budget.MaxPages
		if standard.PageCount != nil {
			pages = *standard.PageCount
		}
		spend, err := tx.SumFoundryDeepReadSpend(ctx, workspaceID, budget)
		if err != nil {
			return err
		}
		if !budget.CapMicros.Allows(spend.SpentMicros + spend.ReservedMicros + int64(pages)*budget.WorstPageMicros) {
			return ErrLimitExceeded
		}
		if _, err := tx.db.ExecContext(ctx, `
INSERT INTO foundry_document_reads (document_id, mode, workspace_id, status, page_count, requested_by_user_id)
VALUES (?, 'deep', ?, 'queued', ?, ?)
ON DUPLICATE KEY UPDATE status='queued', attempts=0, next_attempt_at=NOW(6), claim_token=NULL, claimed_until=NULL, error_code=NULL,
  last_error=NULL, page_count=VALUES(page_count), requested_by_user_id=VALUES(requested_by_user_id), created_at=NOW(6), finished_at=NULL`,
			documentID, workspaceID, pages, userID); err != nil {
			return fmt.Errorf("queue foundry deep read: %w", err)
		}
		out, err = tx.GetFoundryDocument(ctx, workspaceID, documentID)
		return err
	})
	return out, err
}

// SumFoundryDeepReadSpend is the workspace's deep reads requested since
// budget.Since: what they spent, and what the queued and running ones still
// hold back of their worst case, their pages (budget.MaxPages where
// unknown) at budget.WorstPageMicros, less what each spent already. One
// read of the workspace's reads by creation (foundry_document_reads_workspace_idx).
func (s *mysqlDB) SumFoundryDeepReadSpend(ctx context.Context, workspaceID string, budget model.FoundryDeepReadBudget) (model.FoundryDeepReadSpend, error) {
	var out model.FoundryDeepReadSpend
	err := s.db.QueryRowContext(ctx, `
SELECT COALESCE(SUM(usd_micros), 0),
       COALESCE(SUM(CASE WHEN status IN ('queued', 'running') THEN GREATEST(COALESCE(page_count, ?) * ? - usd_micros, 0) ELSE 0 END), 0)
FROM foundry_document_reads WHERE workspace_id=? AND created_at >= ? AND mode='deep'`,
		budget.MaxPages, budget.WorstPageMicros, workspaceID, budget.Since.UTC()).Scan(&out.SpentMicros, &out.ReservedMicros)
	if err != nil {
		return out, fmt.Errorf("sum foundry deep reads: %w", err)
	}
	return out, nil
}
