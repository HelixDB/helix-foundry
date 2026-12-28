package keyvault

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
)

// fakeVault is Key Vault in memory: each secret's versions, newest last,
// all created in the same second (Key Vault's resolution), so their order
// falls to their ids.
type fakeVault struct {
	secrets map[string][]fakeVersion
	err     error
	// before runs before each Set: another start storing first.
	before func()
	sets   int
}

type fakeVersion struct {
	Version
	value string
}

var created = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

func (f *fakeVault) Get(_ context.Context, name, version string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	versions := f.secrets[name]
	if len(versions) == 0 {
		return "", &azcore.ResponseError{ErrorCode: "SecretNotFound", StatusCode: http.StatusNotFound}
	}
	if version == "" {
		return versions[len(versions)-1].value, nil
	}
	for _, v := range versions {
		if v.ID == version {
			return v.value, nil
		}
	}
	return "", &azcore.ResponseError{ErrorCode: "SecretNotFound", StatusCode: http.StatusNotFound}
}

func (f *fakeVault) Set(_ context.Context, name, value string) error {
	if f.before != nil {
		before := f.before
		f.before = nil
		before()
	}
	f.sets++
	// Ids that sort against the order they were made in: the oldest wins by
	// its creation time first.
	id := fmt.Sprintf("v%03d", 999-len(f.secrets[name]))
	f.secrets[name] = append(f.secrets[name], fakeVersion{Version{ID: id, Created: created.Add(time.Duration(len(f.secrets[name])) * time.Second), Enabled: true}, value})
	return nil
}

func (f *fakeVault) Versions(_ context.Context, name string) ([]Version, error) {
	var out []Version
	for _, v := range f.secrets[name] {
		out = append(out, v.Version)
	}
	return out, nil
}

func newFake() *fakeVault { return &fakeVault{secrets: map[string][]fakeVersion{}} }

func counter() func() (string, error) {
	n := 0
	return func() (string, error) { n++; return fmt.Sprintf("key-%d", n), nil }
}

func TestGet(t *testing.T) {
	f := newFake()
	s := Secrets{API: f}
	if v, err := s.Get(context.Background(), "oidc"); err != nil || v != "" {
		t.Fatalf("missing = %q, %v", v, err)
	}
	f.secrets["oidc"] = []fakeVersion{{Version{ID: "a", Enabled: true}, "  from-the-customer\n"}}
	if v, err := s.Get(context.Background(), "oidc"); err != nil || v != "from-the-customer" {
		t.Fatalf("got %q, %v", v, err)
	}
	f.err = &azcore.ResponseError{ErrorCode: "Forbidden", StatusCode: http.StatusForbidden}
	if _, err := s.Get(context.Background(), "oidc"); err == nil {
		t.Fatal("a refused read read as no secret")
	}
}

// The first start makes and stores the key; every later start reads it.
func TestGetOrMakeStoresOnce(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := Secrets{API: f}
	gen := counter()
	first, err := s.GetOrMake(ctx, "connector-key", gen)
	if err != nil || first != "key-1" {
		t.Fatalf("first = %q, %v", first, err)
	}
	again, err := s.GetOrMake(ctx, "connector-key", gen)
	if err != nil || again != first || f.sets != 1 {
		t.Fatalf("again = %q, %v; %d stores", again, err, f.sets)
	}
}

// Another start stored its key between this start's read and its store:
// both keep the one stored first, and it is made current again, so later
// starts read it too.
func TestGetOrMakeRace(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := Secrets{API: f}
	f.before = func() {
		if err := f.Set(ctx, "connector-key", "theirs"); err != nil {
			t.Fatal(err)
		}
	}
	mine, err := s.GetOrMake(ctx, "connector-key", func() (string, error) { return "mine", nil })
	if err != nil || mine != "theirs" {
		t.Fatalf("kept %q, %v; want the first stored, theirs", mine, err)
	}
	if current, _ := s.Get(ctx, "connector-key"); current != "theirs" {
		t.Fatalf("current = %q", current)
	}
	// The other start, done before, read its own: the same.
	if theirs, _ := s.first(ctx, "connector-key"); theirs != "theirs" {
		t.Fatalf("first = %q", theirs)
	}
}

// A disabled version, or one holding nothing, is never the key.
func TestFirstSkipsDisabledAndEmpty(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	f.secrets["k"] = []fakeVersion{
		{Version{ID: "a", Created: created, Enabled: false}, "disabled"},
		{Version{ID: "b", Created: created.Add(time.Second), Enabled: true}, " "},
		{Version{ID: "c", Created: created.Add(2 * time.Second), Enabled: true}, "kept"},
		{Version{ID: "d", Created: created.Add(3 * time.Second), Enabled: true}, "later"},
	}
	if v, err := (Secrets{API: f}).first(ctx, "k"); err != nil || v != "kept" {
		t.Fatalf("first = %q, %v", v, err)
	}
	f.secrets["none"] = []fakeVersion{{Version{ID: "a", Enabled: false}, "x"}}
	if _, err := (Secrets{API: f}).first(ctx, "none"); err == nil {
		t.Fatal("a secret with no enabled value had a first")
	}
}

func TestGetOrMakeFailsOnGenerate(t *testing.T) {
	f := newFake()
	_, err := Secrets{API: f}.GetOrMake(context.Background(), "k", func() (string, error) { return "", errors.New("no randomness") })
	if err == nil || f.sets != 0 {
		t.Fatalf("err %v, %d stores", err, f.sets)
	}
}
