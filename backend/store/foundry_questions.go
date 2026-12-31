package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
	"github.com/helixdb/helix-foundry/backend/workspace/access"
)

const foundryQuestionColumns = `id, workspace_id, ontology_id, load_id, version_id, thread_id, question, focus, as_of, scope, status, result, error,
       client_token, lease_owner, lease_until, attempts, next_attempt_at, max_usd_micros, reserved_micros, usd_micros,
       input_tokens, output_tokens, last_seq, asked_by_user_id, origin, created_at, started_at, finished_at,
       (SELECT CONCAT(g.principal_kind, ' ', g.principal_id) FROM foundry_question_grantees g WHERE g.question_id = foundry_questions.id),
       (SELECT g.seen FROM foundry_question_grantees g WHERE g.question_id = foundry_questions.id),
       (SELECT JSON_ARRAYAGG(JSON_ARRAY(i.connector_id, i.item_key)) FROM foundry_question_source_items i
         WHERE i.question_id = foundry_questions.id)`

// claimFoundryQuestionTries bounds the questions one claim looks at: each one
// its workspace's limits hold back is deferred, or failed, so the next is
// tried, as is the next after one another claim took first.
const claimFoundryQuestionTries = 20

const ownedFoundryQuestion = ` WHERE id=? AND status='running' AND lease_owner=?`

// CreateFoundryQuestion queues q under its workspace's limits, in one
// transaction that holds the workspace's lock, so concurrent asks can't pass
// them together:
//   - at most limits.PerHour questions created in the last hour;
//   - what the questions charged to the month settled, plus q's cap, within
//     limits.CapMicros. Running questions' reservations don't count here: they
//     settle at most at what they reserved, and the claim checks them;
//   - for a grantee's question, the same again of that grantee's own, within
//     limits.GranteePerHour and limits.GranteeCapMicros.
//
// The money binds none of them while the workspace's questions run on a
// model priced free (limits.Unmetered): they are charged nothing.
//
// A refusal is a model.FoundryQuestionRefusal. ErrConflict means the
// ontology has a question with q's client token; ErrNotFound a workspace
// that is gone. The caller checked the ontology, its load and the thread.
func (s *mysqlDB) CreateFoundryQuestion(ctx context.Context, q *model.FoundryQuestion, limits model.FoundryQuestionLimits) error {
	switch {
	case q.ID == "" || q.WorkspaceID == "" || q.OntologyID == "" || q.LoadID == "" || q.VersionID == "" || q.ThreadID == "":
		return fmt.Errorf("foundry question is missing an id")
	case strings.TrimSpace(q.Question) == "" || q.MaxUSDMicros <= 0:
		return fmt.Errorf("foundry question %s has no question or cap", q.ID)
	case limits.PerHour == 0 || q.Grantee != nil && (limits.GranteePerHour == 0 || limits.GranteeCapMicros == 0):
		return fmt.Errorf("foundry question limits must be set")
	}
	if _, err := model.ParseFoundryQuestionOrigin(q.Origin.String()); err != nil {
		return fmt.Errorf("foundry question %s: %w", q.ID, err)
	}
	scope, err := nullScope(q.Scope)
	if err != nil {
		return fmt.Errorf("foundry question %s: %w", q.ID, err)
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		if err := tx.workspaces.Lock(ctx, tx.db, q.WorkspaceID); err != nil {
			return err
		}
		var lastHour, settled int64
		if err := tx.db.QueryRowContext(ctx, `SELECT
  (SELECT COUNT(*) FROM foundry_questions WHERE workspace_id=? AND created_at >= NOW(6) - INTERVAL 1 HOUR),
  (SELECT COALESCE(SUM(usd_micros), 0) FROM foundry_questions WHERE workspace_id=? AND charged_at >= ?)`,
			q.WorkspaceID, q.WorkspaceID, limits.Since.UTC()).Scan(&lastHour, &settled); err != nil {
			return err
		}
		// Asked once, and only of a question the money would refuse.
		var heldByMoney *bool
		held := func(over bool) bool {
			if over && heldByMoney == nil {
				h := limits.HeldByMoney(ctx, q.WorkspaceID, true)
				heldByMoney = &h
			}
			return over && *heldByMoney
		}
		switch {
		// What the workspace asks and spends isn't a grantee's to see.
		case !limits.PerHour.Allows(lastHour+1) && q.Grantee != nil:
			return model.FoundryQuestionRefusal{Reason: "too many questions have been asked here in the last hour; try again later"}
		case !limits.PerHour.Allows(lastHour + 1):
			return model.FoundryQuestionRefusal{Reason: fmt.Sprintf("the workspace has asked %d questions in the last hour; try again later", lastHour)}
		case held(!limits.CapMicros.Allows(settled+q.MaxUSDMicros)) && q.Grantee != nil:
			return model.FoundryQuestionRefusal{Budget: true, Reason: "this workspace's questions are used up for the month"}
		case held(!limits.CapMicros.Allows(settled + q.MaxUSDMicros)):
			return model.FoundryQuestionRefusal{Budget: true,
				Reason: fmt.Sprintf("the workspace has spent this month's $%.2f of questions", float64(limits.CapMicros)/1e6)}
		}
		if q.Grantee != nil {
			var ownHour, ownSettled int64
			// Its live questions count at their caps: its budget is checked only here.
			if err := tx.db.QueryRowContext(ctx, `SELECT
  COUNT(CASE WHEN q.created_at >= NOW(6) - INTERVAL 1 HOUR THEN 1 END),
  COALESCE(SUM(CASE WHEN q.status IN ('queued', 'running') THEN q.max_usd_micros
                    WHEN q.charged_at >= ? THEN q.usd_micros END), 0)
FROM foundry_question_grantees g JOIN foundry_questions q ON q.id = g.question_id
WHERE g.principal_kind=? AND g.principal_id=? AND q.workspace_id=?`,
				limits.Since.UTC(), q.Grantee.Kind.String(), q.Grantee.ID, q.WorkspaceID).Scan(&ownHour, &ownSettled); err != nil {
				return err
			}
			switch {
			case !limits.GranteePerHour.Allows(ownHour + 1):
				return model.FoundryQuestionRefusal{Reason: fmt.Sprintf("you have asked %d questions in the last hour; try again later", ownHour)}
			case held(!limits.GranteeCapMicros.Allows(ownSettled + q.MaxUSDMicros)):
				return model.FoundryQuestionRefusal{Budget: true,
					Reason: fmt.Sprintf("you have spent this month's $%.2f of questions", float64(limits.GranteeCapMicros)/1e6)}
			}
		}
		_, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_questions
  (id, workspace_id, ontology_id, load_id, version_id, thread_id, question, focus, as_of, scope, status, client_token, max_usd_micros,
   asked_by_user_id, origin)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?, ?, ?)`,
			q.ID, q.WorkspaceID, q.OntologyID, q.LoadID, q.VersionID, q.ThreadID, q.Question, nullJSON(q.Focus), nullDay(q.ValidAt), scope,
			q.ClientToken, q.MaxUSDMicros, q.AskedByUserID, q.Origin.String())
		if isDuplicateKey(err) {
			return ErrConflict
		}
		if err != nil || q.Grantee == nil {
			return err
		}
		seen, err := seenJSON(q.Seen)
		if err != nil {
			return err
		}
		if _, err = tx.db.ExecContext(ctx, `INSERT INTO foundry_question_grantees (question_id, ontology_id, principal_kind, principal_id, seen)
VALUES (?, ?, ?, ?, ?)`, q.ID, q.OntologyID, q.Grantee.Kind.String(), q.Grantee.ID, seen); err != nil {
			return err
		}
		return tx.addSourceItems(ctx, "foundry_question_source_items", "question_id", q.ID, q.SeenItems)
	})
}

// SetFoundryQuestionOrigin marks the workspace's ontology's question id as
// Founder's (model.FoundryQuestionOriginFounder) or an automation's
// (model.FoundryQuestionOriginAutomation): the API stored the caller it saw,
// which a Founder turn's ask reaches as (a person, an MCP agent or a
// grantee), and Founder's worker marks its own as soon as the API has
// stored it. Any other origin is refused: the API stores those. A question
// the ontology doesn't have is ErrNotFound; marking one again changes
// nothing.
func (s *mysqlDB) SetFoundryQuestionOrigin(ctx context.Context, workspaceID, ontologyID, id string, origin model.FoundryQuestionOrigin) error {
	if origin != model.FoundryQuestionOriginFounder && origin != model.FoundryQuestionOriginAutomation {
		return fmt.Errorf("only Founder's questions are marked after they are asked, not %s", origin)
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_questions SET origin=? WHERE id=? AND ontology_id=? AND workspace_id=?`,
		origin.String(), id, ontologyID, workspaceID)
}

// SetFoundryQuestionSeen records what the grantee that asked a question held of
// its load when it ran, when that wasn't all of it (nil when it was), and the
// items of audienced sources its documents were of, in place of those
// recorded before.
func (s *mysqlDB) SetFoundryQuestionSeen(ctx context.Context, questionID string, seen *access.Inputs, items []access.ItemRef) error {
	raw, err := seenJSON(seen)
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *mysqlDB) error {
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_question_grantees SET seen=? WHERE question_id=?`, raw, questionID); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_question_source_items WHERE question_id=?`, questionID); err != nil {
			return err
		}
		return tx.addSourceItems(ctx, "foundry_question_source_items", "question_id", questionID, items)
	})
}

// addSourceItems records items as read by the question or thread id
// (keyColumn of table), beside those recorded already.
func (s *mysqlDB) addSourceItems(ctx context.Context, table, keyColumn, id string, items []access.ItemRef) error {
	for chunk := range slices.Chunk(access.SortItems(slices.Clone(items)), sourceAudienceChunk) {
		args := make([]any, 0, 3*len(chunk))
		for _, i := range chunk {
			args = append(args, id, i.ConnectorID, i.Item)
		}
		if _, err := s.db.ExecContext(ctx, `INSERT IGNORE INTO `+table+` (`+keyColumn+`, connector_id, item_key) VALUES `+
			strings.TrimSuffix(strings.Repeat("(?, ?, ?),", len(chunk)), ","), args...); err != nil {
			return fmt.Errorf("record the source items %s %s read: %w", keyColumn, id, err)
		}
	}
	return nil
}

// parseSourceItems reads the JSON array of [connector id, item key] pairs a
// column's subquery aggregates (NULL for none), sorted.
func parseSourceItems(raw sql.NullString) ([]access.ItemRef, error) {
	if !raw.Valid {
		return nil, nil
	}
	var pairs [][2]string
	if err := json.Unmarshal([]byte(raw.String), &pairs); err != nil {
		return nil, fmt.Errorf("read source items: %w", err)
	}
	items := make([]access.ItemRef, len(pairs))
	for i, p := range pairs {
		items[i] = access.ItemRef{ConnectorID: p[0], Item: p[1]}
	}
	return access.SortItems(items), nil
}

// seenJSON is what a question saw, as the column stores it.
func seenJSON(seen *access.Inputs) (any, error) {
	if seen == nil {
		return nil, nil
	}
	raw, err := json.Marshal(seen)
	if err != nil {
		return nil, err
	}
	return string(raw), nil
}

// askedBy is the condition that a question was asked by grantee: always
// true for nil, the host's caller, who sees every question.
func askedBy(grantee *access.Principal) (string, []any) {
	if grantee == nil {
		return "", nil
	}
	return "id IN (SELECT question_id FROM foundry_question_grantees WHERE principal_kind=? AND principal_id=?)",
		[]any{grantee.Kind.String(), grantee.ID}
}

func (s *mysqlDB) GetFoundryQuestion(ctx context.Context, ontologyID, id string) (*model.FoundryQuestion, error) {
	return scanFoundryQuestion(s.db.QueryRowContext(ctx, "SELECT "+foundryQuestionColumns+`
FROM foundry_questions WHERE id=? AND ontology_id=?`, id, ontologyID))
}

func (s *mysqlDB) GetFoundryQuestionByClientToken(ctx context.Context, ontologyID, clientToken string) (*model.FoundryQuestion, error) {
	return scanFoundryQuestion(s.db.QueryRowContext(ctx, "SELECT "+foundryQuestionColumns+`
FROM foundry_questions WHERE ontology_id=? AND client_token=?`, ontologyID, clientToken))
}

// ListFoundryQuestions returns the ontology's questions, or one thread's when
// threadID is set, newest first, a page of limit at a time: only those
// grantee asked, unless it is nil.
func (s *mysqlDB) ListFoundryQuestions(ctx context.Context, ontologyID, threadID, pageToken string, limit int,
	grantee *access.Principal) ([]*model.FoundryQuestion, string, error) {
	conds := []string{"ontology_id=?"}
	args := []any{ontologyID}
	if cond, condArgs := askedBy(grantee); cond != "" {
		conds = append(conds, cond)
		args = append(args, condArgs...)
	}
	if threadID != "" {
		conds = append(conds, "thread_id=?")
		args = append(args, threadID)
	}
	if pageToken != "" {
		cursor, err := decodeTimeIDCursor(pageToken)
		if err != nil {
			return nil, "", err
		}
		conds = append(conds, "(created_at < ? OR (created_at = ? AND id < ?))")
		args = append(args, cursor.CreatedAt, cursor.CreatedAt, cursor.ID)
	}
	out, err := s.queryFoundryQuestions(ctx, "SELECT "+foundryQuestionColumns+" FROM foundry_questions"+whereClause(conds)+
		fmt.Sprintf(" ORDER BY created_at DESC, id DESC LIMIT %d", limit+1), args...)
	if err != nil || len(out) <= limit {
		return out, "", err
	}
	next, err := encodeTimeIDCursor(out[limit-1].CreatedAt, out[limit-1].ID)
	return out[:limit], next, err
}

// ListFoundryQuestionHistory returns up to limit answered questions of q's
// thread asked before q, oldest first: what the agent is told was said. A
// grantee's question is told only what the same grantee asked.
func (s *mysqlDB) ListFoundryQuestionHistory(ctx context.Context, q *model.FoundryQuestion, limit int) ([]*model.FoundryQuestion, error) {
	cond, args := askedBy(q.Grantee)
	if cond != "" {
		cond = " AND " + cond
	}
	args = append([]any{q.ThreadID, q.OntologyID, q.CreatedAt, q.CreatedAt, q.ID}, append(args, limit)...)
	out, err := s.queryFoundryQuestions(ctx, "SELECT "+foundryQuestionColumns+` FROM foundry_questions
WHERE thread_id=? AND ontology_id=? AND status='answered' AND (created_at < ? OR (created_at = ? AND id < ?))`+cond+`
ORDER BY created_at DESC, id DESC LIMIT ?`, args...)
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, err
}

// ListFoundryQuestionThreadScopes returns what up to limit questions of q's
// thread asked before q say of where q reads when it was sent no scope,
// newest first: each one's sent scope and its result's scope record, with
// its load and what its grantee held of it, so the ask worker keeps a
// grantee to the questions it may be told of, as it keeps its history. As
// ListFoundryQuestionHistory, a grantee's question sees only what the same
// grantee asked; unlike it, every status counts, and a question that says
// nothing (sent none, and no result with a scope: queued, a whole version's,
// or from before scopes) is left out, so it never takes one of the limit's
// places.
func (s *mysqlDB) ListFoundryQuestionThreadScopes(ctx context.Context, q *model.FoundryQuestion, limit int) ([]model.ThreadScopeRow, error) {
	cond, args := askedBy(q.Grantee)
	if cond != "" {
		cond = " AND " + cond
	}
	args = append([]any{q.ThreadID, q.OntologyID, q.CreatedAt, q.CreatedAt, q.ID}, append(args, limit)...)
	rows, err := s.db.QueryContext(ctx, `SELECT id, load_id, scope, record,
       (SELECT g.seen FROM foundry_question_grantees g WHERE g.question_id = t.id),
       (SELECT JSON_ARRAYAGG(JSON_ARRAY(i.connector_id, i.item_key)) FROM foundry_question_source_items i WHERE i.question_id = t.id)
FROM (SELECT id, load_id, created_at, scope, JSON_EXTRACT(result, '$.scope') AS record FROM foundry_questions
      WHERE thread_id=? AND ontology_id=? AND (created_at < ? OR (created_at = ? AND id < ?))`+cond+`) t
WHERE scope IS NOT NULL OR (record IS NOT NULL AND JSON_TYPE(record) <> 'NULL')
ORDER BY created_at DESC, id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, func(scanner rowScanner) (model.ThreadScopeRow, error) {
		var r model.ThreadScopeRow
		var scope, record, seen, seenItems sql.NullString
		if err := scanner.Scan(&r.ID, &r.LoadID, &scope, &record, &seen, &seenItems); err != nil {
			return r, err
		}
		var err error
		if r.Scope, err = model.ParseQuestionScope([]byte(scope.String)); err != nil {
			return r, fmt.Errorf("foundry question %s: read its scope: %w", r.ID, err)
		}
		if record.Valid && record.String != "null" {
			r.Record = json.RawMessage(record.String)
		}
		if seen.Valid {
			r.Seen = &access.Inputs{}
			if err := json.Unmarshal([]byte(seen.String), r.Seen); err != nil {
				return r, fmt.Errorf("foundry question %s: read what it saw: %w", r.ID, err)
			}
		}
		if r.SeenItems, err = parseSourceItems(seenItems); err != nil {
			return r, fmt.Errorf("foundry question %s: %w", r.ID, err)
		}
		return r, nil
	})
}

// SumFoundryQuestionSpend is what the workspace's questions charged since
// since (claimed since then, whenever they were asked) spent, and what the
// running ones among them hold back: the month's side of the budget the claim
// checks.
func (s *mysqlDB) SumFoundryQuestionSpend(ctx context.Context, workspaceID string, since time.Time) (model.FoundryQuestionSpend, error) {
	var out model.FoundryQuestionSpend
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(usd_micros), 0), COALESCE(SUM(reserved_micros), 0)
FROM foundry_questions WHERE workspace_id=? AND charged_at >= ?`, workspaceID, since.UTC()).Scan(&out.SpentMicros, &out.ReservedMicros)
	return out, err
}

// SumFoundryGranteeQuestionSpend is SumFoundryQuestionSpend of one grantee's
// questions alone.
func (s *mysqlDB) SumFoundryGranteeQuestionSpend(ctx context.Context, workspaceID string, grantee access.Principal, since time.Time) (model.FoundryQuestionSpend, error) {
	var out model.FoundryQuestionSpend
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(q.usd_micros), 0), COALESCE(SUM(q.reserved_micros), 0)
FROM foundry_question_grantees g JOIN foundry_questions q ON q.id = g.question_id
WHERE g.principal_kind=? AND g.principal_id=? AND q.workspace_id=? AND q.charged_at >= ?`,
		grantee.Kind.String(), grantee.ID, workspaceID, since.UTC()).Scan(&out.SpentMicros, &out.ReservedMicros)
	return out, err
}

// dueFoundryQuestion is the condition of a question a claim may take: a
// queued one whose time has come, or a running one whose lease ran out.
const dueFoundryQuestion = `((status='queued' AND next_attempt_at <= NOW(6)) OR (status='running' AND lease_until < NOW(6)))`

// ClaimFoundryQuestion leases the oldest due question to workerID. It finds
// a candidate without locking it, then decides it in a transaction of its
// own that locks its workspace, then the question, as CreateFoundryQuestion
// locks the workspace before it inserts: a claim's lock on a question never
// waits for a workspace an ask holds while the ask waits for it. The
// workspace's running questions and month are read after any claim that
// changed them committed. The month holds what the questions charged to it
// (claimed in it, whenever they were asked) spent and reserve; a question
// that runs is charged to it from now on, with all it spent before:
//  1. Its month can't fit it (what the month's other questions settled, plus
//     what it spent, plus its cap, passes the budget): it fails for good.
//  2. Its workspace runs claim.Limits.Running questions under live leases, or
//     the month's reservations leave too little of it: it is queued again
//     claim.Defer from now, behind the questions after it, its error saying
//     which limit holds it back ("waiting: ..."; for a grantee, without the
//     workspace's count), in place of any a retry left.
//
// The month's money holds back no question of a workspace whose questions
// run on a model priced free (Limits.Unmetered): only the running count
// does.
//  3. Otherwise it runs, reserving its cap, charged to the month; a
//     reservation a dead attempt left is charged as spent first, since what
//     that attempt spent is unknown (an attempt on a model priced free gives
//     its reservation back as it starts, ReleaseFoundryQuestionReservation,
//     so it leaves none). Taken from the queue, it loses the error a retry or
//     a deferral left (why the attempt before failed, or that it waited), as
//     claimLease's rows do.
//
// A question of a workspace that may start no work (Workspaces.Stopped) fails
// for good, charged nothing but what an attempt before spent: an answer
// weeks later serves no one.
//
// A backlog asked before the month and claimed in it is held to the month's
// budget like any other question.
//
// A candidate another claim or a cancel took first is passed over. Nil means
// no question is due, or none of the first few could run.
func (s *mysqlDB) ClaimFoundryQuestion(ctx context.Context, workerID string, claim model.FoundryQuestionClaim) (*model.FoundryQuestion, error) {
	l := claim.Limits
	if workerID == "" || claim.Lease <= 0 || claim.Defer <= 0 || l.Running < 1 {
		return nil, fmt.Errorf("invalid foundry question claim")
	}
	for range claimFoundryQuestionTries {
		var candidate, workspaceID string
		err := s.db.QueryRowContext(ctx, `SELECT id, workspace_id FROM foundry_questions WHERE `+dueFoundryQuestion+`
ORDER BY next_attempt_at, id LIMIT 1`).Scan(&candidate, &workspaceID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("find a due foundry question: %w", err)
		}
		var claimed *model.FoundryQuestion
		err = s.withTx(ctx, func(tx *mysqlDB) error {
			claimed = nil
			gone := tx.workspaces.Lock(ctx, tx.db, workspaceID)
			if gone != nil && !errors.Is(gone, ErrNotFound) {
				return gone
			}
			q, err := scanFoundryQuestion(tx.db.QueryRowContext(ctx, "SELECT "+foundryQuestionColumns+`
FROM foundry_questions WHERE id=? AND `+dueFoundryQuestion+` FOR UPDATE`, candidate))
			switch {
			case errors.Is(err, ErrNotFound):
				return nil
			case err != nil:
				return err
			case gone != nil:
				return tx.endFoundryQuestion(ctx, q.ID, model.FoundryQuestionFailed, "the workspace was deleted")
			}
			if stopped, err := tx.workStopped(ctx, q.WorkspaceID); err != nil {
				return err
			} else if stopped {
				return tx.endFoundryQuestion(ctx, q.ID, model.FoundryQuestionFailed, planEnded)
			}
			var running int
			var settled, reserved int64
			if err := tx.db.QueryRowContext(ctx, `SELECT
  COUNT(CASE WHEN status='running' AND lease_until >= NOW(6) THEN 1 END),
  COALESCE(SUM(CASE WHEN charged_at >= ? THEN usd_micros END), 0),
  COALESCE(SUM(CASE WHEN charged_at >= ? THEN reserved_micros END), 0)
FROM foundry_questions WHERE workspace_id=? AND id<>? AND (status='running' OR charged_at >= ?)`,
				l.Since.UTC(), l.Since.UTC(), q.WorkspaceID, q.ID, l.Since.UTC()).Scan(&running, &settled, &reserved); err != nil {
				return err
			}
			own := q.Spend.USDMicros + q.ReservedMicros + q.MaxUSDMicros
			money := l.HeldByMoney(ctx, q.WorkspaceID, !l.CapMicros.Allows(settled+reserved+own))
			switch {
			case money && !l.CapMicros.Allows(settled+own):
				return tx.endFoundryQuestion(ctx, q.ID, model.FoundryQuestionFailed,
					fmt.Sprintf("the workspace has spent this month's $%.2f of questions", float64(l.CapMicros)/1e6))
			case running >= l.Running || money:
				why := "waiting: this month's question budget can't hold it until running questions settle"
				switch {
				case running >= l.Running && q.Grantee != nil:
					// What the workspace runs isn't a grantee's to see.
					why = "waiting: the workspace runs as many questions at once as it may"
				case running >= l.Running:
					why = fmt.Sprintf("waiting: %d of the workspace's questions are running, the most at once", running)
				}
				_, err := tx.db.ExecContext(ctx, `UPDATE foundry_questions
SET status='queued', lease_owner=NULL, lease_until=NULL, usd_micros=usd_micros+reserved_micros, reserved_micros=0,
    next_attempt_at=NOW(6) + INTERVAL ? MICROSECOND, error=?
WHERE id=?`, claim.Defer.Microseconds(), why, q.ID)
				return err
			}
			leaseUntil := time.Now().UTC().Add(claim.Lease)
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_questions
SET error=IF(status='queued', NULL, error),
    status='running', attempts=attempts+1, lease_owner=?, lease_until=?, usd_micros=usd_micros+reserved_micros,
    reserved_micros=max_usd_micros, charged_at=NOW(6), started_at=COALESCE(started_at, NOW(6))
WHERE id=?`, workerID, leaseUntil, q.ID); err != nil {
				return err
			}
			claimed, err = scanFoundryQuestion(tx.db.QueryRowContext(ctx, "SELECT "+foundryQuestionColumns+` FROM foundry_questions WHERE id=?`, q.ID))
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("claim foundry question: %w", err)
		}
		if claimed != nil {
			return claimed, nil
		}
	}
	return nil, nil
}

// endFoundryQuestion ends a live question for good with status and why,
// charging any reservation it holds as spent.
func (s *mysqlDB) endFoundryQuestion(ctx context.Context, id string, status model.FoundryQuestionStatus, why string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE foundry_questions
SET status=?, error=?, lease_owner=NULL, lease_until=NULL, usd_micros=usd_micros+reserved_micros, reserved_micros=0,
    finished_at=NOW(6)
WHERE id=?`, string(status), why, id)
	return err
}

// RenewFoundryQuestionLease extends the lease; ErrNotFound means workerID
// lost it, to another worker or to a cancel.
func (s *mysqlDB) RenewFoundryQuestionLease(ctx context.Context, id, workerID string, lease time.Duration) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_questions SET lease_until=?`+ownedFoundryQuestion,
		time.Now().UTC().Add(lease), id, workerID)
}

// ReleaseFoundryQuestionReservation gives back what workerID's running
// attempt holds of the month: an attempt on a model priced free spends
// nothing, so a lease it loses, or a cancel, then charges nothing either.
// ErrNotFound means workerID lost the lease, to another worker or to a
// cancel, and nothing changed.
func (s *mysqlDB) ReleaseFoundryQuestionReservation(ctx context.Context, id, workerID string) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_questions SET reserved_micros=0`+ownedFoundryQuestion, id, workerID)
}

// AppendFoundryQuestionEvents stores events after the question's newest, in
// order, while workerID holds its lease; ErrNotFound means it lost it, to
// another worker or to a cancel, and nothing was stored.
func (s *mysqlDB) AppendFoundryQuestionEvents(ctx context.Context, id, workerID string, events []json.RawMessage) error {
	if len(events) == 0 {
		return nil
	}
	return s.withTx(ctx, func(tx *mysqlDB) error {
		var last int
		err := tx.db.QueryRowContext(ctx, `SELECT last_seq FROM foundry_questions`+ownedFoundryQuestion+` FOR UPDATE`, id, workerID).Scan(&last)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		args := make([]any, 0, 3*len(events))
		for i, e := range events {
			args = append(args, id, last+1+i, string(e))
		}
		if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_question_events (question_id, seq, event) VALUES `+
			strings.TrimSuffix(strings.Repeat("(?, ?, ?), ", len(events)), ", "), args...); err != nil {
			return err
		}
		_, err = tx.db.ExecContext(ctx, `UPDATE foundry_questions SET last_seq=? WHERE id=?`, last+len(events), id)
		return err
	})
}

// ListFoundryQuestionEvents returns up to limit of the question's events
// after afterSeq, in order.
func (s *mysqlDB) ListFoundryQuestionEvents(ctx context.Context, questionID string, afterSeq, limit int) ([]model.FoundryQuestionEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, event, created_at FROM foundry_question_events
WHERE question_id=? AND seq > ? ORDER BY seq LIMIT ?`, questionID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.FoundryQuestionEvent
	for rows.Next() {
		var e model.FoundryQuestionEvent
		var event string
		if err := rows.Scan(&e.Seq, &event, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.Event = json.RawMessage(event)
		out = append(out, e)
	}
	return out, rows.Err()
}

// SettleFoundryQuestion ends workerID's attempt with outcome, releasing its
// reservation and adding what it spent; ErrNotFound means it lost the lease,
// to another worker or to a cancel, and nothing was recorded.
func (s *mysqlDB) SettleFoundryQuestion(ctx context.Context, id, workerID string, o model.FoundryQuestionOutcome) error {
	if err := o.Validate(); err != nil {
		return fmt.Errorf("settle foundry question %s: %w", id, err)
	}
	spend := o.Spend
	if o.RetryAt != nil {
		given := 0
		if o.Uncounted {
			given = 1
		}
		return execOrNotFound(ctx, s.db, `UPDATE foundry_questions
SET status='queued', lease_owner=NULL, lease_until=NULL, next_attempt_at=?, attempts=attempts-?, error=?, reserved_micros=0,
    usd_micros=usd_micros+?, input_tokens=input_tokens+?, output_tokens=output_tokens+?`+ownedFoundryQuestion,
			o.RetryAt.UTC(), given, nullString(o.Error), spend.USDMicros, spend.InputTokens, spend.OutputTokens, id, workerID)
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_questions
SET status=?, result=?, error=?, lease_owner=NULL, lease_until=NULL, reserved_micros=0, finished_at=NOW(6),
    usd_micros=usd_micros+?, input_tokens=input_tokens+?, output_tokens=output_tokens+?`+ownedFoundryQuestion,
		string(o.Status), nullJSON(o.Result), nullString(o.Error), spend.USDMicros, spend.InputTokens, spend.OutputTokens, id, workerID)
}

// CancelFoundryQuestion ends a queued or running question as cancelled. A
// running one's reservation is charged as spent: its attempt loses its lease,
// stops, and records nothing. Cancelling a cancelled question returns it;
// ErrConflict means the question ended otherwise.
func (s *mysqlDB) CancelFoundryQuestion(ctx context.Context, ontologyID, id string) (*model.FoundryQuestion, error) {
	var out *model.FoundryQuestion
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		q, err := scanFoundryQuestion(tx.db.QueryRowContext(ctx, "SELECT "+foundryQuestionColumns+`
FROM foundry_questions WHERE id=? AND ontology_id=? FOR UPDATE`, id, ontologyID))
		switch {
		case err != nil:
			return err
		case q.Status == model.FoundryQuestionCancelled:
			out = q
			return nil
		case !q.Status.Live():
			return ErrConflict
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_questions
SET status='cancelled', lease_owner=NULL, lease_until=NULL, usd_micros=usd_micros+reserved_micros, reserved_micros=0,
    finished_at=NOW(6)
WHERE id=?`, id); err != nil {
			return err
		}
		out, err = scanFoundryQuestion(tx.db.QueryRowContext(ctx, "SELECT "+foundryQuestionColumns+` FROM foundry_questions WHERE id=?`, id))
		return err
	})
	return out, err
}

// RateFoundryQuestion stores r, replacing the rating its person gave the
// question before, and returns it as stored. The caller checked that the
// question is one the person may see and that its answer is rateable.
func (s *mysqlDB) RateFoundryQuestion(ctx context.Context, r model.FoundryQuestionRating) (model.FoundryQuestionRating, error) {
	if r.QuestionID == "" || r.UserID == "" || r.Grade == (model.QuestionGrade{}) {
		return model.FoundryQuestionRating{}, fmt.Errorf("a question rating needs its question, person and grade")
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO foundry_question_ratings (question_id, user_id, rating, note)
VALUES (?, ?, ?, ?)
ON DUPLICATE KEY UPDATE rating=VALUES(rating), note=VALUES(note), updated_at=NOW(6)`,
		r.QuestionID, r.UserID, r.Grade.Int(), nullString(r.Note)); err != nil {
		return model.FoundryQuestionRating{}, err
	}
	stored, err := s.ListFoundryQuestionRatings(ctx, r.UserID, []string{r.QuestionID})
	if err != nil {
		return model.FoundryQuestionRating{}, err
	}
	return stored[r.QuestionID], nil
}

// ListFoundryQuestionRatings returns userID's ratings of the questions
// questionIDs names, by question ID; a question they haven't rated is absent.
func (s *mysqlDB) ListFoundryQuestionRatings(ctx context.Context, userID string, questionIDs []string) (map[string]model.FoundryQuestionRating, error) {
	out := map[string]model.FoundryQuestionRating{}
	if userID == "" || len(questionIDs) == 0 {
		return out, nil
	}
	args := []any{userID}
	for _, id := range questionIDs {
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT question_id, rating, note, updated_at FROM foundry_question_ratings
WHERE user_id=? AND question_id IN (?`+strings.Repeat(", ?", len(questionIDs)-1)+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		r := model.FoundryQuestionRating{UserID: userID}
		var rating int32
		var note sql.NullString
		if err := rows.Scan(&r.QuestionID, &rating, &note, &r.RatedAt); err != nil {
			return nil, err
		}
		if r.Grade, err = model.NewQuestionGrade(rating); err != nil {
			return nil, fmt.Errorf("question %s: %w", r.QuestionID, err)
		}
		r.Note = note.String
		out[r.QuestionID] = r
	}
	return out, rows.Err()
}

func (s *mysqlDB) queryFoundryQuestions(ctx context.Context, query string, args ...any) ([]*model.FoundryQuestion, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanFoundryQuestion)
}

func scanFoundryQuestion(scanner rowScanner) (*model.FoundryQuestion, error) {
	var q model.FoundryQuestion
	var status, origin string
	var focus, scope, result, errText, clientToken, leaseOwner, askedBy, grantee, seen, seenItems sql.NullString
	var validAt, leaseUntil, startedAt, finishedAt sql.NullTime
	spend := &q.Spend
	if err := scanner.Scan(&q.ID, &q.WorkspaceID, &q.OntologyID, &q.LoadID, &q.VersionID, &q.ThreadID, &q.Question, &focus, &validAt, &scope, &status,
		&result, &errText, &clientToken, &leaseOwner, &leaseUntil, &q.Attempts, &q.NextAttemptAt, &q.MaxUSDMicros,
		&q.ReservedMicros, &spend.USDMicros, &spend.InputTokens, &spend.OutputTokens, &q.LastSeq, &askedBy, &origin, &q.CreatedAt,
		&startedAt, &finishedAt, &grantee, &seen, &seenItems,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	q.Status = model.FoundryQuestionStatus(status)
	var err error
	if q.Origin, err = model.ParseFoundryQuestionOrigin(origin); err != nil {
		return nil, fmt.Errorf("foundry question %s: %w", q.ID, err)
	}
	// NULL, no bytes, is a question that sent none.
	if q.Scope, err = model.ParseQuestionScope([]byte(scope.String)); err != nil {
		return nil, fmt.Errorf("foundry question %s: read its scope: %w", q.ID, err)
	}
	if seen.Valid {
		q.Seen = &access.Inputs{}
		if err := json.Unmarshal([]byte(seen.String), q.Seen); err != nil {
			return nil, fmt.Errorf("foundry question %s: read what it saw: %w", q.ID, err)
		}
	}
	if q.SeenItems, err = parseSourceItems(seenItems); err != nil {
		return nil, fmt.Errorf("foundry question %s: %w", q.ID, err)
	}
	if grantee.Valid {
		kind, id, _ := strings.Cut(grantee.String, " ")
		k, err := access.ParsePrincipalKind(kind)
		if err != nil {
			return nil, err
		}
		q.Grantee = &access.Principal{Kind: k, ID: id}
	}
	for _, f := range []struct {
		src sql.NullString
		dst *json.RawMessage
	}{{focus, &q.Focus}, {result, &q.Result}} {
		if f.src.Valid {
			*f.dst = json.RawMessage(f.src.String)
		}
	}
	for _, f := range []struct {
		src sql.NullString
		dst **string
	}{{errText, &q.Error}, {clientToken, &q.ClientToken}, {leaseOwner, &q.LeaseOwner}, {askedBy, &q.AskedByUserID}} {
		if f.src.Valid {
			*f.dst = &f.src.String
		}
	}
	for _, f := range []struct {
		src sql.NullTime
		dst **time.Time
	}{{validAt, &q.ValidAt}, {leaseUntil, &q.LeaseUntil}, {startedAt, &q.StartedAt}, {finishedAt, &q.FinishedAt}} {
		if f.src.Valid {
			*f.dst = &f.src.Time
		}
	}
	return &q, nil
}

// nullDay is a day as a nullable DATE column's value, YYYY-MM-DD in UTC:
// NULL when nil.
func nullDay(day *time.Time) any {
	if day == nil {
		return nil
	}
	return day.UTC().Format(time.DateOnly)
}

// nullScope is a question's scope as its nullable JSON column's value: NULL
// when it sent none.
func nullScope(scope model.QuestionScope) (any, error) {
	if scope == nil {
		return nil, nil
	}
	raw, err := model.MarshalQuestionScope(scope)
	if err != nil {
		return nil, err
	}
	return string(raw), nil
}
