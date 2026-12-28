package directory_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/helixdb/helix-foundry/backend/host/local/directory"
	"github.com/helixdb/helix-foundry/backend/store"
)

func TestServiceCredentialsStoreOnlyTokenHashesAndRevokeWithinWorkspace(t *testing.T) {
	st := needDB(t)
	ctx := context.Background()
	workspace := createWorkspace(t, ctx, newService(st, ""), "credential-test")
	owner, err := st.Owner(ctx)
	require.NoError(t, err)

	credential, token, err := st.CreateServiceCredential(ctx, workspace.GetId(), "  local bot  ", owner.ID, nil)
	require.NoError(t, err)
	assert.Equal(t, "local bot", credential.Name)
	assert.True(t, strings.HasPrefix(token, directory.ServiceCredentialTokenPrefix))
	assert.Equal(t, token[:12], credential.TokenPrefix)
	assert.Nil(t, credential.RevokedAt)

	var storedHash, storedPrefix string
	require.NoError(t, testDB.QueryRow(`SELECT token_hash, token_prefix FROM foundry_local_service_credentials WHERE id=?`, credential.ID).Scan(&storedHash, &storedPrefix))
	digest := sha256.Sum256([]byte(token))
	assert.Equal(t, hex.EncodeToString(digest[:]), storedHash)
	assert.NotContains(t, storedHash, token)
	assert.Equal(t, token[:12], storedPrefix)

	authenticated, err := st.AuthenticateServiceCredential(ctx, token)
	require.NoError(t, err)
	assert.Equal(t, credential.ID, authenticated.ID)
	_, err = st.AuthenticateServiceCredential(ctx, token+"x")
	assert.ErrorIs(t, err, store.ErrNotFound)
	_, err = st.AuthenticateServiceCredential(ctx, "wrong-prefix")
	assert.ErrorIs(t, err, store.ErrNotFound)

	listed, err := st.ListServiceCredentials(ctx, workspace.GetId())
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, credential.ID, listed[0].ID)

	other := createWorkspace(t, ctx, newService(st, ""), "other-credential-workspace")
	assert.ErrorIs(t, func() error { _, err := st.RevokeServiceCredential(ctx, other.GetId(), credential.ID); return err }(), store.ErrNotFound)

	first, err := st.RevokeServiceCredential(ctx, workspace.GetId(), credential.ID)
	require.NoError(t, err)
	require.NotNil(t, first.RevokedAt)
	second, err := st.RevokeServiceCredential(ctx, workspace.GetId(), credential.ID)
	require.NoError(t, err)
	assert.WithinDuration(t, *first.RevokedAt, *second.RevokedAt, time.Millisecond)
	_, err = st.AuthenticateServiceCredential(ctx, token)
	assert.ErrorIs(t, err, store.ErrNotFound)

	listed, err = st.ListServiceCredentials(ctx, workspace.GetId())
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.NotNil(t, listed[0].RevokedAt)
}

func TestServiceCredentialValidationAndWorkspaceLifecycle(t *testing.T) {
	st := needDB(t)
	ctx := context.Background()
	workspace := createWorkspace(t, ctx, newService(st, ""), "credential-validation")
	owner, err := st.Owner(ctx)
	require.NoError(t, err)

	for _, name := range []string{"", "  ", strings.Repeat("x", 65), "line\nbreak", "hidden\u202evalue"} {
		_, _, err := st.CreateServiceCredential(ctx, workspace.GetId(), name, owner.ID, nil)
		assert.ErrorIs(t, err, directory.ErrInvalidServiceCredentialName, "name %q", name)
	}
	_, _, err = st.CreateServiceCredential(ctx, workspace.GetId(), "valid", "", nil)
	assert.ErrorIs(t, err, directory.ErrInvalidServiceCredentialName)
	past := time.Now().Add(-time.Second)
	_, _, err = st.CreateServiceCredential(ctx, workspace.GetId(), "valid", owner.ID, &past)
	assert.ErrorIs(t, err, directory.ErrInvalidServiceCredentialExpiry)

	credential, token, err := st.CreateServiceCredential(ctx, workspace.GetId(), "Café", owner.ID, nil)
	require.NoError(t, err)
	_, err = testDB.Exec(`UPDATE workspaces SET status='deleting' WHERE id=?`, workspace.GetId())
	require.NoError(t, err)
	_, err = st.AuthenticateServiceCredential(ctx, token)
	assert.ErrorIs(t, err, store.ErrNotFound)
	assert.ErrorIs(t, func() error { _, err := st.ListServiceCredentials(ctx, workspace.GetId()); return err }(), store.ErrNotFound)
	_, _, err = st.CreateServiceCredential(ctx, workspace.GetId(), "another", owner.ID, nil)
	assert.ErrorIs(t, err, store.ErrNotFound)

	_, err = testDB.Exec(`UPDATE workspaces SET status='active' WHERE id=?`, workspace.GetId())
	require.NoError(t, err)
	_, err = st.RevokeServiceCredential(ctx, workspace.GetId(), credential.ID)
	assert.NoError(t, err)
}

func TestServiceCredentialExpiryStopsAuthentication(t *testing.T) {
	st := needDB(t)
	ctx := context.Background()
	workspace := createWorkspace(t, ctx, newService(st, ""), "credential-expiry")
	owner, err := st.Owner(ctx)
	require.NoError(t, err)
	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	credential, token, err := st.CreateServiceCredential(ctx, workspace.GetId(), "temporary", owner.ID, &expires)
	require.NoError(t, err)
	require.NotNil(t, credential.ExpiresAt)
	assert.WithinDuration(t, expires, *credential.ExpiresAt, time.Microsecond)
	if _, err := st.AuthenticateServiceCredential(ctx, token); err != nil {
		t.Fatalf("future credential did not authenticate: %v", err)
	}

	_, err = testDB.Exec(`UPDATE foundry_local_service_credentials SET expires_at=UTC_TIMESTAMP(6)-INTERVAL 1 SECOND WHERE id=?`, credential.ID)
	require.NoError(t, err)
	_, err = st.AuthenticateServiceCredential(ctx, token)
	assert.ErrorIs(t, err, store.ErrNotFound)
	listed, err := st.ListServiceCredentials(ctx, workspace.GetId())
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.NotNil(t, listed[0].ExpiresAt, "expired credentials remain visible to the owner")
}
