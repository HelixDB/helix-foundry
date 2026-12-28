package awssecrets

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
)

// fakeAPI is Secrets Manager in memory: values by id; a put with a token
// already used for another value is refused, as AWS refuses it.
type fakeAPI struct {
	values map[string]string
	tokens map[string]string
	reads  int
	err    error
	// before runs before each put: another start storing first.
	before func()
}

func (f *fakeAPI) GetSecretValue(_ context.Context, in *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	f.reads++
	if f.err != nil {
		return nil, f.err
	}
	v, ok := f.values[aws.ToString(in.SecretId)]
	if !ok {
		return nil, &types.ResourceNotFoundException{Message: aws.String("no AWSCURRENT")}
	}
	return &secretsmanager.GetSecretValueOutput{SecretString: aws.String(v)}, nil
}

func (f *fakeAPI) PutSecretValue(_ context.Context, in *secretsmanager.PutSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.PutSecretValueOutput, error) {
	if f.before != nil {
		f.before()
	}
	id, token, value := aws.ToString(in.SecretId), aws.ToString(in.ClientRequestToken), aws.ToString(in.SecretString)
	if prior, ok := f.tokens[id+"/"+token]; ok && prior != value {
		return nil, &types.ResourceExistsException{Message: aws.String("token used")}
	}
	f.tokens[id+"/"+token] = value
	f.values[id] = value
	return &secretsmanager.PutSecretValueOutput{}, nil
}

func newFake() *fakeAPI { return &fakeAPI{values: map[string]string{}, tokens: map[string]string{}} }

func TestGet(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	f.values["set"] = "  value \n"
	s := Secrets{API: f}
	if v, err := s.Get(ctx, "set"); err != nil || v != "value" {
		t.Fatalf("set = %q, %v", v, err)
	}
	// A secret with no value yet reads as none.
	if v, err := s.Get(ctx, "empty"); err != nil || v != "" {
		t.Fatalf("empty = %q, %v", v, err)
	}
	f.err = errors.New("denied")
	if _, err := s.Get(ctx, "set"); err == nil {
		t.Fatal("an error read as a value")
	}
}

// GetOrMake stores a value once: a second call reads it, and a start that
// stored first wins.
func TestGetOrMake(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := Secrets{API: f}
	n := 0
	generate := func() (string, error) { n++; return []string{"", "first", "second"}[n], nil }
	v, err := s.GetOrMake(ctx, "key", generate)
	if err != nil || v != "first" {
		t.Fatalf("made = %q, %v", v, err)
	}
	if v, err := s.GetOrMake(ctx, "key", generate); err != nil || v != "first" || n != 1 {
		t.Fatalf("again = %q, %v (made %d)", v, err, n)
	}

	// Another start stores its value between our read and our put: ours is
	// refused, and we read theirs.
	g := newFake()
	g.before = func() {
		g.before = nil
		g.tokens["race/"+firstValue] = "theirs"
		g.values["race"] = "theirs"
	}
	v, err = (Secrets{API: g}).GetOrMake(ctx, "race", func() (string, error) { return "ours", nil })
	if err != nil || v != "theirs" {
		t.Fatalf("race = %q, %v", v, err)
	}
}

func TestDBCredentials(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	f.values["db"] = `{"username":"admin","password":"one"}`
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	d := &DBCredentials{Secrets: Secrets{API: f}, ID: "db", TTL: 5 * time.Minute, Now: func() time.Time { return now }}
	if u, p, err := d.Get(ctx, false); err != nil || u != "admin" || p != "one" {
		t.Fatalf("first = %q %q %v", u, p, err)
	}
	f.values["db"] = `{"username":"admin","password":"two"}`
	// Within the TTL the cached password; fresh, or past the TTL, the new one.
	if _, p, _ := d.Get(ctx, false); p != "one" || f.reads != 1 {
		t.Fatalf("cached = %q (%d reads)", p, f.reads)
	}
	if _, p, _ := d.Get(ctx, true); p != "two" {
		t.Fatalf("fresh = %q", p)
	}
	f.values["db"] = `{"username":"admin","password":"three"}`
	now = now.Add(6 * time.Minute)
	if _, p, _ := d.Get(ctx, false); p != "three" {
		t.Fatalf("stale = %q", p)
	}
	f.values["db"] = `not json`
	if _, _, err := d.Get(ctx, true); err == nil {
		t.Fatal("read a password from no JSON")
	}
}
