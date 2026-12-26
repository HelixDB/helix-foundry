package store

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/helixdb/helix-foundry/backend/access"
	"github.com/helixdb/helix-foundry/backend/agentquestion"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// foundryAgentThreadScans bounds the reads of one page of a restricted
// member's threads (ListFoundryAgentThreads with keep).
const foundryAgentThreadScans = 10

// The Assistant's threads, turns, transcript and actions
// (migrations/20261130110000_foundry_agent.sql). A turn is claimed, leased,
// renewed and settled as a question is (foundry_questions.go); its events and
// transcript are written only while its worker holds its lease.

const foundryAgentThreadColumns = `id, workspace_id, principal_kind, user_id, kind, title, runtime, runtime_session_id, granted_targets, slack_searched,
  gmail_account_id, gmail_read_at, pinned_at, group_id, settle_mark, settle_marked_at, created_at, updated_at,
  (SELECT JSON_ARRAYAGG(JSON_ARRAY(i.connector_id, i.item_key)) FROM foundry_agent_thread_source_items i WHERE i.thread_id = foundry_agent_threads.id)`

// foundryAgentThreadReads are a thread's first turn's surface, whether a
// turn of it is live (an EXISTS on the live_thread key) and whether a Slack
// turn of it wasn't private (on the thread key), after its columns where
// they are read (never under a lock: it would lock the turns).
const foundryAgentThreadReads = `, COALESCE((SELECT u.surface FROM foundry_agent_turns u WHERE u.thread_id=foundry_agent_threads.id
  ORDER BY u.created_at, u.id LIMIT 1), 'site'),
  EXISTS (SELECT 1 FROM foundry_agent_turns l WHERE l.live_thread=foundry_agent_threads.id),
  EXISTS (SELECT 1 FROM foundry_agent_turns c WHERE c.thread_id=foundry_agent_threads.id AND c.surface='slack' AND NOT c.slack_private)`

const foundryAgentTurnColumns = `id, workspace_id, thread_id, principal_kind, user_id, runtime, kind, surface, read_only, slack_user_id, slack_private, input,
       model, effort, automation_run_id, automation_node_id, page_context,
       asked, answers, status, error, client_token,
       lease_owner, lease_until, attempts, next_attempt_at, max_usd_micros, reserved_micros, usd_micros, lost_micros, input_tokens,
       output_tokens, steps, last_seq, created_at, started_at, finished_at`

const foundryAgentActionColumns = `id, turn_id, thread_id, workspace_id, principal_kind, user_id, operation, target, payload, payload_hash, display,
       target_named_by_user, confirmation_id, confirmation_token_sealed, confirmation_key_id, status, result, error, expires_at,
       decided_by, decided_at, created_at`

const ownedFoundryAgentTurn = ` WHERE id=? AND status='running' AND lease_owner=?`

// unclaimedFoundryAgentTurn is a turn that waited for a claim since a time
// (its two arguments): queued and due since then, or running under a lease
// that ran out then.
const unclaimedFoundryAgentTurn = `((status='queued' AND next_attempt_at < ?) OR (status='running' AND lease_until < ?))`

// endedFoundryAgentTurn is what ending a turn sets, whatever its status: it
// gives back its lease and charges its reservation.
const endedFoundryAgentTurn = `lease_owner=NULL, lease_until=NULL, usd_micros=usd_micros+reserved_micros, reserved_micros=0, finished_at=NOW(6)`

// dueFoundryAgentTurn is a turn a claim may take: queued and due, or running
// under a lease that ran out.
const dueFoundryAgentTurn = `((status='queued' AND next_attempt_at <= NOW(6)) OR (status='running' AND lease_until < NOW(6)))`

// claimFoundryAgentTurnTries bounds the turns one claim looks at.
const claimFoundryAgentTurnTries = 20

// CreateFoundryAgentTurn queues t, a person's message or their answers, under
// the workspace's limits, in one transaction holding the workspace's lock,
// then the thread's, with first, when not nil, as its first event:
//   - thread is the new thread t starts, or nil for t.ThreadID, which must be
//     t.Principal's own live thread (ErrNotFound otherwise);
//   - answers (t.Answers, checked by the caller against the questions) answer
//     the thread's newest turn, t.Input, which ended done having asked its
//     person (FoundryAgentQuestionsClosed otherwise: answered, or the thread
//     went on);
//   - the principal has no turn with t's client token (ErrConflict: a
//     double click, which the caller answers with that turn);
//   - a message on Foundry's site (model.FoundryAgentSurfaceSite) sent while
//     the thread has a live turn, an action running or messages held is
//     stored held, at most model.FoundryAgentMaxHeld of them
//     (FoundryAgentQueueFull), and waits for the thread to be free
//     (wakeFoundryAgentThread); any other turn needs the thread with no live
//     turn and no action running (FoundryAgentThreadBusy). A click that ran
//     past model.FoundryAgentExecutingFor is ended unknown;
//   - a Slack turn that isn't private (its answer posts to a channel) goes
//     to no thread a turn of which searched Slack (FoundryAgentSlackSearched):
//     that thread's answers may hold what someone's own search found;
//   - no Slack turn, a private one neither, goes to a thread a turn of which
//     read its person's Gmail (FoundryAgentMailRead): Foundry erases that
//     thread, and can't erase what Slack was sent of it;
//   - the principal sent fewer than limits.PerHour messages and answers in
//     the last hour (a bot counts its own, apart from every person's);
//   - what the month's people's turns and automation suggestions settled,
//     plus t's cap, is within limits.CapMicros.
//
// t takes its thread's runtime. t.MaxUSDMicros is an 'api' turn's cap: a
// helper's turn runs on its owner's subscription, and is stored with a cap
// of 0, spending nothing of the month's budget.
func (s *mysqlDB) CreateFoundryAgentTurn(ctx context.Context, t *model.FoundryAgentTurn, thread *model.FoundryAgentThread, limits model.FoundryAgentLimits,
	first json.RawMessage) error {
	answering := t.Kind == model.FoundryAgentTurnAnswers
	principal, err := foundryAgentPrincipalColumns(t.Principal)
	switch {
	case err != nil:
		return fmt.Errorf("foundry agent turn %s: %w", t.ID, err)
	case t.ID == "" || t.WorkspaceID == "" || t.ThreadID == "":
		return fmt.Errorf("foundry agent turn is missing an id")
	case t.Kind != model.FoundryAgentTurnMessage && !answering || strings.TrimSpace(t.Input) == "" || t.MaxUSDMicros <= 0:
		return fmt.Errorf("foundry agent turn %s is no message or answers with a cap", t.ID)
	case answering != (t.Answers != nil) || answering && thread != nil || t.Asked != nil:
		return fmt.Errorf("foundry agent turn %s: answers come exactly with an answers turn, of a thread that asked", t.ID)
	case thread != nil && (thread.ID != t.ThreadID || thread.WorkspaceID != t.WorkspaceID || thread.Principal != t.Principal):
		return fmt.Errorf("foundry agent turn %s isn't of its new thread", t.ID)
	case t.LeavesHelper && thread != nil:
		return fmt.Errorf("foundry agent turn %s: only an existing thread leaves its helper", t.ID)
	case limits.PerHour < 1 || limits.CapMicros <= 0:
		return fmt.Errorf("foundry agent limits must be positive")
	}
	if _, err := model.ParseFoundryAgentSurface(t.Surface.String()); err != nil {
		return fmt.Errorf("foundry agent turn %s: %w", t.ID, err)
	}
	slackUser, slackPrivate := any(nil), false
	if t.Slack != nil {
		if t.Surface != model.FoundryAgentSurfaceSlack || !model.ValidSlackID(t.Slack.UserID) {
			return fmt.Errorf("foundry agent turn %s: only a Slack turn names its Slack user, a Slack id", t.ID)
		}
		slackUser, slackPrivate = t.Slack.UserID, t.Slack.Private
	}
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if err := tx.workspaces.Lock(ctx, tx.db, t.WorkspaceID); err != nil {
			return err
		}
		runtime := model.FoundryAgentRuntimeAPI
		if thread != nil {
			granted, err := grantedTargetsJSON(thread.Granted)
			if err != nil {
				return err
			}
			if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_agent_threads (id, workspace_id, principal_kind, user_id, title, runtime, granted_targets)
VALUES (?, ?, ?, ?, ?, ?, ?)`, thread.ID, thread.WorkspaceID, principal.Kind.String(), principal.ID, thread.Title, string(thread.Runtime), granted); err != nil {
				return err
			}
			if thread.Granted != nil {
				if err := tx.addSourceItems(ctx, "foundry_agent_thread_source_items", "thread_id", thread.ID, thread.Granted.Items); err != nil {
					return err
				}
			}
			runtime = thread.Runtime
		} else {
			if err := tx.lockFoundryAgentThread(ctx, t.WorkspaceID, principal, t.ThreadID); err != nil {
				return err
			}
			var searched, readMail bool
			if err := tx.db.QueryRowContext(ctx, `SELECT runtime, slack_searched, gmail_account_id IS NOT NULL FROM foundry_agent_threads WHERE id=?`,
				t.ThreadID).Scan(&runtime, &searched, &readMail); err != nil {
				return err
			}
			inSlack := t.Surface == model.FoundryAgentSurfaceSlack
			switch {
			case inSlack && readMail:
				return model.FoundryAgentRefusal{Reason: model.FoundryAgentMailRead,
					Detail: "Founder read someone's own email in this thread, so it doesn't answer it in Slack: start a new thread"}
			case inSlack && !slackPrivate && searched:
				return model.FoundryAgentRefusal{Reason: model.FoundryAgentSlackSearched,
					Detail: "Founder searched someone's own Slack in this thread, so it doesn't answer it in a channel: start a new thread"}
			}
			if t.LeavesHelper {
				// Capped and counted as Foundry's worker's from this turn on.
				runtime = model.FoundryAgentRuntimeAPI
			}
		}
		maxMicros := t.MaxUSDMicros
		if runtime != model.FoundryAgentRuntimeAPI {
			maxMicros = 0
		}
		// A message on the site waits its turn; Slack's intake waits for the
		// thread itself (slackbot's busy), and anything else needs it free.
		holds := t.Kind == model.FoundryAgentTurnMessage && t.Surface == model.FoundryAgentSurfaceSite
		busy := tx.busyFoundryAgentThread(ctx, t.ThreadID)
		var refusal model.FoundryAgentRefusal
		if busy != nil {
			if sent, sentErr := tx.sentFoundryAgentTurn(ctx, t); sentErr != nil || sent {
				// A second click that waited on the first's thread lock finds its turn.
				return cmp.Or(sentErr, ErrConflict)
			}
			if !holds || !errors.As(busy, &refusal) {
				return busy
			}
		}
		var held int
		if err := tx.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_agent_turns WHERE thread_id=? AND status='held'`,
			t.ThreadID).Scan(&held); err != nil {
			return err
		}
		// A held message goes after those already waiting, even on a free
		// thread, which the insert then wakes.
		hold := holds && (busy != nil || held > 0)
		if hold && held >= model.FoundryAgentMaxHeld {
			return model.FoundryAgentRefusal{Reason: model.FoundryAgentQueueFull,
				Detail: fmt.Sprintf("%d messages already wait in this thread; let Founder answer, or edit or remove one", held)}
		}
		status := model.FoundryAgentTurnQueued
		if hold {
			status = model.FoundryAgentTurnHeld
		}
		if answering {
			if err := tx.openFoundryAgentQuestions(ctx, t.ThreadID, t.Input); err != nil {
				if sent, sentErr := tx.sentFoundryAgentTurn(ctx, t); sentErr != nil || sent {
					return cmp.Or(sentErr, ErrConflict)
				}
				return err
			}
		}
		var lastHour int
		var settled int64
		since := limits.Since.UTC()
		if err := tx.db.QueryRowContext(ctx, `SELECT
  (SELECT COUNT(*) FROM foundry_agent_turns WHERE workspace_id=? AND user_id=? AND principal_kind=? AND kind IN ('message', 'answers')
     AND sent_at >= NOW(6) - INTERVAL 1 HOUR),
  `+foundryAssistantSettled,
			t.WorkspaceID, principal.ID, principal.Kind.String(), t.WorkspaceID, since, t.WorkspaceID, since).Scan(&lastHour, &settled); err != nil {
			return err
		}
		switch {
		case lastHour >= limits.PerHour:
			return model.FoundryAgentRefusal{Reason: model.FoundryAgentPerHour,
				Detail: fmt.Sprintf("you have sent %d messages in the last hour; try again later", lastHour)}
		case maxMicros > 0 && settled+maxMicros > limits.CapMicros:
			return model.FoundryAgentRefusal{Reason: model.FoundryAgentBudget,
				Detail: fmt.Sprintf("the workspace has spent this month's $%.2f of Founder", float64(limits.CapMicros)/1e6)}
		}
		if t.LeavesHelper {
			// The thread is locked and idle (busyFoundryAgentThread): no helper
			// turn of it is left to claim it and keep a session on it.
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_threads SET runtime='api', runtime_session_id=NULL WHERE id=?`, t.ThreadID); err != nil {
				return err
			}
		}
		var answers json.RawMessage
		if answering {
			raw, err := json.Marshal(t.Answers)
			if err != nil {
				return fmt.Errorf("encode foundry agent turn %s's answers: %w", t.ID, err)
			}
			answers = raw
		}
		_, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_agent_turns
  (id, workspace_id, thread_id, principal_kind, user_id, runtime, kind, surface, read_only, slack_user_id, slack_private, input, model, effort,
   page_context, answers, status, client_token, max_usd_micros)
SELECT ?, ?, ?, ?, ?, runtime, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ? FROM foundry_agent_threads WHERE id=?`,
			t.ID, t.WorkspaceID, t.ThreadID, principal.Kind.String(), principal.ID, string(t.Kind), t.Surface.String(), t.ReadOnly, slackUser, slackPrivate,
			t.Input, nullString(t.Model), nullString(t.Effort.String()), nullJSON(t.PageContext), nullJSON(answers), string(status), t.ClientToken, maxMicros,
			t.ThreadID)
		if isDuplicateKey(err) {
			if sent, sentErr := tx.sentFoundryAgentTurn(ctx, t); sentErr != nil || sent {
				return cmp.Or(sentErr, ErrConflict)
			}
			if live, liveErr := tx.liveFoundryAgentTurn(ctx, t.ThreadID); liveErr == nil && live {
				return model.FoundryAgentRefusal{Reason: model.FoundryAgentThreadBusy, Detail: "Founder is still answering in this thread"}
			}
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if hold && busy == nil {
			if _, err := tx.wakeFoundryAgentThread(ctx, t.ThreadID); err != nil {
				return err
			}
		}
		if first != nil {
			if err := tx.appendFoundryAgentEvents(ctx, t.ID, []json.RawMessage{first}); err != nil {
				return err
			}
		}
		_, err = tx.db.ExecContext(ctx, `UPDATE foundry_agent_threads SET updated_at=NOW(6) WHERE id=?`, t.ThreadID)
		return err
	})
}

// openFoundryAgentQuestions refuses answers to askedID unless it is the
// locked thread's newest turn, done, and asked its person: the questions it
// asked close once anything follows it (its answers among them).
func (s *mysqlDB) openFoundryAgentQuestions(ctx context.Context, threadID, askedID string) error {
	var newest, status string
	var asked bool
	// A message still held, or removed before it started, never went on
	// from the questions.
	err := s.db.QueryRowContext(ctx, `SELECT id, status, asked IS NOT NULL FROM foundry_agent_turns
WHERE thread_id=? AND status<>'held' AND NOT (status='cancelled' AND started_at IS NULL)
ORDER BY created_at DESC, id DESC LIMIT 1`, threadID).Scan(&newest, &status, &asked)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if newest != askedID || status != string(model.FoundryAgentTurnDone) || !asked {
		return model.FoundryAgentRefusal{Reason: model.FoundryAgentQuestionsClosed,
			Detail: "these questions are no longer open: they were answered, or the conversation went on since"}
	}
	return nil
}

// AskFoundryAgentQuestions records what turnID asked its person, once, with
// event, while workerID holds its lease (ErrNotFound otherwise). Asking the
// same again records nothing more (a replayed attempt); asking anything else
// once it asked is ErrConflict. An automation's turn asks no one.
func (s *mysqlDB) AskFoundryAgentQuestions(ctx context.Context, turnID, workerID string, asked *model.FoundryAgentAsked, event json.RawMessage) error {
	if err := asked.Validate(); err != nil {
		return fmt.Errorf("foundry agent turn %s: %w", turnID, err)
	}
	encoded, err := json.Marshal(asked)
	if err != nil {
		return fmt.Errorf("encode foundry agent turn %s's questions: %w", turnID, err)
	}
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if err := tx.ownFoundryAgentTurn(ctx, turnID, workerID); err != nil {
			return err
		}
		var kind string
		var before sql.NullString
		if err := tx.db.QueryRowContext(ctx, `SELECT kind, asked FROM foundry_agent_turns WHERE id=?`, turnID).Scan(&kind, &before); err != nil {
			return err
		}
		switch {
		case kind == string(model.FoundryAgentTurnAutomation):
			return fmt.Errorf("foundry agent turn %s is an automation's, which asks no one", turnID)
		case before.Valid:
			var was model.FoundryAgentAsked
			if err := json.Unmarshal([]byte(before.String), &was); err != nil {
				return err
			}
			if again, _ := json.Marshal(&was); string(again) == string(encoded) {
				return nil
			}
			return ErrConflict
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_turns SET asked=CAST(? AS JSON) WHERE id=?`, string(encoded), turnID); err != nil {
			return err
		}
		return tx.appendFoundryAgentEvents(ctx, turnID, []json.RawMessage{event})
	})
}

// lockFoundryAgentThread locks the principal's live thread: ErrNotFound when
// it is another's, deleted or absent.
func (s *mysqlDB) lockFoundryAgentThread(ctx context.Context, workspaceID string, principal access.Principal, threadID string) error {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM foundry_agent_threads
WHERE id=? AND workspace_id=? AND user_id=? AND principal_kind=? AND deleted_at IS NULL FOR UPDATE`,
		threadID, workspaceID, principal.ID, principal.Kind.String()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// sentFoundryAgentTurn reports whether t's principal has a turn with t's
// client token.
func (s *mysqlDB) sentFoundryAgentTurn(ctx context.Context, t *model.FoundryAgentTurn) (bool, error) {
	if t.ClientToken == nil {
		return false, nil
	}
	p := t.Principal.Access()
	var sent int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_agent_turns WHERE workspace_id=? AND user_id=? AND principal_kind=? AND client_token=?`,
		t.WorkspaceID, p.ID, p.Kind.String(), *t.ClientToken).Scan(&sent)
	return sent > 0, err
}

// busyFoundryAgentThread refuses a locked thread with a live turn or a click
// running, ending first the clicks that ran too long to still be running.
//
// Its reads are plain, so the transaction must read nothing plainly before
// it holds the thread's lock: a plain read fixes the transaction's snapshot,
// and one fixed before the lock misses the send or click that held it. Every
// write that makes a thread busy holds that lock.
func (s *mysqlDB) busyFoundryAgentThread(ctx context.Context, threadID string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_agent_actions
SET status='unknown', error='the action stopped without saying how it ended; check its result before running it again'
WHERE thread_id=? AND status='executing' AND decided_at < NOW(6) - INTERVAL ? MICROSECOND`,
		threadID, model.FoundryAgentExecutingFor.Microseconds()); err != nil {
		return err
	}
	var running int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_agent_actions WHERE thread_id=? AND status='executing'`,
		threadID).Scan(&running); err != nil {
		return err
	}
	if running > 0 {
		return model.FoundryAgentRefusal{Reason: model.FoundryAgentThreadBusy, Detail: "an action of this thread is running"}
	}
	live, err := s.liveFoundryAgentTurn(ctx, threadID)
	if err != nil {
		return err
	}
	if live {
		return model.FoundryAgentRefusal{Reason: model.FoundryAgentThreadBusy, Detail: "Founder is still answering in this thread"}
	}
	return nil
}

func (s *mysqlDB) liveFoundryAgentTurn(ctx context.Context, threadID string) (bool, error) {
	var live int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_agent_turns WHERE live_thread=?`, threadID).Scan(&live)
	return live > 0, err
}

// wakeFoundryAgentThread queues the locked thread's oldest held turn once the
// thread is free: no live turn and no action running; whether it queued one.
// The turn takes its place in the thread then (created_at), after whatever
// ran while it waited, an action's result among them; sent_at keeps when it
// was sent. The caller holds the thread's lock and read nothing plainly
// before it (busyFoundryAgentThread).
func (s *mysqlDB) wakeFoundryAgentThread(ctx context.Context, threadID string) (bool, error) {
	err := s.busyFoundryAgentThread(ctx, threadID)
	var busy model.FoundryAgentRefusal
	switch {
	case errors.As(err, &busy):
		return false, nil
	case err != nil:
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE foundry_agent_turns SET status='queued', next_attempt_at=NOW(6), created_at=NOW(6)
WHERE thread_id=? AND status='held' ORDER BY created_at, id LIMIT 1`, threadID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// WakeHeldFoundryAgentThreads wakes each thread whose held turns wait since
// before with no live turn (wakeFoundryAgentThread): a send, an end or a
// click's finish wakes a thread, and a click whose run stopped without
// finishing (a restart mid-run) leaves it executing, ended unknown only by
// the next write to the thread. Its caller sweeps every
// model.FoundryAgentExecutingFor or so; a thread whose click still runs
// stays held. The runtimes name the claim index's leading column, so the
// read stays on it.
func (s *mysqlDB) WakeHeldFoundryAgentThreads(ctx context.Context, before time.Time) (int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT h.thread_id FROM foundry_agent_turns h
WHERE h.runtime IN (?, ?, ?) AND h.status='held' AND h.created_at < ?
  AND NOT EXISTS (SELECT 1 FROM foundry_agent_turns l WHERE l.live_thread = h.thread_id)`,
		string(model.FoundryAgentRuntimeAPI), string(model.FoundryAgentRuntimeClaudeCode), string(model.FoundryAgentRuntimeCodex), before.UTC())
	if err != nil {
		return 0, err
	}
	var threads []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		threads = append(threads, id)
	}
	if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
		return 0, err
	}
	var woken int64
	for _, threadID := range threads {
		err := s.WithTx(ctx, func(txDB Store) error {
			tx := txDB.(*mysqlDB)
			if err := tx.lockFoundryAgentThreadByID(ctx, threadID); err != nil {
				return err
			}
			queued, err := tx.wakeFoundryAgentThread(ctx, threadID)
			if queued {
				woken++
			}
			return err
		})
		if err != nil {
			return woken, err
		}
	}
	return woken, nil
}

// endedFoundryAgentThread records that a turn of the locked thread ended:
// its last activity, and its oldest held turn queued once it is free.
func (s *mysqlDB) endedFoundryAgentThread(ctx context.Context, threadID string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_agent_threads SET updated_at=NOW(6) WHERE id=?`, threadID); err != nil {
		return err
	}
	_, err := s.wakeFoundryAgentThread(ctx, threadID)
	return err
}

// foundryAgentTurnThread is the thread of turnID, read before the
// transaction that then locks it (lockFoundryAgentThreadByID), as sends
// lock it: the thread first, then its turns. A turn never changes thread,
// and a read inside would fix the transaction's snapshot before the lock
// (busyFoundryAgentThread). ErrNotFound when the turn isn't principal's of
// workspaceID, or, for a nil principal, doesn't exist.
func (s *mysqlDB) foundryAgentTurnThread(ctx context.Context, turnID string, principal *access.Principal, workspaceID string) (string, error) {
	query, args := `SELECT thread_id FROM foundry_agent_turns WHERE id=?`, []any{turnID}
	if principal != nil {
		query += ` AND workspace_id=? AND user_id=? AND principal_kind=?`
		args = append(args, workspaceID, principal.ID, principal.Kind.String())
	}
	var threadID string
	err := s.db.QueryRowContext(ctx, query, args...).Scan(&threadID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return threadID, err
}

// lockFoundryAgentThreadByID locks a thread, deleted or not.
func (s *mysqlDB) lockFoundryAgentThreadByID(ctx context.Context, threadID string) error {
	var id string
	return s.db.QueryRowContext(ctx, `SELECT id FROM foundry_agent_threads WHERE id=? FOR UPDATE`, threadID).Scan(&id)
}

func (s *mysqlDB) GetFoundryAgentThread(ctx context.Context, workspaceID, id string) (*model.FoundryAgentThread, error) {
	return scanFoundryAgentThreadReads(s.db.QueryRowContext(ctx, "SELECT "+foundryAgentThreadColumns+foundryAgentThreadReads+`
FROM foundry_agent_threads WHERE id=? AND workspace_id=? AND deleted_at IS NULL`, id, workspaceID))
}

// FoundryAgentThreadToTitle returns the workspace's live chat whose first
// turn is turnID, for its title (TitleFoundryAgentThread); ErrNotFound for a
// turn that isn't one's first.
func (s *mysqlDB) FoundryAgentThreadToTitle(ctx context.Context, workspaceID, turnID string) (*model.FoundryAgentThread, error) {
	return scanFoundryAgentThread(s.db.QueryRowContext(ctx, "SELECT "+foundryAgentThreadColumns+`
FROM foundry_agent_threads
WHERE id=(SELECT t.thread_id FROM foundry_agent_turns t WHERE t.id=?) AND workspace_id=? AND kind='chat' AND deleted_at IS NULL
  AND ?=(SELECT u.id FROM foundry_agent_turns u WHERE u.thread_id=foundry_agent_threads.id ORDER BY u.created_at, u.id LIMIT 1)`,
		turnID, workspaceID, turnID))
}

// TitleFoundryAgentThread gives the workspace's live thread the title to
// while its title is still from, and reports whether it did: a title that
// changed since (a purge's, another title's) stays. It isn't activity:
// updated_at stays.
func (s *mysqlDB) TitleFoundryAgentThread(ctx context.Context, workspaceID, id, from, to string) (bool, error) {
	if strings.TrimSpace(to) == "" || len(to) > 200 {
		return false, fmt.Errorf("foundry agent thread %s: a title has 1 to 200 bytes", id)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE foundry_agent_threads SET title=?
WHERE id=? AND workspace_id=? AND title=? AND deleted_at IS NULL`, to, id, workspaceID, from)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ListFoundryAgentThreads returns the principal's live chats of the workspace,
// a page of limit at a time: the pinned ones first, last pinned first, then
// the rest, most recently active first; never the threads their automations'
// runs run in. A page token names the order's segment (foundryThreadPage)
// and the thread it ends on, so paging is consistent across both. With
// keep, only the threads a restricted member made (granted_targets set, in
// SQL) that keep keeps: rows are read limit+1 at a time until a page is
// full, at most foundryAgentThreadScans reads (the pinned segment's last
// one too), after which the page ends early with a token past the rows read.
func (s *mysqlDB) ListFoundryAgentThreads(ctx context.Context, workspaceID string, principal model.FoundryAgentPrincipal,
	keep func(*model.FoundryAgentThread) bool, pageToken string, limit int) ([]*model.FoundryAgentThread, string, error) {
	p, err := foundryAgentPrincipalColumns(principal)
	if err != nil {
		return nil, "", err
	}
	at, err := decodeFoundryThreadPage(pageToken)
	if err != nil {
		return nil, "", err
	}
	var out []*model.FoundryAgentThread
	for range foundryAgentThreadScans {
		conds := []string{"workspace_id=?", "user_id=?", "principal_kind=?", "kind='chat'", "deleted_at IS NULL"}
		args := []any{workspaceID, p.ID, p.Kind.String()}
		if keep != nil {
			conds = append(conds, "granted_targets IS NOT NULL")
		}
		// The pinned are few: their segment is sorted by pin. The rest
		// read in the list index's order.
		column := "updated_at"
		if at.Pinned {
			column = "pinned_at"
			conds = append(conds, "pinned_at IS NOT NULL")
		} else {
			conds = append(conds, "pinned_at IS NULL")
		}
		if at.After != nil {
			conds = append(conds, "("+column+" < ? OR ("+column+" = ? AND id < ?))")
			args = append(args, at.After.CreatedAt, at.After.CreatedAt, at.After.ID)
		}
		rows, err := s.db.QueryContext(ctx, "SELECT "+foundryAgentThreadColumns+foundryAgentThreadReads+" FROM foundry_agent_threads"+
			whereClause(conds)+fmt.Sprintf(" ORDER BY %s DESC, id DESC LIMIT %d", column, limit+1), args...)
		if err != nil {
			return nil, "", err
		}
		read, err := scanAll(rows, scanFoundryAgentThreadReads)
		if err != nil {
			return nil, "", err
		}
		for _, t := range read {
			if keep == nil || keep(t) {
				out = append(out, t)
			}
			if len(out) > limit {
				next, err := foundryThreadPageAfter(out[limit-1]).encode()
				return out[:limit], next, err
			}
			at = foundryThreadPageAfter(t)
		}
		if len(read) <= limit {
			if !at.Pinned {
				return out, "", nil
			}
			// Every pinned thread read: the rest, from the most recent.
			at = foundryThreadPage{}
		}
	}
	next, err := at.encode()
	return out, next, err
}

// foundryThreadPage is where a page of ListFoundryAgentThreads starts: in
// the pinned segment (by pinned_at) or the rest (by updated_at), after the
// thread After names, or at the segment's start when After is nil. The
// zero value is the rest's start; no token is the pinned segment's start.
type foundryThreadPage struct {
	Pinned bool          `json:"pinned"`
	After  *timeIDCursor `json:"after,omitempty"`
}

// foundryThreadPageAfter is the place right after t in its segment.
func foundryThreadPageAfter(t *model.FoundryAgentThread) foundryThreadPage {
	if t.PinnedAt != nil {
		return foundryThreadPage{Pinned: true, After: &timeIDCursor{CreatedAt: t.PinnedAt.UTC(), ID: t.ID}}
	}
	return foundryThreadPage{After: &timeIDCursor{CreatedAt: t.UpdatedAt.UTC(), ID: t.ID}}
}

func (p foundryThreadPage) encode() (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("encode page token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// decodeFoundryThreadPage reads a token encode made, "" being the pinned
// segment's start; any other is ErrInvalidPageToken.
func decodeFoundryThreadPage(token string) (foundryThreadPage, error) {
	if token == "" {
		return foundryThreadPage{Pinned: true}, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return foundryThreadPage{}, fmt.Errorf("%w: %v", ErrInvalidPageToken, err)
	}
	var p foundryThreadPage
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return foundryThreadPage{}, fmt.Errorf("%w: %v", ErrInvalidPageToken, err)
	}
	if p.After != nil && (p.After.CreatedAt.IsZero() || strings.TrimSpace(p.After.ID) == "") {
		return foundryThreadPage{}, fmt.Errorf("%w: missing cursor fields", ErrInvalidPageToken)
	}
	return p, nil
}

// MarkFoundryAgentThreadSlackSearched records that a turn of the thread
// searched Slack as its person, for good (model.FoundryAgentThread
// .SlackSearched); marking it again changes nothing. A thread the workspace
// hasn't is ErrNotFound.
func (s *mysqlDB) MarkFoundryAgentThreadSlackSearched(ctx context.Context, workspaceID, id string) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_agent_threads SET slack_searched=TRUE WHERE id=? AND workspace_id=?`, id, workspaceID)
}

// RecordFoundryAgentThreadGrants records what a turn of the thread runs
// under: nil, the workspace's whole view, makes it a thread no restricted
// member reads, for good; granted adds its targets and items to those a
// restricted member's thread holds, and leaves a whole view's thread as it
// is. A thread the workspace hasn't is ErrNotFound.
func (s *mysqlDB) RecordFoundryAgentThreadGrants(ctx context.Context, workspaceID, id string, granted *model.FoundryAgentThreadGrants) error {
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		thread, err := scanFoundryAgentThread(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentThreadColumns+`
FROM foundry_agent_threads WHERE id=? AND workspace_id=? FOR UPDATE`, id, workspaceID))
		switch {
		case err != nil:
			return err
		case thread.Granted == nil:
			return nil
		case granted == nil:
			if _, err = tx.db.ExecContext(ctx, `DELETE FROM foundry_agent_thread_source_items WHERE thread_id=?`, id); err != nil {
				return err
			}
			_, err = tx.db.ExecContext(ctx, `UPDATE foundry_agent_threads SET granted_targets=NULL WHERE id=?`, id)
			return err
		}
		if err := tx.addSourceItems(ctx, "foundry_agent_thread_source_items", "thread_id", id, granted.Items); err != nil {
			return err
		}
		merged := slices.Clone(thread.Granted.Targets)
		for _, t := range granted.Targets {
			if !slices.Contains(merged, t) {
				merged = append(merged, t)
			}
		}
		if len(merged) == len(thread.Granted.Targets) {
			return nil
		}
		value, err := grantedTargetsJSON(&model.FoundryAgentThreadGrants{Targets: merged})
		if err != nil {
			return err
		}
		_, err = tx.db.ExecContext(ctx, `UPDATE foundry_agent_threads SET granted_targets=? WHERE id=?`, value, id)
		return err
	})
}

// grantedTarget is a grant target as a thread's granted_targets keeps it:
// the store's kind and the ids it names (access.ParseTarget).
type grantedTarget struct {
	Kind        string `json:"kind"`
	ConnectorID string `json:"connector_id,omitempty"`
	Table       string `json:"table,omitempty"`
	SetID       string `json:"set_id,omitempty"`
}

// grantedTargetsJSON is granted as its column keeps it: NULL for nil, and
// an array, empty included, else.
func grantedTargetsJSON(granted *model.FoundryAgentThreadGrants) (any, error) {
	if granted == nil {
		return nil, nil
	}
	out := make([]grantedTarget, len(granted.Targets))
	for i, t := range granted.Targets {
		out[i] = grantedTarget{Kind: t.Kind().String(), ConnectorID: t.ConnectorID(), Table: t.Table(), SetID: t.DocumentSetID()}
	}
	b, err := json.Marshal(out)
	return string(b), err
}

// parseGrantedTargets reads a granted_targets value that isn't NULL.
func parseGrantedTargets(raw string) (*model.FoundryAgentThreadGrants, error) {
	var in []grantedTarget
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return nil, fmt.Errorf("foundry agent thread granted_targets: %w", err)
	}
	out := &model.FoundryAgentThreadGrants{Targets: make([]access.Target, len(in))}
	for i, t := range in {
		target, err := access.ParseTarget(t.Kind, t.ConnectorID, t.Table, t.SetID)
		if err != nil {
			return nil, err
		}
		out.Targets[i] = target
	}
	return out, nil
}

// DeleteFoundryAgentThread deletes the principal's thread and cancels its
// live and held turns, charging what the live one reserved; ErrNotFound when
// it isn't theirs.
// A thread started from Slack has its Slack-born text purged with it, and
// its Slack mapping deleted (purgeFoundrySlackThreadsOf), so the Slack
// sweep never looks for deleted threads. One that read its person's Gmail
// has its text erased at once too (purgeFoundryAgentThreadText).
func (s *mysqlDB) DeleteFoundryAgentThread(ctx context.Context, workspaceID string, principal model.FoundryAgentPrincipal, id string) error {
	p, err := foundryAgentPrincipalColumns(principal)
	if err != nil {
		return err
	}
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if err := tx.lockFoundryAgentThread(ctx, workspaceID, p, id); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_turns SET status='cancelled', `+endedFoundryAgentTurn+`
WHERE thread_id=? AND status IN ('held', 'queued', 'running')`, id); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_threads SET deleted_at=NOW(6) WHERE id=?`, id); err != nil {
			return err
		}
		var readMail bool
		if err := tx.db.QueryRowContext(ctx, `SELECT gmail_account_id IS NOT NULL FROM foundry_agent_threads WHERE id=?`, id).Scan(&readMail); err != nil {
			return err
		}
		if readMail {
			if err := tx.purgeFoundryAgentThreadText(ctx, id); err != nil {
				return err
			}
		}
		return tx.purgeFoundrySlackThreadsOf(ctx, id)
	})
}

// purgeFoundryAgentThreadText erases what the thread id says, whose lock the
// caller holds, and hides it: its live and held turns are cancelled
// (charging what the live one reserved); its messages, events and actions
// are deleted; its turns are kept for the spend sums that read them, with
// their text blanked; its title is blanked; and the mark that it read
// Gmail goes, so SweepFoundryGmail never takes an erased thread again.
func (s *mysqlDB) purgeFoundryAgentThreadText(ctx context.Context, id string) error {
	for _, stmt := range []string{
		`UPDATE foundry_agent_turns SET status='cancelled', ` + endedFoundryAgentTurn + `
WHERE thread_id=? AND status IN ('held', 'queued', 'running')`,
		`DELETE e FROM foundry_agent_events e JOIN foundry_agent_turns t ON t.id=e.turn_id WHERE t.thread_id=?`,
		`DELETE FROM foundry_agent_messages WHERE thread_id=?`,
		`DELETE FROM foundry_agent_actions WHERE thread_id=?`,
		// An answers turn's input is the asking turn's id, an action
		// result's the action's: only a message's is text.
		`UPDATE foundry_agent_turns SET input=IF(kind='message', '', input), answers=IF(answers IS NULL, NULL, JSON_ARRAY()), asked=NULL,
  page_context=NULL WHERE thread_id=?`,
		`UPDATE foundry_agent_threads SET title='', gmail_account_id=NULL, gmail_read_at=NULL, deleted_at=COALESCE(deleted_at, NOW(6)) WHERE id=?`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *mysqlDB) GetFoundryAgentTurn(ctx context.Context, workspaceID, id string) (*model.FoundryAgentTurn, error) {
	return scanFoundryAgentTurn(s.db.QueryRowContext(ctx, "SELECT "+foundryAgentTurnColumns+`
FROM foundry_agent_turns WHERE id=? AND workspace_id=?`, id, workspaceID))
}

// GetFoundryAgentTurnByClientToken returns the principal's turn sent with
// clientToken.
func (s *mysqlDB) GetFoundryAgentTurnByClientToken(ctx context.Context, workspaceID string, principal model.FoundryAgentPrincipal,
	clientToken string) (*model.FoundryAgentTurn, error) {
	p, err := foundryAgentPrincipalColumns(principal)
	if err != nil {
		return nil, err
	}
	return scanFoundryAgentTurn(s.db.QueryRowContext(ctx, "SELECT "+foundryAgentTurnColumns+`
FROM foundry_agent_turns WHERE workspace_id=? AND user_id=? AND principal_kind=? AND client_token=?`, workspaceID, p.ID, p.Kind.String(), clientToken))
}

// ListFoundryAgentTurns returns the thread's newest limit turns, oldest first.
func (s *mysqlDB) ListFoundryAgentTurns(ctx context.Context, threadID string, limit int) ([]*model.FoundryAgentTurn, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundryAgentTurnColumns+`
FROM foundry_agent_turns WHERE thread_id=? ORDER BY created_at DESC, id DESC LIMIT ?`, threadID, limit)
	if err != nil {
		return nil, err
	}
	out, err := scanAll(rows, scanFoundryAgentTurn)
	slices.Reverse(out)
	return out, err
}

// CancelFoundryAgentTurn ends the principal's held, queued or running turn as
// cancelled, charging what it reserved; its attempt loses its lease and
// records nothing. A live turn's end queues the thread's oldest held turn
// (endedFoundryAgentThread); a held turn's leaves the live one as it is.
// Cancelling a cancelled turn returns it; ErrConflict means it ended
// otherwise.
func (s *mysqlDB) CancelFoundryAgentTurn(ctx context.Context, workspaceID string, principal model.FoundryAgentPrincipal, id string) (
	*model.FoundryAgentTurn, error) {
	return s.changeFoundryAgentTurn(ctx, workspaceID, principal, id, func(tx *mysqlDB, t *model.FoundryAgentTurn) (bool, error) {
		switch {
		case t.Status == model.FoundryAgentTurnCancelled:
			return false, nil
		case !t.Status.Live() && t.Status != model.FoundryAgentTurnHeld:
			return false, ErrConflict
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_turns SET status='cancelled', `+endedFoundryAgentTurn+` WHERE id=?`, id); err != nil {
			return false, err
		}
		return true, tx.endedFoundryAgentThread(ctx, t.ThreadID)
	})
}

// EditFoundryAgentTurn gives the principal's held turn text in place of its
// message; a turn no longer held is refused (FoundryAgentTurnNotHeld). The
// caller checks text as a send's.
func (s *mysqlDB) EditFoundryAgentTurn(ctx context.Context, workspaceID string, principal model.FoundryAgentPrincipal, id, text string) (
	*model.FoundryAgentTurn, error) {
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("foundry agent turn %s: an edit has text", id)
	}
	return s.changeFoundryAgentTurn(ctx, workspaceID, principal, id, func(tx *mysqlDB, t *model.FoundryAgentTurn) (bool, error) {
		if t.Status != model.FoundryAgentTurnHeld {
			return false, model.FoundryAgentRefusal{Reason: model.FoundryAgentTurnNotHeld,
				Detail: fmt.Sprintf("the message is %s, no longer waiting: it can't be edited", t.Status)}
		}
		_, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_turns SET input=? WHERE id=?`, text, id)
		return true, err
	})
}

// changeFoundryAgentTurn runs change on the principal's turn, holding its
// thread's lock, then its own, and returns the turn as change left it:
// read again when change reports it changed it. ErrNotFound when the turn
// isn't the principal's.
func (s *mysqlDB) changeFoundryAgentTurn(ctx context.Context, workspaceID string, principal model.FoundryAgentPrincipal, id string,
	change func(tx *mysqlDB, t *model.FoundryAgentTurn) (bool, error)) (*model.FoundryAgentTurn, error) {
	p, err := foundryAgentPrincipalColumns(principal)
	if err != nil {
		return nil, err
	}
	threadID, err := s.foundryAgentTurnThread(ctx, id, &p, workspaceID)
	if err != nil {
		return nil, err
	}
	var out *model.FoundryAgentTurn
	err = s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if err := tx.lockFoundryAgentThreadByID(ctx, threadID); err != nil {
			return err
		}
		t, err := scanFoundryAgentTurn(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentTurnColumns+`
FROM foundry_agent_turns WHERE id=? FOR UPDATE`, id))
		if err != nil {
			return err
		}
		changed, err := change(tx, t)
		switch {
		case err != nil:
			return err
		case !changed:
			out = t
			return nil
		}
		out, err = scanFoundryAgentTurn(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentTurnColumns+` FROM foundry_agent_turns WHERE id=?`, id))
		return err
	})
	return out, err
}

// ClaimFoundryAgentTurn leases the oldest due turn of claim.Runtime to workerID, deciding it
// under its workspace's lock as ClaimFoundryQuestion decides a question: a
// month that can't fit it fails it; a workspace running claim.Limits.Running
// turns, or whose reservations leave too little, defers it; otherwise it
// runs, reserving its cap. A turn of a deleted thread is cancelled. Nil means
// none is due, or none of the first few could run. A reservation an attempt
// left unsettled (its lease ran out) is charged, and counted lost.
func (s *mysqlDB) ClaimFoundryAgentTurn(ctx context.Context, workerID string, claim model.FoundryAgentClaim) (*model.FoundryAgentTurn, error) {
	if workerID == "" || claim.Runtime == "" || claim.Lease <= 0 || claim.Defer <= 0 || claim.Limits.CapMicros <= 0 || claim.Limits.Running < 1 ||
		claim.Runtime == model.FoundryAgentRuntimeAPI && (claim.Automations.CapMicros <= 0 || claim.Automations.Running < 1) {
		return nil, fmt.Errorf("invalid foundry agent turn claim")
	}
	for range claimFoundryAgentTurnTries {
		var candidate, workspaceID, threadID string
		err := s.db.QueryRowContext(ctx, `SELECT id, workspace_id, thread_id FROM foundry_agent_turns WHERE runtime=? AND `+dueFoundryAgentTurn+`
ORDER BY next_attempt_at, id LIMIT 1`, string(claim.Runtime)).Scan(&candidate, &workspaceID, &threadID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("find a due foundry agent turn: %w", err)
		}
		var claimed *model.FoundryAgentTurn
		err = s.WithTx(ctx, func(txDB Store) error {
			tx := txDB.(*mysqlDB)
			claimed = nil
			gone := tx.workspaces.Lock(ctx, tx.db, workspaceID)
			if gone != nil && !errors.Is(gone, ErrNotFound) {
				return gone
			}
			// The thread's lock before the turn's, as a send takes them: an
			// end queues the thread's oldest held turn.
			if err := tx.lockFoundryAgentThreadByID(ctx, threadID); err != nil {
				return err
			}
			t, err := scanFoundryAgentTurn(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentTurnColumns+`
FROM foundry_agent_turns WHERE id=? AND `+dueFoundryAgentTurn+` FOR UPDATE`, candidate))
			switch {
			case errors.Is(err, ErrNotFound):
				return nil
			case err != nil:
				return err
			case gone != nil:
				return tx.endFoundryAgentTurn(ctx, t, model.FoundryAgentTurnFailed, "the workspace was deleted")
			}
			var deleted bool
			if err := tx.db.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL FROM foundry_agent_threads WHERE id=?`,
				t.ThreadID).Scan(&deleted); err != nil {
				return err
			}
			if deleted {
				return tx.endFoundryAgentTurn(ctx, t, model.FoundryAgentTurnCancelled, "the thread was deleted")
			}
			// A turn is reserved against its own pool: people's or automations'.
			l, pool := claim.Limits, "Founder"
			automation := t.AutomationRunID != nil
			if automation {
				l, pool = claim.Automations, "agents"
			}
			var running int
			var settled, reserved int64
			if err := tx.db.QueryRowContext(ctx, `SELECT
  COUNT(CASE WHEN status='running' AND lease_until >= NOW(6) THEN 1 END),
  COALESCE(SUM(CASE WHEN charged_at >= ? THEN usd_micros END), 0),
  COALESCE(SUM(CASE WHEN charged_at >= ? THEN reserved_micros END), 0)
FROM foundry_agent_turns WHERE workspace_id=? AND id<>? AND (status='running' OR charged_at >= ?) AND (automation_run_id IS NOT NULL) = ?`,
				l.Since.UTC(), l.Since.UTC(), t.WorkspaceID, t.ID, l.Since.UTC(), automation).Scan(&running, &settled, &reserved); err != nil {
				return err
			}
			if !automation {
				// People's pool also pays for automation suggestions.
				var suggestions int64
				if err := tx.db.QueryRowContext(ctx, `SELECT `+foundryAutomationSuggestionsSpent, t.WorkspaceID, l.Since.UTC()).Scan(&suggestions); err != nil {
					return err
				}
				settled += suggestions
			}
			own := t.Spend.USDMicros + t.ReservedMicros + t.MaxUSDMicros
			switch {
			case settled+own > l.CapMicros:
				return tx.endFoundryAgentTurn(ctx, t, model.FoundryAgentTurnFailed,
					fmt.Sprintf("the workspace has spent this month's $%.2f of %s", float64(l.CapMicros)/1e6, pool))
			case running >= l.Running || settled+reserved+own > l.CapMicros:
				_, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_turns
SET status='queued', lease_owner=NULL, lease_until=NULL, usd_micros=usd_micros+reserved_micros,
    lost_micros=lost_micros+reserved_micros, reserved_micros=0, next_attempt_at=NOW(6) + INTERVAL ? MICROSECOND
WHERE id=?`, claim.Defer.Microseconds(), t.ID)
				return err
			}
			if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_turns
SET status='running', attempts=attempts+1, lease_owner=?, lease_until=?, usd_micros=usd_micros+reserved_micros,
    lost_micros=lost_micros+reserved_micros, reserved_micros=max_usd_micros, charged_at=NOW(6), started_at=COALESCE(started_at, NOW(6))
WHERE id=?`, workerID, time.Now().UTC().Add(claim.Lease), t.ID); err != nil {
				return err
			}
			claimed, err = scanFoundryAgentTurn(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentTurnColumns+` FROM foundry_agent_turns WHERE id=?`, t.ID))
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("claim foundry agent turn: %w", err)
		}
		if claimed != nil {
			return claimed, nil
		}
	}
	return nil, nil
}

// endFoundryAgentTurn ends a live turn of the locked thread for good,
// charging any reservation, and queues the thread's oldest held turn.
func (s *mysqlDB) endFoundryAgentTurn(ctx context.Context, t *model.FoundryAgentTurn, status model.FoundryAgentTurnStatus, why string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE foundry_agent_turns SET status=?, error=?, `+endedFoundryAgentTurn+` WHERE id=?`,
		string(status), why, t.ID); err != nil {
		return err
	}
	return s.endedFoundryAgentThread(ctx, t.ThreadID)
}

// RenewFoundryAgentTurnLease extends the lease; ErrNotFound means workerID
// lost it, to another worker, a cancel or the thread's deletion.
func (s *mysqlDB) RenewFoundryAgentTurnLease(ctx context.Context, id, workerID string, lease time.Duration) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_agent_turns SET lease_until=?`+ownedFoundryAgentTurn,
		time.Now().UTC().Add(lease), id, workerID)
}

// AppendFoundryAgentEvents stores events after the turn's newest while
// workerID holds its lease; ErrNotFound means it lost it, and nothing was
// stored.
func (s *mysqlDB) AppendFoundryAgentEvents(ctx context.Context, id, workerID string, events []json.RawMessage) error {
	if len(events) == 0 {
		return nil
	}
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if err := tx.ownFoundryAgentTurn(ctx, id, workerID); err != nil {
			return err
		}
		return tx.appendFoundryAgentEvents(ctx, id, events)
	})
}

// FinishFoundryAgentText stores events, the text a model call of the turn
// ended with, after the turn's newest, and deletes the call's text_delta
// events, which they supersede: one transaction, while workerID holds the
// lease, so a reader sees the deltas or the text, never neither. A poller
// past some of the deltas reads on from the text. ErrNotFound means the
// lease was lost, and nothing changed.
func (s *mysqlDB) FinishFoundryAgentText(ctx context.Context, id, workerID string, step int, events []json.RawMessage) error {
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if err := tx.ownFoundryAgentTurn(ctx, id, workerID); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_agent_events
WHERE turn_id=? AND JSON_UNQUOTE(JSON_EXTRACT(event, '$.type'))='text_delta' AND JSON_EXTRACT(event, '$.step')=?`, id, step); err != nil {
			return err
		}
		if len(events) == 0 {
			return nil
		}
		return tx.appendFoundryAgentEvents(ctx, id, events)
	})
}

// ownFoundryAgentTurn locks the turn while workerID holds its lease. A
// transaction that also locks the turn's thread locks the thread first
// (lockFoundryAgentThreadByID), as sends, cancels, claims and ends do, or the
// two orders deadlock.
func (s *mysqlDB) ownFoundryAgentTurn(ctx context.Context, id, workerID string) error {
	var held string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM foundry_agent_turns`+ownedFoundryAgentTurn+` FOR UPDATE`, id, workerID).Scan(&held)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// appendFoundryAgentEvents stores events after the locked turn's newest.
func (s *mysqlDB) appendFoundryAgentEvents(ctx context.Context, id string, events []json.RawMessage) error {
	var last int
	if err := s.db.QueryRowContext(ctx, `SELECT last_seq FROM foundry_agent_turns WHERE id=? FOR UPDATE`, id).Scan(&last); err != nil {
		return err
	}
	args := make([]any, 0, 3*len(events))
	for i, e := range events {
		args = append(args, id, last+1+i, string(e))
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO foundry_agent_events (turn_id, seq, event) VALUES `+
		strings.TrimSuffix(strings.Repeat("(?, ?, ?), ", len(events)), ", "), args...); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE foundry_agent_turns SET last_seq=? WHERE id=?`, last+len(events), id)
	return err
}

// ListFoundryAgentEvents returns up to limit of the turn's events after
// afterSeq, in order.
func (s *mysqlDB) ListFoundryAgentEvents(ctx context.Context, turnID string, afterSeq, limit int) ([]model.FoundryAgentEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, event, created_at FROM foundry_agent_events
WHERE turn_id=? AND seq > ? ORDER BY seq LIMIT ?`, turnID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.FoundryAgentEvent
	for rows.Next() {
		var e model.FoundryAgentEvent
		var event string
		if err := rows.Scan(&e.Seq, &event, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.Event = json.RawMessage(event)
		out = append(out, e)
	}
	return out, rows.Err()
}

// AppendFoundryAgentMessages adds messages to the end of the turn's thread's
// transcript while workerID holds the turn's lease, numbering them; it keeps
// the thread's newest keep messages. ErrNotFound means the lease was lost.
func (s *mysqlDB) AppendFoundryAgentMessages(ctx context.Context, turnID, workerID string, messages []model.FoundryAgentMessage, keep int) error {
	if len(messages) == 0 {
		return nil
	}
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if err := tx.ownFoundryAgentTurn(ctx, turnID, workerID); err != nil {
			return err
		}
		var threadID string
		var last int
		if err := tx.db.QueryRowContext(ctx, `SELECT t.thread_id, COALESCE((SELECT MAX(seq) FROM foundry_agent_messages m WHERE m.thread_id = t.thread_id), 0)
FROM foundry_agent_turns t WHERE t.id=?`, turnID).Scan(&threadID, &last); err != nil {
			return err
		}
		args := make([]any, 0, 6*len(messages))
		for i, m := range messages {
			args = append(args, threadID, last+1+i, turnID, string(m.Role), string(m.Content), m.EstTokens)
		}
		if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_agent_messages (thread_id, seq, turn_id, role, content, est_tokens) VALUES `+
			strings.TrimSuffix(strings.Repeat("(?, ?, ?, ?, ?, ?), ", len(messages)), ", "), args...); err != nil {
			return err
		}
		_, err := tx.db.ExecContext(ctx, `DELETE FROM foundry_agent_messages WHERE thread_id=? AND seq <= ?`, threadID, last+len(messages)-keep)
		return err
	})
}

// ListFoundryAgentMessages returns the thread's transcript, oldest first.
func (s *mysqlDB) ListFoundryAgentMessages(ctx context.Context, threadID string) ([]model.FoundryAgentMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, turn_id, role, content, est_tokens FROM foundry_agent_messages
WHERE thread_id=? ORDER BY seq`, threadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.FoundryAgentMessage
	for rows.Next() {
		var m model.FoundryAgentMessage
		var role, content string
		if err := rows.Scan(&m.Seq, &m.TurnID, &role, &content, &m.EstTokens); err != nil {
			return nil, err
		}
		m.Role, m.Content = model.FoundryAgentRole(role), json.RawMessage(content)
		out = append(out, m)
	}
	return out, rows.Err()
}

// SettleFoundryAgentTurn ends workerID's attempt with o, releasing its
// reservation and adding what it spent; ErrNotFound means it lost the lease.
// A turn that ends for good (not a retry) is its thread's last activity, and
// queues the thread's oldest held turn once the thread is free, in the same
// transaction (endedFoundryAgentThread).
func (s *mysqlDB) SettleFoundryAgentTurn(ctx context.Context, id, workerID string, o model.FoundryAgentTurnOutcome) error {
	if err := o.Validate(); err != nil {
		return fmt.Errorf("settle foundry agent turn %s: %w", id, err)
	}
	if o.RetryAt != nil {
		given := 0
		if o.Uncounted {
			given = 1
		}
		return execOrNotFound(ctx, s.db, `UPDATE foundry_agent_turns
SET status='queued', lease_owner=NULL, lease_until=NULL, next_attempt_at=?, attempts=attempts-?, error=?, reserved_micros=0,
    usd_micros=usd_micros+?, input_tokens=input_tokens+?, output_tokens=output_tokens+?, steps=steps+?`+ownedFoundryAgentTurn,
			o.RetryAt.UTC(), given, nullString(o.Error), o.Spend.USDMicros, o.Spend.InputTokens, o.Spend.OutputTokens, o.Steps, id, workerID)
	}
	threadID, err := s.foundryAgentTurnThread(ctx, id, nil, "")
	if err != nil {
		return err
	}
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if err := tx.lockFoundryAgentThreadByID(ctx, threadID); err != nil {
			return err
		}
		if err := execOrNotFound(ctx, tx.db, `UPDATE foundry_agent_turns
SET status=?, error=?, lease_owner=NULL, lease_until=NULL, reserved_micros=0, finished_at=NOW(6),
    usd_micros=usd_micros+?, input_tokens=input_tokens+?, output_tokens=output_tokens+?, steps=steps+?`+ownedFoundryAgentTurn,
			string(o.Status), nullString(o.Error), o.Spend.USDMicros, o.Spend.InputTokens, o.Spend.OutputTokens, o.Steps, id, workerID); err != nil {
			return err
		}
		return tx.endedFoundryAgentThread(ctx, threadID)
	})
}

// SetFoundryAgentThreadSession keeps, as the turn's thread's, the session of
// its helper's CLI that the thread's next turn resumes, while workerID holds
// the turn's lease; empty forgets it. ErrNotFound means the lease was lost.
func (s *mysqlDB) SetFoundryAgentThreadSession(ctx context.Context, turnID, workerID, sessionID string) error {
	if len(sessionID) > 128 {
		return fmt.Errorf("foundry agent session id is longer than 128 bytes")
	}
	threadID, err := s.foundryAgentTurnThread(ctx, turnID, nil, "")
	if err != nil {
		return err
	}
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		// The thread's lock before the turn's, as every path takes them.
		if err := tx.lockFoundryAgentThreadByID(ctx, threadID); err != nil {
			return err
		}
		if err := tx.ownFoundryAgentTurn(ctx, turnID, workerID); err != nil {
			return err
		}
		_, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_threads SET runtime_session_id=? WHERE id=?`, nullString(sessionID), threadID)
		return err
	})
}

// EndUnclaimedFoundryAgentTurns fails runtime's turns that waited for a
// claim since before, with why: queued and due since then, or running under
// a lease that ran out then. Only a helper's runtime: Foundry's worker
// claims its own. A reservation is charged as any end charges it (a
// helper's turns reserve nothing), and each end queues its thread's oldest
// held turn, which then waits for a claim in turn. It returns how many it
// ended.
func (s *mysqlDB) EndUnclaimedFoundryAgentTurns(ctx context.Context, runtime model.FoundryAgentRuntime, before time.Time, why string) (int64, error) {
	if !runtime.Subscription() || why == "" {
		return 0, fmt.Errorf("end unclaimed foundry agent turns: a helper's runtime, and why")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, thread_id FROM foundry_agent_turns WHERE runtime=? AND `+unclaimedFoundryAgentTurn,
		string(runtime), before.UTC(), before.UTC())
	if err != nil {
		return 0, err
	}
	type unclaimed struct{ id, threadID string }
	var turns []unclaimed
	for rows.Next() {
		var u unclaimed
		if err := rows.Scan(&u.id, &u.threadID); err != nil {
			rows.Close()
			return 0, err
		}
		turns = append(turns, u)
	}
	if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
		return 0, err
	}
	var ended int64
	for _, u := range turns {
		err := s.WithTx(ctx, func(txDB Store) error {
			tx := txDB.(*mysqlDB)
			if err := tx.lockFoundryAgentThreadByID(ctx, u.threadID); err != nil {
				return err
			}
			// Claimed since it was read: it stays.
			res, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_turns SET status='failed', error=?, `+endedFoundryAgentTurn+`
WHERE id=? AND `+unclaimedFoundryAgentTurn, why, u.id, before.UTC(), before.UTC())
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n == 0 {
				return err
			}
			ended++
			return tx.endedFoundryAgentThread(ctx, u.threadID)
		})
		if err != nil {
			return ended, err
		}
	}
	return ended, nil
}

// RecordFoundryAgentAction stores a, prepared by the turn workerID holds, and
// the event card makes of it, together. The same payload prepared again in
// the turn (a replayed attempt) returns the action already stored, and no
// event. A thread waits on at most maxPending live cards
// (FoundryAgentTooManyCards). An automation's turn records an action its
// owner approved for the step as executing, decided by them (DecidedBy):
// it runs at once, waiting on no one, and FinishFoundryAgentAction ends it.
// a's principal is its turn's, and its approval the one that principal
// takes (ValidateApproval): a bot's action is a proposal, prepared with no
// confirmation, which only an owner or admin runs
// (ClaimFoundryAgentProposal). ErrNotFound means the lease was lost.
func (s *mysqlDB) RecordFoundryAgentAction(ctx context.Context, workerID string, a *model.FoundryAgentAction, maxPending int,
	card func(*model.FoundryAgentAction) (json.RawMessage, error)) (*model.FoundryAgentAction, error) {
	approved := a.Status == model.FoundryAgentActionExecuting
	if err := a.ValidateApproval(); err != nil {
		return nil, err
	}
	_, bot := a.Principal.(model.AgentBot)
	if a.ID == "" || a.TurnID == "" || !approved && a.Status != model.FoundryAgentActionPrepared || len(a.PayloadHash) != 64 ||
		approved && (a.DecidedBy == nil || bot) {
		return nil, fmt.Errorf("foundry agent action is incomplete, or a bot's approved by no one")
	}
	p := a.Principal.Access()
	var confirmationID, keyID any
	var sealed []byte
	if c, ok := a.Approval.(model.PersonApproval); ok {
		confirmationID, sealed, keyID = c.ConfirmationID, c.TokenSealed, c.KeyID
	}
	var out *model.FoundryAgentAction
	err := s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if err := tx.ownFoundryAgentTurn(ctx, a.TurnID, workerID); err != nil {
			return err
		}
		var kind, owner string
		if err := tx.db.QueryRowContext(ctx, `SELECT principal_kind, user_id FROM foundry_agent_turns WHERE id=?`, a.TurnID).Scan(&kind, &owner); err != nil {
			return err
		}
		if kind != p.Kind.String() || owner != p.ID {
			return fmt.Errorf("foundry agent action %s is not its turn's principal's", a.ID)
		}
		existing, err := scanFoundryAgentAction(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentActionColumns+`
FROM foundry_agent_actions WHERE turn_id=? AND payload_hash=?`, a.TurnID, a.PayloadHash))
		switch {
		case err == nil:
			out = existing
			return nil
		case !errors.Is(err, ErrNotFound):
			return err
		}
		var pending int
		if err := tx.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_agent_actions
WHERE thread_id=? AND status='prepared' AND expires_at > NOW(6)`, a.ThreadID).Scan(&pending); err != nil {
			return err
		}
		if pending >= maxPending && !approved {
			return model.FoundryAgentRefusal{Reason: model.FoundryAgentTooManyCards,
				Detail: fmt.Sprintf("%d actions already wait for the person; let them run or dismiss those first", pending)}
		}
		if _, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_agent_actions
  (id, turn_id, thread_id, workspace_id, principal_kind, user_id, operation, target, payload, payload_hash, display, target_named_by_user,
   confirmation_id, confirmation_token_sealed, confirmation_key_id, status, expires_at, decided_by, decided_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, IF(?, NOW(6), NULL))`,
			a.ID, a.TurnID, a.ThreadID, a.WorkspaceID, p.Kind.String(), p.ID, a.Operation, a.Target, string(a.Payload), a.PayloadHash, string(a.Display),
			a.TargetNamedByUser, confirmationID, sealed, keyID, string(a.Status), a.ExpiresAt.UTC(), a.DecidedBy, approved); err != nil {
			return err
		}
		if out, err = scanFoundryAgentAction(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentActionColumns+`
FROM foundry_agent_actions WHERE id=?`, a.ID)); err != nil {
			return err
		}
		event, err := card(out)
		if err != nil {
			return err
		}
		return tx.appendFoundryAgentEvents(ctx, a.TurnID, []json.RawMessage{event})
	})
	return out, err
}

func (s *mysqlDB) GetFoundryAgentAction(ctx context.Context, workspaceID, id string) (*model.FoundryAgentAction, error) {
	return scanFoundryAgentAction(s.db.QueryRowContext(ctx, "SELECT "+foundryAgentActionColumns+`
FROM foundry_agent_actions WHERE id=? AND workspace_id=?`, id, workspaceID))
}

// GetFoundryAgentActionByPayload returns the action a turn prepared for the
// payload payloadHash names: a turn prepares each payload once.
func (s *mysqlDB) GetFoundryAgentActionByPayload(ctx context.Context, turnID, payloadHash string) (*model.FoundryAgentAction, error) {
	return scanFoundryAgentAction(s.db.QueryRowContext(ctx, "SELECT "+foundryAgentActionColumns+`
FROM foundry_agent_actions WHERE turn_id=? AND payload_hash=?`, turnID, payloadHash))
}

// ListFoundryAgentActions returns the thread's actions, oldest first.
func (s *mysqlDB) ListFoundryAgentActions(ctx context.Context, threadID string) ([]*model.FoundryAgentAction, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundryAgentActionColumns+`
FROM foundry_agent_actions WHERE thread_id=? ORDER BY created_at, id`, threadID)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanFoundryAgentAction)
}

// foundryAgentActionThread is the thread and principal of an action of the
// workspace: a person's own (principal names them), or any bot's (principal
// names the kind alone: a proposal is the workspace's to decide). It is read
// outside the transaction that then locks it: an action never changes
// thread or principal, and a read inside would fix the transaction's
// snapshot before the thread's lock (busyFoundryAgentThread).
func (s *mysqlDB) foundryAgentActionThread(ctx context.Context, workspaceID string, principal access.Principal, id string) (
	string, access.Principal, error) {
	var threadID, owner string
	err := s.db.QueryRowContext(ctx, `SELECT thread_id, user_id FROM foundry_agent_actions
WHERE id=? AND workspace_id=? AND principal_kind=? AND (principal_kind='service_credential' OR user_id=?)`,
		id, workspaceID, principal.Kind.String(), principal.ID).Scan(&threadID, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", principal, ErrNotFound
	}
	return threadID, access.Principal{Kind: principal.Kind, ID: owner}, err
}

// lockFoundryAgentAction locks the principal's live thread, then their
// action of it: ErrNotFound when either isn't theirs. It reads nothing
// before the thread's lock.
func (s *mysqlDB) lockFoundryAgentAction(ctx context.Context, workspaceID string, principal access.Principal, threadID, id string) (
	*model.FoundryAgentAction, error) {
	if err := s.lockFoundryAgentThread(ctx, workspaceID, principal, threadID); err != nil {
		return nil, err
	}
	return scanFoundryAgentAction(s.db.QueryRowContext(ctx, "SELECT "+foundryAgentActionColumns+`
FROM foundry_agent_actions WHERE id=? AND thread_id=? AND user_id=? AND principal_kind=? FOR UPDATE`,
		id, threadID, principal.ID, principal.Kind.String()))
}

// ClaimFoundryAgentAction starts the user's click on their own action: from
// prepared to executing, once, for the payload they saw (payloadHash), while
// its confirmation lives and its thread is idle. Refusals are a
// model.FoundryAgentRefusal; an action that expired is marked so.
// ErrNotFound means the action isn't theirs: a bot's proposal never is
// (ClaimFoundryAgentProposal runs it).
func (s *mysqlDB) ClaimFoundryAgentAction(ctx context.Context, workspaceID, userID, id, payloadHash string) (*model.FoundryAgentAction, error) {
	return s.claimFoundryAgentAction(ctx, workspaceID, model.AgentPerson{UserID: userID}.Access(), userID, id, payloadHash)
}

// ClaimFoundryAgentProposal starts an owner's or admin's run of a bot's
// proposal, as ClaimFoundryAgentAction starts a person's click: from
// prepared to executing, once, for the payload they reviewed (payloadHash),
// while it hasn't expired and its thread is idle, decided by approverID,
// whom the caller checked is an owner or admin. Two approvers racing run it
// once: the second is refused (FoundryAgentNotPrepared), and DecidedBy says
// who ran it. ErrNotFound means the workspace has no such proposal: a
// person's action is no proposal.
func (s *mysqlDB) ClaimFoundryAgentProposal(ctx context.Context, workspaceID, id, payloadHash, approverID string) (*model.FoundryAgentAction, error) {
	if approverID == "" {
		return nil, fmt.Errorf("a proposal is run by someone")
	}
	return s.claimFoundryAgentAction(ctx, workspaceID, model.AgentBot{}.Access(), approverID, id, payloadHash)
}

// claimFoundryAgentAction claims, for decider, the action
// foundryAgentActionThread finds for principal.
func (s *mysqlDB) claimFoundryAgentAction(ctx context.Context, workspaceID string, principal access.Principal, decider, id, payloadHash string) (
	*model.FoundryAgentAction, error) {
	threadID, principal, err := s.foundryAgentActionThread(ctx, workspaceID, principal, id)
	if err != nil {
		return nil, err
	}
	var out *model.FoundryAgentAction
	expired := false
	err = s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		out, expired = nil, false
		a, err := tx.lockFoundryAgentAction(ctx, workspaceID, principal, threadID, id)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		switch {
		case a.Status != model.FoundryAgentActionPrepared:
			return model.FoundryAgentRefusal{Reason: model.FoundryAgentNotPrepared, Detail: "the action is " + string(a.Shown(now))}
		case a.PayloadHash != payloadHash:
			return model.FoundryAgentRefusal{Reason: model.FoundryAgentChanged, Detail: "the action shown is not the one prepared; reload it"}
		case !now.Before(a.ExpiresAt):
			// The expiry commits; the caller is refused after it.
			expired = true
			_, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_actions SET status='expired', decided_at=NOW(6) WHERE id=?`, id)
			return err
		}
		if err := tx.busyFoundryAgentThread(ctx, a.ThreadID); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_actions SET status='executing', decided_by=?, decided_at=NOW(6) WHERE id=?`,
			decider, id); err != nil {
			return err
		}
		out, err = scanFoundryAgentAction(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentActionColumns+` FROM foundry_agent_actions WHERE id=?`, id))
		return err
	})
	if err == nil && expired {
		return nil, model.FoundryAgentRefusal{Reason: model.FoundryAgentExpired, Detail: "the action's confirmation expired; refresh it"}
	}
	return out, err
}

// FinishFoundryAgentAction ends a click that is executing with end and, when
// continuation is set, queues the action-result turn the agent goes on from
// with its first event, in the same transaction. A bot's proposal keeps only
// whether it ran: its result is {operation, status, decided_by}, and its
// error a fixed sentence (model.FoundryAgentProposalFailed, …Unknown), so
// its thread, which everyone in the Slack thread reads, never learns what
// only its approver may. The continuation takes the surface, read-only and
// principal of the action's turn, wherever the click came from, and
// continuation.Surface, .ReadOnly and .Principal are set to them once queued. continuation.MaxUSDMicros
// is an 'api' turn's cap: on a helper's thread it is stored as 0. The thread is idle (the
// claim checked, and sends are held while the click runs), so the turn is live alone;
// should one be live after all, the click still ends, with no continuation.
// A click that ends with no continuation frees the thread: its oldest held
// turn is queued (wakeFoundryAgentThread); one with a continuation leaves
// the held turns to wait for it. ErrNotFound means the action isn't
// executing.
func (s *mysqlDB) FinishFoundryAgentAction(ctx context.Context, id string, end model.FoundryAgentActionEnd, continuation *model.FoundryAgentTurn,
	firstEvent json.RawMessage) error {
	if err := end.Validate(); err != nil {
		return fmt.Errorf("finish foundry agent action %s: %w", id, err)
	}
	// The thread's lock first, as a send and a click take it, then the
	// action's: the other order deadlocks against them.
	var threadID string
	err := s.db.QueryRowContext(ctx, `SELECT thread_id FROM foundry_agent_actions WHERE id=?`, id).Scan(&threadID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if continuation != nil && (continuation.Kind != model.FoundryAgentTurnActionResult || continuation.Input != id ||
		continuation.ThreadID != threadID || continuation.MaxUSDMicros <= 0) {
		return fmt.Errorf("finish foundry agent action %s: the continuation is not its result's turn", id)
	}
	return s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		if err := tx.db.QueryRowContext(ctx, `SELECT id FROM foundry_agent_threads WHERE id=? FOR UPDATE`, threadID).Scan(&threadID); err != nil {
			return err
		}
		var botError any
		switch end.Status {
		case model.FoundryAgentActionFailed:
			botError = model.FoundryAgentProposalFailed
		case model.FoundryAgentActionUnknown:
			botError = model.FoundryAgentProposalUnknown
		}
		if err := execOrNotFound(ctx, tx.db, `UPDATE foundry_agent_actions
SET status=?,
    result=IF(principal_kind='user', CAST(? AS JSON), JSON_OBJECT('operation', operation, 'status', ?, 'decided_by', decided_by)),
    error=IF(principal_kind='user', ?, ?)
WHERE id=? AND status='executing'`,
			string(end.Status), nullJSON(end.Result), string(end.Status), nullString(end.Error), botError, id); err != nil {
			return err
		}
		if continuation == nil {
			_, err := tx.wakeFoundryAgentThread(ctx, threadID)
			return err
		}
		t := continuation
		// A helper's thread runs on its owner's subscription: its turns' cap is
		// 0, unless the thread leaves its helper with this turn. It goes on in
		// the model, and at the effort, its turn picked; one that leaves its
		// helper drops the helper's pick, which Foundry's worker doesn't offer.
		_, err := tx.db.ExecContext(ctx, `INSERT INTO foundry_agent_turns
  (id, workspace_id, thread_id, principal_kind, user_id, runtime, kind, surface, read_only, slack_user_id, slack_private, input, model, effort, status,
   max_usd_micros)
SELECT ?, ?, ?, src.principal_kind, src.user_id, IF(?, 'api', th.runtime), ?, src.surface, src.read_only, src.slack_user_id, src.slack_private, ?,
  IF(?, NULL, src.model), IF(?, NULL, src.effort), 'queued', IF(? OR th.runtime='api', ?, 0)
FROM foundry_agent_threads th
JOIN foundry_agent_actions a ON a.id=? AND a.thread_id=th.id
JOIN foundry_agent_turns src ON src.id=a.turn_id
WHERE th.id=?`,
			t.ID, t.WorkspaceID, t.ThreadID, t.LeavesHelper, string(t.Kind), t.Input, t.LeavesHelper, t.LeavesHelper, t.LeavesHelper, t.MaxUSDMicros, id,
			t.ThreadID)
		if isDuplicateKey(err) {
			// A turn went live after all: the click's end stands, and the
			// agent reads the action's result with the thread's actions;
			// the held turns wait for that turn.
			return nil
		}
		if err != nil {
			return err
		}
		// Queued, the turn moves its thread when it leaves its helper: a click
		// whose turn another one beat to the thread (above) moves nothing.
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_threads
SET updated_at=NOW(6), runtime=IF(?, 'api', runtime), runtime_session_id=IF(?, NULL, runtime_session_id) WHERE id=?`,
			t.LeavesHelper, t.LeavesHelper, t.ThreadID); err != nil {
			return err
		}
		var surface, kind, owner string
		var picked, effort, slackUser sql.NullString
		var slackPrivate bool
		if err := tx.db.QueryRowContext(ctx, `SELECT surface, read_only, slack_user_id, slack_private, principal_kind, user_id, model, effort
FROM foundry_agent_turns WHERE id=?`, t.ID).Scan(&surface, &t.ReadOnly, &slackUser, &slackPrivate, &kind, &owner, &picked, &effort); err != nil {
			return err
		}
		if t.Surface, err = model.ParseFoundryAgentSurface(surface); err != nil {
			return err
		}
		if t.Effort, err = model.ParseFoundryAgentEffort(effort.String); err != nil {
			return err
		}
		t.Model = picked.String
		t.Slack = nil
		if slackUser.Valid {
			t.Slack = &model.FoundryAgentTurnSlack{UserID: slackUser.String, Private: slackPrivate}
		}
		if t.Principal, err = model.ParseFoundryAgentPrincipal(kind, owner); err != nil {
			return err
		}
		return tx.appendFoundryAgentEvents(ctx, t.ID, []json.RawMessage{firstEvent})
	})
}

// DismissFoundryAgentAction records the user's no to their prepared (or
// expired) action; dismissing it twice returns it. Refusals are a
// model.FoundryAgentRefusal; ErrNotFound means it isn't theirs.
func (s *mysqlDB) DismissFoundryAgentAction(ctx context.Context, workspaceID, userID, id string) (*model.FoundryAgentAction, error) {
	return s.dismissFoundryAgentAction(ctx, workspaceID, model.AgentPerson{UserID: userID}.Access(), userID, id)
}

// DismissFoundryAgentProposal records an owner's or admin's no (deciderID,
// whom the caller checked) to a bot's prepared or expired proposal, as
// DismissFoundryAgentAction records a person's. ErrNotFound means the
// workspace has no such proposal.
func (s *mysqlDB) DismissFoundryAgentProposal(ctx context.Context, workspaceID, id, deciderID string) (*model.FoundryAgentAction, error) {
	if deciderID == "" {
		return nil, fmt.Errorf("a proposal is dismissed by someone")
	}
	return s.dismissFoundryAgentAction(ctx, workspaceID, model.AgentBot{}.Access(), deciderID, id)
}

// dismissFoundryAgentAction dismisses, for decider, the action
// foundryAgentActionThread finds for principal.
func (s *mysqlDB) dismissFoundryAgentAction(ctx context.Context, workspaceID string, principal access.Principal, decider, id string) (
	*model.FoundryAgentAction, error) {
	threadID, principal, err := s.foundryAgentActionThread(ctx, workspaceID, principal, id)
	if err != nil {
		return nil, err
	}
	var out *model.FoundryAgentAction
	err = s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		a, err := tx.lockFoundryAgentAction(ctx, workspaceID, principal, threadID, id)
		switch {
		case err != nil:
			return err
		case a.Status == model.FoundryAgentActionDismissed:
			out = a
			return nil
		case a.Status != model.FoundryAgentActionPrepared && a.Status != model.FoundryAgentActionExpired:
			return model.FoundryAgentRefusal{Reason: model.FoundryAgentNotPrepared, Detail: "the action is " + string(a.Shown(time.Now()))}
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_actions SET status='dismissed', decided_by=?, decided_at=NOW(6) WHERE id=?`,
			decider, id); err != nil {
			return err
		}
		out, err = scanFoundryAgentAction(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentActionColumns+` FROM foundry_agent_actions WHERE id=?`, id))
		return err
	})
	return out, err
}

// RefreshFoundryAgentAction gives the user's prepared or expired action the
// new confirmation prepared for the same payload, and its card as drawn
// again with it (display), waiting for them again. Refusals are a
// model.FoundryAgentRefusal; ErrNotFound means it isn't theirs (a bot's
// proposal has no confirmation to refresh).
func (s *mysqlDB) RefreshFoundryAgentAction(ctx context.Context, workspaceID, userID, id, payloadHash string, display json.RawMessage, confirmationID string,
	sealed []byte, keyID string, expiresAt time.Time) (*model.FoundryAgentAction, error) {
	if !json.Valid(display) {
		return nil, fmt.Errorf("refresh foundry agent action %s: its display isn't JSON", id)
	}
	if confirmationID == "" || len(sealed) == 0 || keyID == "" {
		return nil, fmt.Errorf("refresh foundry agent action %s: its confirmation is incomplete", id)
	}
	threadID, principal, err := s.foundryAgentActionThread(ctx, workspaceID, model.AgentPerson{UserID: userID}.Access(), id)
	if err != nil {
		return nil, err
	}
	var out *model.FoundryAgentAction
	err = s.WithTx(ctx, func(txDB Store) error {
		tx := txDB.(*mysqlDB)
		a, err := tx.lockFoundryAgentAction(ctx, workspaceID, principal, threadID, id)
		switch {
		case err != nil:
			return err
		case a.Status != model.FoundryAgentActionPrepared && a.Status != model.FoundryAgentActionExpired:
			return model.FoundryAgentRefusal{Reason: model.FoundryAgentNotPrepared, Detail: "the action is " + string(a.Shown(time.Now()))}
		case a.PayloadHash != payloadHash:
			return model.FoundryAgentRefusal{Reason: model.FoundryAgentChanged, Detail: "the refreshed action is not the one prepared"}
		}
		if _, err := tx.db.ExecContext(ctx, `UPDATE foundry_agent_actions
SET status='prepared', decided_by=NULL, decided_at=NULL, display=?, confirmation_id=?, confirmation_token_sealed=?, confirmation_key_id=?, expires_at=?
WHERE id=?`, string(display), confirmationID, sealed, keyID, expiresAt.UTC(), id); err != nil {
			return err
		}
		out, err = scanFoundryAgentAction(tx.db.QueryRowContext(ctx, "SELECT "+foundryAgentActionColumns+` FROM foundry_agent_actions WHERE id=?`, id))
		return err
	})
	return out, err
}

// scanFoundryAgentThreadReads scans a thread read with
// foundryAgentThreadReads.
func scanFoundryAgentThreadReads(scanner rowScanner) (*model.FoundryAgentThread, error) {
	var surface string
	var live, channel bool
	t, err := scanFoundryAgentThread(scanner, &surface, &live, &channel)
	if err != nil {
		return nil, err
	}
	if t.Surface, err = model.ParseFoundryAgentSurface(surface); err != nil {
		return nil, err
	}
	t.Live, t.SlackChannel = live, channel
	return t, nil
}

func scanFoundryAgentThread(scanner rowScanner, extra ...any) (*model.FoundryAgentThread, error) {
	var t model.FoundryAgentThread
	var runtime, kind, principalKind, owner string
	var session, granted, items, mailAccount, group, mark sql.NullString
	var mailRead, pinned, marked sql.NullTime
	if err := scanner.Scan(append([]any{&t.ID, &t.WorkspaceID, &principalKind, &owner, &kind, &t.Title, &runtime, &session, &granted, &t.SlackSearched,
		&mailAccount, &mailRead, &pinned, &group, &mark, &marked, &t.CreatedAt, &t.UpdatedAt, &items}, extra...)...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	t.Runtime, t.RuntimeSessionID, t.Kind = model.FoundryAgentRuntime(runtime), session.String, model.FoundryAgentThreadKind(kind)
	var err error
	if t.Principal, err = model.ParseFoundryAgentPrincipal(principalKind, owner); err != nil {
		return nil, fmt.Errorf("read foundry agent thread %s: %w", t.ID, err)
	}
	if mailAccount.Valid != mailRead.Valid {
		return nil, fmt.Errorf("read foundry agent thread %s: a thread that read Gmail has the sign-in and the time, and only one that did", t.ID)
	}
	if mailAccount.Valid {
		t.MailRead = &model.FoundryThreadMailRead{AccountID: mailAccount.String, At: mailRead.Time}
	}
	if pinned.Valid {
		t.PinnedAt = &pinned.Time
	}
	t.GroupID = group.String
	switch {
	case mark.Valid != marked.Valid:
		return nil, fmt.Errorf("read foundry agent thread %s: a settle mark has its time, and only a mark has one", t.ID)
	case mark.Valid:
		settle, err := model.ParseFoundryThreadSettle(mark.String)
		if err != nil {
			return nil, fmt.Errorf("read foundry agent thread %s: %w", t.ID, err)
		}
		t.Mark = &model.FoundryThreadMark{Settle: settle, At: marked.Time}
	}
	if granted.Valid {
		g, err := parseGrantedTargets(granted.String)
		if err != nil {
			return nil, err
		}
		if g.Items, err = parseSourceItems(items); err != nil {
			return nil, fmt.Errorf("read foundry agent thread %s: %w", t.ID, err)
		}
		t.Granted = g
	}
	return &t, nil
}

func scanFoundryAgentTurn(scanner rowScanner) (*model.FoundryAgentTurn, error) {
	var t model.FoundryAgentTurn
	var principalKind, owner, runtime, kind, surface, status string
	var picked, effort, pageContext, asked, answers, errText, clientToken, leaseOwner, automationRun, automationNode, slackUser sql.NullString
	var slackPrivate bool
	var leaseUntil, startedAt, finishedAt sql.NullTime
	spend := &t.Spend
	if err := scanner.Scan(&t.ID, &t.WorkspaceID, &t.ThreadID, &principalKind, &owner, &runtime, &kind, &surface, &t.ReadOnly, &slackUser, &slackPrivate,
		&t.Input, &picked, &effort, &automationRun, &automationNode, &pageContext,
		&asked, &answers, &status, &errText, &clientToken,
		&leaseOwner, &leaseUntil, &t.Attempts, &t.NextAttemptAt, &t.MaxUSDMicros, &t.ReservedMicros, &spend.USDMicros, &t.LostMicros, &spend.InputTokens,
		&spend.OutputTokens, &t.Steps, &t.LastSeq, &t.CreatedAt, &startedAt, &finishedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	t.Runtime, t.Kind, t.Status = model.FoundryAgentRuntime(runtime), model.FoundryAgentTurnKind(kind), model.FoundryAgentTurnStatus(status)
	var err error
	if t.Surface, err = model.ParseFoundryAgentSurface(surface); err != nil {
		return nil, fmt.Errorf("read foundry agent turn %s: %w", t.ID, err)
	}
	if t.Principal, err = model.ParseFoundryAgentPrincipal(principalKind, owner); err != nil {
		return nil, fmt.Errorf("read foundry agent turn %s: %w", t.ID, err)
	}
	if t.Effort, err = model.ParseFoundryAgentEffort(effort.String); err != nil {
		return nil, fmt.Errorf("read foundry agent turn %s: %w", t.ID, err)
	}
	t.Model = picked.String
	if slackUser.Valid {
		t.Slack = &model.FoundryAgentTurnSlack{UserID: slackUser.String, Private: slackPrivate}
	}
	if pageContext.Valid {
		t.PageContext = json.RawMessage(pageContext.String)
	}
	if asked.Valid {
		t.Asked = &model.FoundryAgentAsked{}
		if err := json.Unmarshal([]byte(asked.String), t.Asked); err != nil {
			return nil, fmt.Errorf("read foundry agent turn %s's questions: %w", t.ID, err)
		}
	}
	if answers.Valid {
		if err := json.Unmarshal([]byte(answers.String), &t.Answers); err != nil {
			return nil, fmt.Errorf("read foundry agent turn %s's answers: %w", t.ID, err)
		}
		if t.Answers == nil {
			t.Answers = []agentquestion.Answer{}
		}
	}
	for _, f := range []struct {
		src sql.NullString
		dst **string
	}{{errText, &t.Error}, {clientToken, &t.ClientToken}, {leaseOwner, &t.LeaseOwner}, {automationRun, &t.AutomationRunID},
		{automationNode, &t.AutomationNodeID}} {
		if f.src.Valid {
			*f.dst = &f.src.String
		}
	}
	for _, f := range []struct {
		src sql.NullTime
		dst **time.Time
	}{{leaseUntil, &t.LeaseUntil}, {startedAt, &t.StartedAt}, {finishedAt, &t.FinishedAt}} {
		if f.src.Valid {
			*f.dst = &f.src.Time
		}
	}
	return &t, nil
}

func scanFoundryAgentAction(scanner rowScanner) (*model.FoundryAgentAction, error) {
	var a model.FoundryAgentAction
	var principalKind, owner, status, payload, display string
	var result, errText, decidedBy, confirmationID, keyID sql.NullString
	var sealed []byte
	var decidedAt sql.NullTime
	if err := scanner.Scan(&a.ID, &a.TurnID, &a.ThreadID, &a.WorkspaceID, &principalKind, &owner, &a.Operation, &a.Target, &payload, &a.PayloadHash,
		&display, &a.TargetNamedByUser, &confirmationID, &sealed, &keyID, &status, &result, &errText, &a.ExpiresAt,
		&decidedBy, &decidedAt, &a.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var err error
	if a.Principal, err = model.ParseFoundryAgentPrincipal(principalKind, owner); err != nil {
		return nil, fmt.Errorf("read foundry agent action %s: %w", a.ID, err)
	}
	// The approval follows from the principal; a row that disagrees is refused.
	a.Approval = model.AdminApproval{}
	if confirmationID.Valid || sealed != nil || keyID.Valid {
		a.Approval = model.PersonApproval{ConfirmationID: confirmationID.String, TokenSealed: sealed, KeyID: keyID.String}
	}
	if err := a.ValidateApproval(); err != nil {
		return nil, fmt.Errorf("read foundry agent action: %w", err)
	}
	a.Status, a.Payload, a.Display = model.FoundryAgentActionStatus(status), json.RawMessage(payload), json.RawMessage(display)
	if result.Valid {
		a.Result = json.RawMessage(result.String)
	}
	if errText.Valid {
		a.Error = &errText.String
	}
	if decidedBy.Valid {
		a.DecidedBy = &decidedBy.String
	}
	if decidedAt.Valid {
		a.DecidedAt = &decidedAt.Time
	}
	return &a, nil
}

// foundryAgentPrincipalColumns is p as its rows keep it, refusing none and
// an empty id.
func foundryAgentPrincipalColumns(p model.FoundryAgentPrincipal) (access.Principal, error) {
	if p == nil {
		return access.Principal{}, fmt.Errorf("a foundry agent row has a principal")
	}
	a := p.Access()
	if a.ID == "" {
		return access.Principal{}, fmt.Errorf("a foundry agent row's principal has an id")
	}
	return a, nil
}
