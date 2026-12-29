package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/helixdb/helix-foundry/backend/store/model"
)

// QueueFoundrySlackIntake queues what Slack sent; ErrConflict when its
// dedupe key was queued already (a retry, which Slack is answered 200).
func (s *mysqlDB) QueueFoundrySlackIntake(ctx context.Context, in *model.SlackIntake) error {
	if err := in.Validate(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_slack_intake (id, install_id, dedupe_key, kind, conversation, slack_user_id, payload)
VALUES (?, ?, ?, ?, ?, ?, ?)`, in.ID, in.InstallID, in.DedupeKey, string(in.Kind), in.Conversation, in.SlackUserID, string(in.Payload))
	if isDuplicateKey(err) {
		return ErrConflict
	}
	return err
}

// ClaimFoundrySlackIntake leases one due intake row for lease, under a fresh
// LeaseOwner: queued and due, or running under a lease that ran out; and,
// in a conversation, its oldest open (queued or running) row while no other
// row of it holds a live lease, so a conversation's messages run one at a
// time, in the order they came. (Rows can commit out of the order of their
// created_at: an older one that commits while a newer one runs waits for it.)
// Nil when none is due.
func (s *mysqlDB) ClaimFoundrySlackIntake(ctx context.Context, lease time.Duration) (*model.SlackIntake, error) {
	if lease <= 0 {
		return nil, fmt.Errorf("a Slack intake claim has a lease")
	}
	return claimFoundrySlack(ctx, s, `SELECT i.id FROM foundry_slack_intake i
WHERE ((i.status='queued' AND i.next_attempt_at <= NOW(6)) OR (i.status='running' AND i.lease_until < NOW(6)))
  AND (i.conversation='' OR NOT EXISTS (SELECT 1 FROM foundry_slack_intake o
    WHERE o.conversation=i.conversation AND o.status IN ('queued', 'running') AND o.id<>i.id
      AND ((o.status='running' AND o.lease_until >= NOW(6))
        OR o.created_at < i.created_at OR (o.created_at = i.created_at AND o.id < i.id))))
ORDER BY i.next_attempt_at, i.id LIMIT 1 FOR UPDATE SKIP LOCKED`,
		`UPDATE foundry_slack_intake SET status='running', attempts=attempts+1, lease_owner=?, lease_until=NOW(6) + INTERVAL ? MICROSECOND WHERE id=?`,
		lease, func(tx *mysqlDB, id string) (*model.SlackIntake, error) {
			return scanFoundrySlackIntake(tx.db.QueryRowContext(ctx, "SELECT "+foundrySlackIntakeColumns+` FROM foundry_slack_intake WHERE id=?`, id))
		})
}

// claimFoundrySlack leases the row pick selects (FOR UPDATE SKIP LOCKED) to
// a fresh random owner with lease, which set writes (owner, lease in
// microseconds, id), and reads it back with read, in one transaction. Nil
// when pick finds none.
func claimFoundrySlack[T any](ctx context.Context, s *mysqlDB, pick, set string, lease time.Duration,
	read func(tx *mysqlDB, id string) (*T, error)) (*T, error) {
	var out *T
	err := s.withTx(ctx, func(tx *mysqlDB) error {
		out = nil
		var id string
		err := tx.db.QueryRowContext(ctx, pick).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		owner := make([]byte, 16)
		if _, err := rand.Read(owner); err != nil {
			return err
		}
		if _, err := tx.db.ExecContext(ctx, set, hex.EncodeToString(owner), lease.Microseconds(), id); err != nil {
			return err
		}
		out, err = read(tx, id)
		return err
	})
	return out, err
}

// SetFoundrySlackIntakeInput keeps the turn input the claim's first attempt
// rendered in the row's payload, for every retry to send again. ErrNotFound
// when the lease was lost, or the row has its input already.
func (s *mysqlDB) SetFoundrySlackIntakeInput(ctx context.Context, id, owner, input string) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_intake SET payload=JSON_SET(payload, '$.input', ?)
WHERE id=? AND status='running' AND lease_owner=? AND JSON_CONTAINS_PATH(payload, 'one', '$.input')=0`, input, id, owner)
}

// EndFoundrySlackIntake ends the claim owner holds of the row with outcome;
// ErrNotFound when the lease was lost, and nothing changed:
//   - model.SlackIntakeEnded ends it done, model.SlackIntakeGaveUp failed with
//     why; either drops its payload;
//   - model.SlackIntakeRetry queues it again after a while, saying why, and
//     counts a failure; model.SlackIntakeDeferred does without counting one;
//   - model.SlackIntakeWait queues it behind a busy thread's live turn for at
//     most a while, until WakeFoundrySlackIntake; a turn that already ended
//     wakes it at once.
func (s *mysqlDB) EndFoundrySlackIntake(ctx context.Context, id, owner string, outcome model.SlackIntakeOutcome) error {
	const owned = ` WHERE id=? AND status='running' AND lease_owner=?`
	const released = `lease_owner=NULL, lease_until=NULL`
	switch o := outcome.(type) {
	case model.SlackIntakeEnded:
		return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_intake
SET status='done', payload=NULL, error=NULL, waits_on_turn=NULL, finished_at=NOW(6), `+released+owned, id, owner)
	case model.SlackIntakeGaveUp:
		if o.Error == "" {
			return fmt.Errorf("a failed Slack intake row says why")
		}
		return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_intake
SET status='failed', payload=NULL, error=?, waits_on_turn=NULL, finished_at=NOW(6), `+released+owned, o.Error, id, owner)
	case model.SlackIntakeRetry:
		if o.After < 0 || o.Error == "" {
			return fmt.Errorf("a retried Slack intake row waits a while and says why")
		}
		return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_intake
SET status='queued', failures=failures+1, next_attempt_at=NOW(6) + INTERVAL ? MICROSECOND, error=?, waits_on_turn=NULL, `+released+owned,
			o.After.Microseconds(), o.Error, id, owner)
	case model.SlackIntakeDeferred:
		if o.After < 0 || o.Error == "" {
			return fmt.Errorf("a deferred Slack intake row waits a while and says why")
		}
		return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_intake
SET status='queued', next_attempt_at=NOW(6) + INTERVAL ? MICROSECOND, error=?, waits_on_turn=NULL, `+released+owned,
			o.After.Microseconds(), o.Error, id, owner)
	case model.SlackIntakeWait:
		if o.TurnID == "" || o.For <= 0 {
			return fmt.Errorf("a waiting Slack intake row names its turn and waits a while")
		}
		// Assignments run left to right: next_attempt_at reads the wait set.
		return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_intake
SET status='queued',
  waits_on_turn=IF(EXISTS (SELECT 1 FROM foundry_agent_turns WHERE id=? AND status IN ('queued', 'running')), ?, NULL),
  next_attempt_at=IF(waits_on_turn IS NULL, NOW(6), NOW(6) + INTERVAL ? MICROSECOND), error=NULL, `+released+owned,
			o.TurnID, o.TurnID, o.For.Microseconds(), id, owner)
	}
	return fmt.Errorf("unknown Slack intake outcome %T", outcome)
}

// WakeFoundrySlackIntake wakes the rows waiting on turnID, which ended: they
// are due at once, their wait cleared. It returns how many.
func (s *mysqlDB) WakeFoundrySlackIntake(ctx context.Context, turnID string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE foundry_slack_intake SET next_attempt_at=NOW(6), waits_on_turn=NULL
WHERE waits_on_turn=? AND status='queued'`, turnID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// GetFoundrySlackReply returns the turn's reply.
func (s *mysqlDB) GetFoundrySlackReply(ctx context.Context, turnID string) (*model.SlackReply, error) {
	return scanFoundrySlackReply(s.db.QueryRowContext(ctx, "SELECT "+foundrySlackReplyColumns+` FROM foundry_slack_replies WHERE turn_id=?`, turnID))
}

// ListFoundrySlackFollows returns the replies still followed in a Slack
// thread, oldest first: what a stop in it stops.
func (s *mysqlDB) ListFoundrySlackFollows(ctx context.Context, installID, channelID, threadTS string) ([]*model.SlackReply, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+foundrySlackReplyColumns+` FROM foundry_slack_replies
WHERE install_id=? AND channel_id=? AND thread_ts=? AND status='following' ORDER BY created_at, turn_id`, installID, channelID, threadTS)
	if err != nil {
		return nil, err
	}
	return scanAll(rows, scanFoundrySlackReply)
}

// CountFoundrySlackFollows counts the install's replies still followed,
// which space its message updates.
func (s *mysqlDB) CountFoundrySlackFollows(ctx context.Context, installID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM foundry_slack_replies WHERE install_id=? AND status='following'`, installID).Scan(&n)
	return n, err
}

// HoldFoundrySlackReply records the turn's reply, if it has none, held for
// model.SlackReplyHeld: no follower takes it until the intake worker posts
// its first message (StartFoundrySlackReply), or, should that worker die,
// the hold runs out. It returns the reply as stored, whose MessageTS says
// whether the first message was posted.
func (s *mysqlDB) HoldFoundrySlackReply(ctx context.Context, r *model.SlackReply) (*model.SlackReply, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO foundry_slack_replies (turn_id, install_id, channel_id, thread_ts, slack_user_id, next_poll_at)
VALUES (?, ?, ?, ?, ?, NOW(6) + INTERVAL ? MICROSECOND) ON DUPLICATE KEY UPDATE turn_id=turn_id`,
		r.TurnID, r.InstallID, r.ChannelID, r.ThreadTS, r.SlackUserID, model.SlackReplyHeld.Microseconds()); err != nil {
		return nil, err
	}
	return s.GetFoundrySlackReply(ctx, r.TurnID)
}

// MoveFoundrySlackHold moves the turn's held reply, its first message not
// posted, to channelID's thread threadTS, while the intake claim (intakeID,
// owned by intakeOwner) that holds it holds its lease: where a shortcut's
// answer goes once Slack refused the bot's post where it was held.
// ErrNotFound when the claim lost its lease, or the reply isn't held
// unposted.
func (s *mysqlDB) MoveFoundrySlackHold(ctx context.Context, turnID, channelID, threadTS, intakeID, intakeOwner string) error {
	if !model.ValidSlackID(channelID) || !model.ValidSlackTS(threadTS) {
		return fmt.Errorf("a Slack reply is held in a channel's thread")
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_replies SET channel_id=?, thread_ts=?
WHERE turn_id=? AND status='following' AND message_ts IS NULL AND lease_owner IS NULL
  AND EXISTS (SELECT 1 FROM foundry_slack_intake WHERE id=? AND status='running' AND lease_owner=?)`, channelID, threadTS, turnID, intakeID, intakeOwner)
}

// ReleaseFoundrySlackHold makes the turn's held reply due for a follower
// now, while its first message isn't posted and no follower holds it: an
// intake claim that held it gave up before posting, and the follower posts
// it, not the hold's end. Nothing happens to any other reply.
func (s *mysqlDB) ReleaseFoundrySlackHold(ctx context.Context, turnID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE foundry_slack_replies SET next_poll_at=NOW(6)
WHERE turn_id=? AND status='following' AND message_ts IS NULL AND lease_owner IS NULL AND next_poll_at > NOW(6)`, turnID)
	return err
}

// StartFoundrySlackReply records the reply's first message, messageTS, and
// makes it due for a follower now, while the intake claim (intakeID, owned
// by intakeOwner) that posted it holds its lease: ErrNotFound when it lost
// it, or the reply has its message already.
func (s *mysqlDB) StartFoundrySlackReply(ctx context.Context, turnID, messageTS, intakeID, intakeOwner string) error {
	if !model.ValidSlackTS(messageTS) {
		return fmt.Errorf("%q is not a Slack message ts", messageTS)
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_replies SET message_ts=?, next_poll_at=NOW(6)
WHERE turn_id=? AND status='following' AND message_ts IS NULL
  AND EXISTS (SELECT 1 FROM foundry_slack_intake WHERE id=? AND status='running' AND lease_owner=?)`, messageTS, turnID, intakeID, intakeOwner)
}

// ClaimFoundrySlackReply leases one due reply for lease, under a fresh
// LeaseOwner: following, due to be polled, and unleased or leased by a
// follower whose lease ran out. Nil when none is due.
func (s *mysqlDB) ClaimFoundrySlackReply(ctx context.Context, lease time.Duration) (*model.SlackReply, error) {
	if lease <= 0 {
		return nil, fmt.Errorf("a Slack reply claim has a lease")
	}
	return claimFoundrySlack(ctx, s, `SELECT turn_id FROM foundry_slack_replies
WHERE status='following' AND next_poll_at <= NOW(6) AND (lease_until IS NULL OR lease_until < NOW(6))
ORDER BY next_poll_at, turn_id LIMIT 1 FOR UPDATE SKIP LOCKED`,
		`UPDATE foundry_slack_replies SET lease_owner=?, lease_until=NOW(6) + INTERVAL ? MICROSECOND WHERE turn_id=?`,
		lease, func(tx *mysqlDB, id string) (*model.SlackReply, error) { return tx.GetFoundrySlackReply(ctx, id) })
}

// UpdateFoundrySlackReply writes a follower's progress and renews its lease,
// while owner holds it: ErrNotFound when it lost it, and nothing changed.
func (s *mysqlDB) UpdateFoundrySlackReply(ctx context.Context, turnID, owner string, u model.SlackReplyUpdate) error {
	if err := u.Validate(); err != nil {
		return err
	}
	sets := []string{"lease_until=NOW(6) + INTERVAL ? MICROSECOND"}
	args := []any{u.Lease.Microseconds()}
	if u.AfterSeq != nil {
		sets, args = append(sets, "after_seq=?"), append(args, *u.AfterSeq)
	}
	if u.MessageTS != nil {
		sets, args = append(sets, "message_ts=?"), append(args, *u.MessageTS)
	}
	if len(u.Posted) > 0 {
		posted, err := json.Marshal(u.Posted)
		if err != nil {
			return err
		}
		sets, args = append(sets, "posted=JSON_MERGE_PATCH(COALESCE(posted, JSON_OBJECT()), CAST(? AS JSON))"), append(args, string(posted))
	}
	if u.UpdateAfter != nil {
		sets, args = append(sets, "next_update_at=NOW(6) + INTERVAL ? MICROSECOND"), append(args, u.UpdateAfter.Microseconds())
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_replies SET `+joinComma(sets)+`
WHERE turn_id=? AND status='following' AND lease_owner=?`, append(args, turnID, owner)...)
}

// ReleaseFoundrySlackReply gives the follow up, due again after a while (a
// Slack rate limit's Retry-After, or a worker stopping), while owner holds
// its lease: ErrNotFound when it lost it.
func (s *mysqlDB) ReleaseFoundrySlackReply(ctx context.Context, turnID, owner string, after time.Duration) error {
	if after < 0 {
		return fmt.Errorf("a Slack reply is released for a while")
	}
	return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_replies
SET next_poll_at=NOW(6) + INTERVAL ? MICROSECOND, lease_owner=NULL, lease_until=NULL
WHERE turn_id=? AND status='following' AND lease_owner=?`, after.Microseconds(), turnID, owner)
}

// FinishFoundrySlackReply ends the follow, done, while owner holds its
// lease: ErrNotFound when it lost it.
func (s *mysqlDB) FinishFoundrySlackReply(ctx context.Context, turnID, owner string) error {
	return execOrNotFound(ctx, s.db, `UPDATE foundry_slack_replies
SET status='done', finished_at=NOW(6), lease_owner=NULL, lease_until=NULL
WHERE turn_id=? AND status='following' AND lease_owner=?`, turnID, owner)
}
