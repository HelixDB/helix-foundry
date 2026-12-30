package directory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/helixdb/helix-foundry/backend/pkg/id"
	"github.com/helixdb/helix-foundry/backend/store"
	"github.com/helixdb/helix-foundry/backend/workspace/audit"
)

const (
	// ServiceCredentialTokenPrefix distinguishes agent keys from the site token.
	ServiceCredentialTokenPrefix = "hlxs_"
	serviceCredentialNameLimit   = 64
)

// ServiceCredential is the public metadata of a local agent key. Its token
// is never stored or returned after creation.
type ServiceCredential struct {
	ID, WorkspaceID, Name, TokenPrefix, CreatedBy string
	CreatedAt, UpdatedAt                          time.Time
	ExpiresAt, RevokedAt                          *time.Time
}

// ErrInvalidServiceCredentialName is a name that cannot safely be displayed.
var (
	ErrInvalidServiceCredentialName   = errors.New("invalid service credential name")
	ErrInvalidServiceCredentialExpiry = errors.New("invalid service credential expiry")
)

const serviceCredentialColumns = `id, workspace_id, name, token_prefix, created_by, expires_at, created_at, updated_at, revoked_at`

func validServiceCredentialName(name string) bool {
	return name != "" && utf8.ValidString(name) && utf8.RuneCountInString(name) <= serviceCredentialNameLimit &&
		!strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) })
}

func scanServiceCredential(row scanner) (ServiceCredential, error) {
	var credential ServiceCredential
	var expires, revoked sql.NullTime
	if err := row.Scan(&credential.ID, &credential.WorkspaceID, &credential.Name, &credential.TokenPrefix,
		&credential.CreatedBy, &expires, &credential.CreatedAt, &credential.UpdatedAt, &revoked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ServiceCredential{}, store.ErrNotFound
		}
		return ServiceCredential{}, err
	}
	if expires.Valid {
		credential.ExpiresAt = &expires.Time
	}
	if revoked.Valid {
		credential.RevokedAt = &revoked.Time
	}
	return credential, nil
}

// CreateServiceCredential creates a key for a live workspace and returns its
// token once. Only its SHA-256 and short display prefix are retained.
func (s *Store) CreateServiceCredential(ctx context.Context, workspaceID, name, createdBy string, expiresAt *time.Time) (ServiceCredential, string, error) {
	name = strings.TrimSpace(name)
	if !validServiceCredentialName(name) || createdBy == "" {
		return ServiceCredential{}, "", ErrInvalidServiceCredentialName
	}
	if expiresAt != nil {
		if !expiresAt.After(time.Now()) {
			return ServiceCredential{}, "", ErrInvalidServiceCredentialExpiry
		}
		utc := expiresAt.UTC()
		expiresAt = &utc
	}
	token, err := newSecret(ServiceCredentialTokenPrefix)
	if err != nil {
		return ServiceCredential{}, "", fmt.Errorf("create service credential token: %w", err)
	}
	credentialID := id.New()
	if workspaceID == "" {
		return ServiceCredential{}, "", store.ErrNotFound
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ServiceCredential{}, "", err
	}
	defer func() { _ = tx.Rollback() }()
	var status string
	var deleted sql.NullTime
	if err := tx.QueryRowContext(ctx, `SELECT status, deleted_at FROM workspaces WHERE id=? FOR UPDATE`, workspaceID).Scan(&status, &deleted); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ServiceCredential{}, "", store.ErrNotFound
		}
		return ServiceCredential{}, "", err
	}
	if status != StatusActive || deleted.Valid {
		return ServiceCredential{}, "", store.ErrNotFound
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO foundry_local_service_credentials
		(id, workspace_id, name, token_hash, token_prefix, created_by, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, credentialID, workspaceID, name, tokenHash(token), token[:12], createdBy, expiresAt)
	if err != nil {
		return ServiceCredential{}, "", err
	}
	credential, err := scanServiceCredential(tx.QueryRowContext(ctx,
		`SELECT `+serviceCredentialColumns+` FROM foundry_local_service_credentials WHERE id=?`, credentialID))
	if err != nil {
		return ServiceCredential{}, "", err
	}
	if err := store.StageAudit(ctx, tx, audit.Ref{ID: credentialID}); err != nil {
		return ServiceCredential{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return ServiceCredential{}, "", err
	}
	return credential, token, nil
}

// ListServiceCredentials includes revoked keys so an owner can see their
// history and distinguish them from active credentials.
func (s *Store) ListServiceCredentials(ctx context.Context, workspaceID string) ([]ServiceCredential, error) {
	workspace, err := s.Workspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	if !workspace.Live() {
		return nil, store.ErrNotFound
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+serviceCredentialColumns+` FROM foundry_local_service_credentials
		WHERE workspace_id=? ORDER BY created_at DESC, id DESC`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var credentials []ServiceCredential
	for rows.Next() {
		credential, err := scanServiceCredential(rows)
		if err != nil {
			return nil, err
		}
		credentials = append(credentials, credential)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return credentials, nil
}

// RevokeServiceCredential invalidates only the named key in the named
// workspace. Repeating it returns the same revoked credential.
func (s *Store) RevokeServiceCredential(ctx context.Context, workspaceID, credentialID string) (ServiceCredential, error) {
	var credential ServiceCredential
	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE foundry_local_service_credentials
		SET revoked_at=COALESCE(revoked_at, CURRENT_TIMESTAMP(6)) WHERE workspace_id=? AND id=?`, workspaceID, credentialID); err != nil {
			return err
		}
		var err error
		credential, err = scanServiceCredential(tx.QueryRowContext(ctx,
			`SELECT `+serviceCredentialColumns+` FROM foundry_local_service_credentials WHERE workspace_id=? AND id=?`, workspaceID, credentialID))
		if err != nil {
			return err
		}
		return store.StageAudit(ctx, tx, audit.Ref{Name: credential.Name})
	})
	if err != nil {
		return ServiceCredential{}, err
	}
	return credential, nil
}

// AuthenticateServiceCredential resolves only an active key in a live
// workspace. Its random token has enough entropy that a direct hash lookup is
// safe without retaining the secret.
func (s *Store) AuthenticateServiceCredential(ctx context.Context, token string) (ServiceCredential, error) {
	if !strings.HasPrefix(token, ServiceCredentialTokenPrefix) {
		return ServiceCredential{}, store.ErrNotFound
	}
	return scanServiceCredential(s.db.QueryRowContext(ctx, `SELECT c.id, c.workspace_id, c.name, c.token_prefix, c.created_by, c.expires_at, c.created_at, c.updated_at, c.revoked_at
		FROM foundry_local_service_credentials c JOIN workspaces w ON w.id=c.workspace_id
		WHERE c.token_hash=? AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at > UTC_TIMESTAMP(6))
		AND w.status=? AND w.deleted_at IS NULL`,
		tokenHash(token), StatusActive))
}
