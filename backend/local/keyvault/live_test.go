package keyvault

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"
)

// A real vault, as whoever runs the test (the Azure CLI's sign-in): the
// connector key is made once, and read back the same by a second start.
// Set FOUNDRY_TEST_KEY_VAULT_URL (https://<vault>.vault.azure.net) to a
// vault where that identity has Key Vault Secrets Officer; the secret it
// makes is deleted after.
func TestLiveKeyVault(t *testing.T) {
	vaultURL := os.Getenv("FOUNDRY_TEST_KEY_VAULT_URL")
	if vaultURL == "" {
		t.Skip("no test vault: set FOUNDRY_TEST_KEY_VAULT_URL")
	}
	ctx := context.Background()
	cred, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(vaultURL, cred)
	if err != nil {
		t.Fatal(err)
	}
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	name := "foundry-live-test-" + hex.EncodeToString(suffix)
	t.Cleanup(func() {
		c, err := azsecrets.NewClient(vaultURL, cred, nil)
		if err == nil {
			_, err = c.DeleteSecret(context.Background(), name, nil)
		}
		if err != nil {
			t.Logf("delete %s: %v", name, err)
		}
	})

	if v, err := s.Get(ctx, name); err != nil || v != "" {
		t.Fatalf("before = %q, %v", v, err)
	}
	made := 0
	generate := func() (string, error) { made++; return "made-" + hex.EncodeToString(suffix), nil }
	first, err := s.GetOrMake(ctx, name, generate)
	if err != nil || first != "made-"+hex.EncodeToString(suffix) {
		t.Fatalf("first = %q, %v", first, err)
	}
	again, err := s.GetOrMake(ctx, name, generate)
	if err != nil || again != first || made != 1 {
		t.Fatalf("again = %q, %v; made %d", again, err, made)
	}
	versions, err := s.API.Versions(ctx, name)
	if err != nil || len(versions) != 1 || versions[0].Created.IsZero() || !versions[0].Enabled {
		t.Fatalf("versions = %+v, %v", versions, err)
	}
}
