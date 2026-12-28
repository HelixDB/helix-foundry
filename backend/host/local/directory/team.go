package directory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

// Role is a team member's role, hosted's three.
type Role string

const (
	RoleOwner  Role = "owner"
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)

// Valid reports whether r is one of the three roles.
func (r Role) Valid() bool { return r == RoleOwner || r == RoleAdmin || r == RoleMember }

// rank orders roles for lists: owners first.
func (r Role) rank() int {
	switch r {
	case RoleOwner:
		return 0
	case RoleAdmin:
		return 1
	}
	return 2
}

// Identity is who the identity provider says signed in: its issuer and the
// subject it names them by, their verified email and their name.
type Identity struct {
	Issuer, Subject, Email, Name string
}

// TeamPolicy is who may sign in to a team install, and who its owners are.
type TeamPolicy struct {
	// OwnerEmails are always owners: never demoted or removed.
	OwnerEmails []string
	// AllowedDomains are the email domains that may sign in; empty is any
	// the identity provider lets in. Owner emails may always.
	AllowedDomains []string
}

// NewTeamPolicy is a policy with owners and allowed domains compared as
// NormalizeEmail and their domains do.
func NewTeamPolicy(owners, domains []string) TeamPolicy {
	var p TeamPolicy
	for _, o := range owners {
		if o = NormalizeEmail(o); o != "" {
			p.OwnerEmails = append(p.OwnerEmails, o)
		}
	}
	for _, d := range domains {
		if d = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(d)), "@"); d != "" {
			p.AllowedDomains = append(p.AllowedDomains, d)
		}
	}
	return p
}

// IsOwner reports whether email is one of the install's owners.
func (p TeamPolicy) IsOwner(email string) bool {
	return slices.Contains(p.OwnerEmails, NormalizeEmail(email))
}

// Allows reports whether email may sign in.
func (p TeamPolicy) Allows(email string) bool {
	email = NormalizeEmail(email)
	if email == "" {
		return false
	}
	if len(p.AllowedDomains) == 0 || p.IsOwner(email) {
		return true
	}
	_, domain, _ := strings.Cut(email, "@")
	return slices.Contains(p.AllowedDomains, domain)
}

// NormalizeEmail is email trimmed and lowercased, as members are matched.
func NormalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// validEmail reports whether email is one address and nothing else.
func validEmail(email string) bool {
	if email == "" || len(email) > 320 || strings.ContainsAny(email, " <>,\"") {
		return false
	}
	a, err := mail.ParseAddress(email)
	return err == nil && a.Address == email && strings.Contains(email, "@")
}

// NotAllowedError refuses a sign-in, in words for the person.
type NotAllowedError struct{ Reason string }

func (e *NotAllowedError) Error() string { return e.Reason }

const teamMembers = `issuer IS NOT NULL AND removed_at IS NULL`

// SignIn records a sign-in of who and returns its user, as policy says. A
// user is their account at the identity provider (issuer and subject): an
// owner email is an owner, a pending invitation of the email gives its role
// (and goes), and anyone else new is a member; email and name are refreshed
// from who. who's email must be one the identity provider verified (signin
// checks it), since owner emails and invitations give roles by email.
//
// A row is never taken over by email: an email a live member's row holds
// (owner emails included, once their owner has signed in) refuses any other
// account. Only a removed member's row passes to another account, through a
// new invitation or an owner email, as a removed member signs in again.
// Every refusal is a NotAllowedError, as is an email policy doesn't allow,
// or an email another row already holds.
func (s *Store) SignIn(ctx context.Context, who Identity, policy TeamPolicy) (User, error) {
	email := NormalizeEmail(who.Email)
	if who.Issuer == "" || who.Subject == "" || !validEmail(email) {
		return User{}, &NotAllowedError{Reason: "your identity provider didn't send a verified email address"}
	}
	if !policy.Allows(email) {
		return User{}, &NotAllowedError{Reason: email + " isn't allowed to sign in to this Foundry"}
	}
	name := strings.TrimSpace(who.Name)
	if name == "" {
		name = email
	}
	if len([]rune(name)) > 255 {
		name = string([]rune(name)[:255])
	}
	var userID string
	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		u, err := scanUser(tx.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE issuer = ? AND subject = ? FOR UPDATE`,
			who.Issuer, who.Subject))
		bySubject := err == nil
		if errors.Is(err, store.ErrNotFound) {
			u, err = scanUser(tx.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE email = ? FOR UPDATE`, email))
		}
		found := err == nil
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("find user: %w", err)
		}
		if bySubject && u.Email != email {
			// The identity provider gives this account another email: refused
			// while another row holds it, as the email is unique.
			var other string
			err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE email = ? AND id <> ? FOR UPDATE`, email, u.ID).Scan(&other)
			if err == nil {
				return &NotAllowedError{Reason: "your identity provider now gives you the email " + email +
					", which another account in this Foundry already has; ask your identity provider's admin to check your email"}
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("find email: %w", err)
			}
		}
		var inviteID, inviteRole string
		err = tx.QueryRowContext(ctx, `SELECT id, role FROM foundry_local_invitations WHERE email = ? FOR UPDATE`, email).Scan(&inviteID, &inviteRole)
		invited := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("find invitation: %w", err)
		}
		if found && !bySubject {
			// Another account's row holds this email. A live member's is
			// theirs, and the standalone owner's is no team member's: refused.
			// A removed member's falls to the rule below.
			if u.Issuer == "" || u.RemovedAt == nil {
				return &NotAllowedError{Reason: email + " already signs in to this Foundry with another account at your identity provider; " +
					"ask an owner or admin to remove that member first"}
			}
		}
		role := RoleMember
		switch {
		case policy.IsOwner(email):
			role = RoleOwner
		case invited:
			role = Role(inviteRole)
		case found && u.RemovedAt == nil:
			role = u.Role
		case found:
			return &NotAllowedError{Reason: "you were removed from this Foundry; ask an owner or admin to add you again"}
		}
		if !role.Valid() {
			role = RoleMember
		}
		if found {
			userID = u.ID
			if _, err := tx.ExecContext(ctx, `UPDATE users SET issuer = ?, subject = ?, email = ?, display_name = ?, role = ?, removed_at = NULL
WHERE id = ?`, who.Issuer, who.Subject, email, name, string(role), u.ID); err != nil {
				return fmt.Errorf("update user: %w", err)
			}
		} else {
			userID = id.New()
			if _, err := tx.ExecContext(ctx, `INSERT INTO users (id, email, display_name, issuer, subject, role) VALUES (?, ?, ?, ?, ?, ?)`,
				userID, email, name, who.Issuer, who.Subject, string(role)); err != nil {
				return fmt.Errorf("insert user: %w", err)
			}
		}
		if invited {
			if _, err := tx.ExecContext(ctx, `DELETE FROM foundry_local_invitations WHERE id = ?`, inviteID); err != nil {
				return fmt.Errorf("accept invitation: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return User{}, err
	}
	return s.User(ctx, userID)
}

// sessionTouchEvery is how stale a session's last_seen_at may get before a
// call writes it again.
const sessionTouchEvery = time.Minute

// CreateSession records a session of userID by its token's hash, from now
// until expiresAt.
func (s *Store) CreateSession(ctx context.Context, userID, tokenHash string, now, expiresAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO foundry_local_sessions (token_hash, user_id, created_at, last_seen_at, expires_at)
VALUES (?, ?, ?, ?, ?)`, tokenHash, userID, now.UTC(), now.UTC(), expiresAt.UTC())
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	return nil
}

// SessionUser is the team member whose session tokenHash is, at now:
// store.ErrNotFound when there is none, it ran out (at its expiry, or idle
// for longer than idle) or its user was removed. A session used after a
// minute's quiet is marked seen now.
func (s *Store) SessionUser(ctx context.Context, tokenHash string, idle time.Duration, now time.Time) (User, error) {
	row := s.db.QueryRowContext(ctx, `SELECT u.id, u.email, u.display_name, u.role, COALESCE(u.issuer, ''), COALESCE(u.subject, ''),
u.created_at, u.updated_at, u.removed_at, s.last_seen_at, s.expires_at
FROM foundry_local_sessions s JOIN users u ON u.id = s.user_id WHERE s.token_hash = ?`, tokenHash)
	var u User
	var role string
	var removed sql.NullTime
	var lastSeen, expires time.Time
	err := row.Scan(&u.ID, &u.Email, &u.DisplayName, &role, &u.Issuer, &u.Subject, &u.CreatedAt, &u.UpdatedAt, &removed, &lastSeen, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, store.ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("read session: %w", err)
	}
	u.Role = Role(role)
	if removed.Valid {
		u.RemovedAt = &removed.Time
	}
	if u.RemovedAt != nil || u.Issuer == "" || !now.Before(expires) || !now.Before(lastSeen.Add(idle)) {
		_ = s.DeleteSession(ctx, tokenHash)
		return User{}, store.ErrNotFound
	}
	if now.Sub(lastSeen) >= sessionTouchEvery {
		if _, err := s.db.ExecContext(ctx, `UPDATE foundry_local_sessions SET last_seen_at = ? WHERE token_hash = ? AND last_seen_at < ?`,
			now.UTC(), tokenHash, now.UTC()); err != nil {
			return User{}, fmt.Errorf("touch session: %w", err)
		}
	}
	return u, nil
}

// DeleteSession ends the session whose token's hash is tokenHash; one that
// is gone is no error.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM foundry_local_sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// DeleteExpiredSessions deletes the sessions that ran out by now, at most
// limit of them; it returns how many.
func (s *Store) DeleteExpiredSessions(ctx context.Context, idle time.Duration, now time.Time, limit int) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM foundry_local_sessions WHERE expires_at <= ? OR last_seen_at <= ? LIMIT ?`,
		now.UTC(), now.Add(-idle).UTC(), limit)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ListMembers lists a team install's members: owners, then admins, then
// members, each oldest first.
func (s *Store) ListMembers(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userColumns+` FROM users WHERE `+teamMembers+` ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortStableFunc(out, func(a, b User) int { return a.Role.rank() - b.Role.rank() })
	return out, nil
}

// lockMember is a team member's row, locked in tx: NotFound when they are
// not one (absent, removed, or the standalone owner).
func lockMember(ctx context.Context, tx *sql.Tx, userID string) (User, error) {
	u, err := scanUser(tx.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE id = ? AND `+teamMembers+` FOR UPDATE`, userID))
	if errors.Is(err, store.ErrNotFound) {
		return User{}, status.Error(codes.NotFound, "member not found")
	}
	if err != nil {
		return User{}, fmt.Errorf("read member: %w", err)
	}
	return u, nil
}

// owners locks the team's owners in tx and counts them.
func owners(ctx context.Context, tx *sql.Tx) (int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM users WHERE role = 'owner' AND `+teamMembers+` FOR UPDATE`)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		n++
	}
	return n, rows.Err()
}

// checkChange refuses actor changing target's role to role (role empty:
// removing them), as hosted's rules have it: an owner set by the install
// stays one, only an owner makes or changes an owner, and the last owner
// stays.
func checkChange(ctx context.Context, tx *sql.Tx, actor, target User, role Role, policy TeamPolicy) error {
	switch {
	case policy.IsOwner(target.Email) && role != RoleOwner:
		return status.Errorf(codes.FailedPrecondition, "%s is an owner set by the install", target.Email)
	case actor.Role != RoleOwner && (target.Role == RoleOwner || role == RoleOwner):
		return status.Error(codes.PermissionDenied, "only an owner can make someone an owner or change an owner")
	case actor.Role != RoleOwner && actor.Role != RoleAdmin:
		return status.Error(codes.PermissionDenied, "only owners and admins manage members")
	}
	if target.Role == RoleOwner && role != RoleOwner {
		n, err := owners(ctx, tx)
		if err != nil {
			return fmt.Errorf("count owners: %w", err)
		}
		if n <= 1 {
			return status.Error(codes.FailedPrecondition, "this Foundry needs an owner: make someone else an owner first")
		}
	}
	return nil
}

// errOwnRole refuses a change of one's own role: another owner or admin
// makes it.
var errOwnRole = status.Error(codes.FailedPrecondition, "you can't change your own role; ask another owner or admin")

// SetRole changes a member's role as actorID, by checkChange's rules. Nobody
// changes their own.
func (s *Store) SetRole(ctx context.Context, actorID, userID string, role Role, policy TeamPolicy) (User, error) {
	if !role.Valid() {
		return User{}, status.Error(codes.InvalidArgument, "role must be owner, admin or member")
	}
	if actorID == userID {
		return User{}, errOwnRole
	}
	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		actor, err := lockMember(ctx, tx, actorID)
		if err != nil {
			return status.Error(codes.PermissionDenied, "only owners and admins manage members")
		}
		target, err := lockMember(ctx, tx, userID)
		if err != nil {
			return err
		}
		if target.Role == role {
			return nil
		}
		if err := checkChange(ctx, tx, actor, target, role, policy); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET role = ? WHERE id = ?`, string(role), userID); err != nil {
			return err
		}
		return store.StageAudit(ctx, tx, audit.Ref{})
	})
	if err != nil {
		return User{}, err
	}
	return s.User(ctx, userID)
}

// RemoveMember removes a member as actorID, by checkChange's rules, and
// ends their sessions: they can't sign in again until given a role again.
// Nobody removes themselves.
func (s *Store) RemoveMember(ctx context.Context, actorID, userID string, policy TeamPolicy) error {
	if actorID == userID {
		return status.Error(codes.FailedPrecondition, "you can't remove yourself")
	}
	return inTx(ctx, s.db, func(tx *sql.Tx) error {
		actor, err := lockMember(ctx, tx, actorID)
		if err != nil {
			return status.Error(codes.PermissionDenied, "only owners and admins manage members")
		}
		target, err := lockMember(ctx, tx, userID)
		if err != nil {
			return err
		}
		if err := checkChange(ctx, tx, actor, target, "", policy); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET removed_at = CURRENT_TIMESTAMP(6) WHERE id = ?`, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM foundry_local_sessions WHERE user_id = ?`, userID); err != nil {
			return err
		}
		return store.StageAudit(ctx, tx, audit.Ref{})
	})
}

// Invitation is a role given to an email before its person signs in.
type Invitation struct {
	ID        string
	Email     string
	Role      Role
	CreatedBy string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Invite gives email role as actorID: at once to the member who has it, else
// at that person's first sign-in (inviting again changes the role). Only an
// owner gives owner or changes an owner's invitation; nobody invites
// themselves; an owner set by the install, or an email the policy doesn't
// allow, is refused.
func (s *Store) Invite(ctx context.Context, actorID, email string, role Role, policy TeamPolicy) error {
	email = NormalizeEmail(email)
	switch {
	case !validEmail(email):
		return status.Error(codes.InvalidArgument, "email must be one email address")
	case !role.Valid():
		return status.Error(codes.InvalidArgument, "role must be owner, admin or member")
	case !policy.Allows(email):
		return status.Errorf(codes.FailedPrecondition, "%s is outside the email domains this Foundry allows", email)
	case policy.IsOwner(email) && role != RoleOwner:
		return status.Errorf(codes.FailedPrecondition, "%s is an owner set by the install", email)
	}
	return inTx(ctx, s.db, func(tx *sql.Tx) error {
		actor, err := lockMember(ctx, tx, actorID)
		if err != nil || actor.Role != RoleOwner && actor.Role != RoleAdmin {
			return status.Error(codes.PermissionDenied, "only owners and admins manage members")
		}
		if role == RoleOwner && actor.Role != RoleOwner {
			return status.Error(codes.PermissionDenied, "only an owner can make someone an owner or change an owner")
		}
		member, err := scanUser(tx.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE email = ? AND `+teamMembers+` FOR UPDATE`, email))
		switch {
		case err == nil:
			if member.ID == actor.ID {
				return errOwnRole
			}
			// The audit log keeps an invitation of a member as one of the
			// member's id, by the email invited.
			if member.Role == role {
				return store.StageAudit(ctx, tx, audit.Ref{ID: member.ID, Name: email})
			}
			if err := checkChange(ctx, tx, actor, member, role, policy); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE users SET role = ? WHERE id = ?`, string(role), member.ID); err != nil {
				return err
			}
			return store.StageAudit(ctx, tx, audit.Ref{ID: member.ID, Name: email})
		case !errors.Is(err, store.ErrNotFound):
			return fmt.Errorf("find member: %w", err)
		}
		var pending string
		err = tx.QueryRowContext(ctx, `SELECT role FROM foundry_local_invitations WHERE email = ? FOR UPDATE`, email).Scan(&pending)
		switch {
		case err == nil && Role(pending) == RoleOwner && actor.Role != RoleOwner:
			return errOwnerInvitation
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("find invitation: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO foundry_local_invitations (id, email, role, created_by) VALUES (?, ?, ?, ?)
ON DUPLICATE KEY UPDATE role = VALUES(role), created_by = VALUES(created_by)`, id.New(), email, string(role), actorID); err != nil {
			return err
		}
		// Inviting again keeps the invitation's id.
		var invitationID string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM foundry_local_invitations WHERE email = ?`, email).Scan(&invitationID); err != nil {
			return fmt.Errorf("read invitation: %w", err)
		}
		return store.StageAudit(ctx, tx, audit.Ref{ID: invitationID, Name: email})
	})
}

// ListInvitations lists the pending invitations, newest first.
func (s *Store) ListInvitations(ctx context.Context) ([]Invitation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, email, role, created_by, created_at, updated_at FROM foundry_local_invitations
ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Invitation
	for rows.Next() {
		var inv Invitation
		var role string
		if err := rows.Scan(&inv.ID, &inv.Email, &role, &inv.CreatedBy, &inv.CreatedAt, &inv.UpdatedAt); err != nil {
			return nil, err
		}
		inv.Role = Role(role)
		out = append(out, inv)
	}
	return out, rows.Err()
}

// errOwnerInvitation refuses an admin changing or revoking an invitation
// that gives owner.
var errOwnerInvitation = status.Error(codes.PermissionDenied, "only an owner can change or revoke an owner's invitation")

// RevokeInvitation deletes a pending invitation as actorID: an owner or an
// admin, and only an owner an invitation that gives owner. NotFound when
// there is none.
func (s *Store) RevokeInvitation(ctx context.Context, actorID, invitationID string) error {
	return inTx(ctx, s.db, func(tx *sql.Tx) error {
		actor, err := lockMember(ctx, tx, actorID)
		if err != nil || actor.Role != RoleOwner && actor.Role != RoleAdmin {
			return status.Error(codes.PermissionDenied, "only owners and admins manage members")
		}
		var role, email string
		err = tx.QueryRowContext(ctx, `SELECT role, email FROM foundry_local_invitations WHERE id = ? FOR UPDATE`, invitationID).Scan(&role, &email)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return status.Error(codes.NotFound, "invitation not found")
		case err != nil:
			return fmt.Errorf("find invitation: %w", err)
		case Role(role) == RoleOwner && actor.Role != RoleOwner:
			return errOwnerInvitation
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM foundry_local_invitations WHERE id = ?`, invitationID); err != nil {
			return err
		}
		return store.StageAudit(ctx, tx, audit.Ref{Name: email})
	})
}
