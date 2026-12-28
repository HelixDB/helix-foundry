package azureblob

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/helixdb/helix-foundry/backend/data/document"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// memBlobs is a container in memory, answering as Blob answers.
type memBlobs struct {
	mu        sync.Mutex
	container string
	blobs     map[string]memBlob
	// refuse fails deleting these keys.
	refuse map[string]error
	// streamed are the keys put in blocks.
	streamed []string
	// signs are the SAS asked for.
	signs []string
}

type memBlob struct {
	data                  []byte
	contentType, encoding *string
}

func newMem(container string) *memBlobs {
	return &memBlobs{container: container, blobs: map[string]memBlob{}, refuse: map[string]error{}}
}

func blobErr(code bloberror.Code, status int) error {
	return &azcore.ResponseError{ErrorCode: string(code), StatusCode: status}
}

func (m *memBlobs) name() string { return m.container }

func (m *memBlobs) store(key string, body io.Reader, h blob.HTTPHeaders, ifAbsent bool) error {
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, taken := m.blobs[key]; taken && ifAbsent {
		return blobErr(bloberror.BlobAlreadyExists, http.StatusConflict)
	}
	m.blobs[key] = memBlob{data: data, contentType: h.BlobContentType, encoding: h.BlobContentEncoding}
	return nil
}

func (m *memBlobs) put(_ context.Context, key string, body io.ReadSeeker, h blob.HTTPHeaders, ifAbsent bool) error {
	return m.store(key, body, h, ifAbsent)
}

func (m *memBlobs) putStream(_ context.Context, key string, body io.Reader, h blob.HTTPHeaders, ifAbsent bool) error {
	m.mu.Lock()
	m.streamed = append(m.streamed, key)
	m.mu.Unlock()
	return m.store(key, body, h, ifAbsent)
}

func (m *memBlobs) get(_ context.Context, key string, r blob.HTTPRange) (io.ReadCloser, *string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.blobs[key]
	if !ok {
		return nil, nil, blobErr(bloberror.BlobNotFound, http.StatusNotFound)
	}
	data := b.data
	if r.Offset > 0 || r.Count > 0 {
		end := int64(len(data))
		if r.Count > 0 {
			end = min(end, r.Offset+r.Count)
		}
		data = data[r.Offset:end]
	}
	return io.NopCloser(bytes.NewReader(data)), b.contentType, nil
}

func (m *memBlobs) size(_ context.Context, key string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.blobs[key]
	if !ok {
		return 0, blobErr(bloberror.BlobNotFound, http.StatusNotFound)
	}
	return int64(len(b.data)), nil
}

func (m *memBlobs) delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.refuse[key]; err != nil {
		return err
	}
	if _, ok := m.blobs[key]; !ok {
		return blobErr(bloberror.BlobNotFound, http.StatusNotFound)
	}
	delete(m.blobs, key)
	return nil
}

// list pages by key: the marker is the last key of the page before.
func (m *memBlobs) list(_ context.Context, prefix, marker string, max int32) ([]string, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var keys []string
	for k := range m.blobs {
		if strings.HasPrefix(k, prefix) && k > marker {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	if len(keys) > int(max) {
		return keys[:max], keys[max-1], nil
	}
	return keys, "", nil
}

func (m *memBlobs) sign(_ context.Context, key, permissions string, start, expiry time.Time) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.signs = append(m.signs, permissions)
	return fmt.Sprintf("https://acct.blob.core.windows.net/%s/%s?sp=%s&st=%s&se=%s", m.container, key, permissions,
		start.UTC().Format(time.RFC3339), expiry.UTC().Format(time.RFC3339)), nil
}

var clock = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

func newTestClient() (*Client, *memBlobs) {
	mem := newMem("foundry-data")
	return &Client{blobs: mem, now: func() time.Time { return clock }}, mem
}

// The snapshot store reads Blob as it reads S3: a snapshot goes up and comes
// back with its type and encoding, its tail by a ranged read, a missing one
// is ErrMissing, and deleting a folder deletes every page of it.
func TestSnapshotsOnBlob(t *testing.T) {
	ctx := context.Background()
	c, mem := newTestClient()
	snaps := snapshot.NewS3(c.Store().API, "foundry-data")

	body := []byte("0123456789abcdef")
	if err := snaps.Put(ctx, "ws/a/t/1.jsonl.gz", bytes.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	got := mem.blobs["ws/a/t/1.jsonl.gz"]
	if !bytes.Equal(got.data, body) || aws.ToString(got.contentType) != "application/x-ndjson" || aws.ToString(got.encoding) != "gzip" {
		t.Fatalf("stored %q as %q, %q", got.data, aws.ToString(got.contentType), aws.ToString(got.encoding))
	}
	r, err := snaps.Open(ctx, "ws/a/t/1.jsonl.gz")
	if err != nil {
		t.Fatal(err)
	}
	if read, _ := io.ReadAll(r); !bytes.Equal(read, body) {
		t.Fatalf("read %q", read)
	}
	for n, want := range map[int64]string{4: "cdef", 16: string(body), 40: string(body)} {
		if tail, err := snaps.Tail(ctx, "ws/a/t/1.jsonl.gz", n); err != nil || string(tail) != want {
			t.Fatalf("tail %d = %q, %v; want %q", n, tail, err, want)
		}
	}
	if _, err := snaps.Open(ctx, "ws/a/t/none.jsonl.gz"); !errors.Is(err, snapshot.ErrMissing) {
		t.Fatalf("missing = %v", err)
	}
	if _, err := snaps.Tail(ctx, "ws/a/t/none.jsonl.gz", 4); !errors.Is(err, snapshot.ErrMissing) {
		t.Fatalf("missing tail = %v", err)
	}
	// Deleting what isn't there is no error, as on S3.
	if err := snaps.Delete(ctx, "ws/a/t/none.jsonl.gz"); err != nil {
		t.Fatal(err)
	}

	// 2,500 keys under the folder: three pages, each one DeleteObjects.
	for i := range 2500 {
		mem.blobs[fmt.Sprintf("ws/b/c/%04d", i)] = memBlob{}
	}
	mem.blobs["ws/bc/kept"] = memBlob{}
	if err := snaps.DeletePrefix(ctx, "ws/b/"); err != nil {
		t.Fatal(err)
	}
	if len(mem.blobs) != 2 {
		t.Fatalf("%d blobs left, want ws/a/t/1 and ws/bc/kept", len(mem.blobs))
	}
}

// A refused delete is one of DeleteObjects' errors, as S3 reports it, and
// the rest of the page is deleted.
func TestDeleteObjectsReportsRefusals(t *testing.T) {
	ctx := context.Background()
	c, mem := newTestClient()
	mem.blobs["a"], mem.blobs["b"], mem.blobs["c"] = memBlob{}, memBlob{}, memBlob{}
	mem.refuse["b"] = blobErr(bloberror.AuthorizationPermissionMismatch, http.StatusForbidden)
	out, err := c.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String("foundry-data"), Delete: &s3types.Delete{
		Objects: []s3types.ObjectIdentifier{{Key: aws.String("a")}, {Key: aws.String("b")}, {Key: aws.String("c")}, {Key: aws.String("gone")}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Errors) != 1 || aws.ToString(out.Errors[0].Key) != "b" || aws.ToString(out.Errors[0].Code) != "AuthorizationPermissionMismatch" {
		t.Fatalf("errors = %+v", out.Errors)
	}
	if len(out.Deleted) != 3 {
		t.Fatalf("deleted = %+v", out.Deleted)
	}
	if _, ok := mem.blobs["b"]; !ok || len(mem.blobs) != 1 {
		t.Fatalf("left %v", mem.blobs)
	}
}

// The document store reads Blob as it reads S3: a presigned PUT is a SAS the
// browser sends with x-ms-blob-type and the declared type; completing reads
// the bytes back and refuses what differs from the declared; PutOnce keeps
// what is there; listing pages through everything under a prefix.
func TestDocumentsOnBlob(t *testing.T) {
	ctx := context.Background()
	c, mem := newTestClient()
	docs := document.On(c.Store(), "foundry-data")

	body := []byte("# Renewal terms\n")
	sum := sha256.Sum256(body)
	declared := document.Declared{Size: int64(len(body)), MediaType: model.FoundryMediaMarkdown, SHA256: hex.EncodeToString(sum[:])}
	key := document.Key("ws1", "doc1")
	up, err := docs.PresignPut(ctx, key, declared, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if up.Method != http.MethodPut || !strings.HasPrefix(up.URL, "https://acct.blob.core.windows.net/foundry-data/ws/ws1/documents/doc1/original?") {
		t.Fatalf("upload %s %s", up.Method, up.URL)
	}
	want := map[string]string{"X-Ms-Blob-Type": "BlockBlob", "Content-Type": "text/markdown"}
	if fmt.Sprint(up.Headers) != fmt.Sprint(want) {
		t.Fatalf("headers = %v, want %v", up.Headers, want)
	}
	if !strings.Contains(up.URL, "sp=cw") || !strings.Contains(up.URL, "se=2026-12-22T10:10:00Z") || !strings.Contains(up.URL, "st=2026-12-22T09:55:00Z") {
		t.Fatalf("SAS %s: want create and write, from 5 minutes back to 10 minutes on", up.URL)
	}

	if err := docs.Verify(ctx, key, declared); !errors.Is(err, document.ErrMissing) {
		t.Fatalf("before the PUT = %v", err)
	}
	// The browser's PUT: Blob stores the type it was sent.
	mem.blobs[key] = memBlob{data: body, contentType: aws.String("text/markdown")}
	if err := docs.Verify(ctx, key, declared); err != nil {
		t.Fatal(err)
	}
	mem.blobs[key] = memBlob{data: append(body, '!'), contentType: aws.String("text/markdown")}
	if err := docs.Verify(ctx, key, declared); !errors.Is(err, document.ErrMismatch) {
		t.Fatalf("longer = %v", err)
	}
	mem.blobs[key] = memBlob{data: body, contentType: aws.String("text/plain")}
	if err := docs.Verify(ctx, key, declared); !errors.Is(err, document.ErrMismatch) {
		t.Fatalf("other type = %v", err)
	}

	read := document.TextKey("ws1", "doc1", "text", "abc")
	if err := docs.PutOnce(ctx, read, "text/plain", strings.NewReader("first")); err != nil {
		t.Fatal(err)
	}
	if err := docs.PutOnce(ctx, read, "text/plain", strings.NewReader("second")); err != nil {
		t.Fatalf("a second PutOnce = %v, want none", err)
	}
	if got := string(mem.blobs[read].data); got != "first" {
		t.Fatalf("PutOnce replaced the first write: %q", got)
	}

	if err := docs.PutArtifact(ctx, document.ArtifactPrefix("ws1", "doc1")+"a.json.gz", []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	if raw, err := docs.OpenArtifact(ctx, document.ArtifactPrefix("ws1", "doc1")+"a.json.gz"); err != nil || string(raw) != `{"a":1}` {
		t.Fatalf("artifact = %s, %v", raw, err)
	}

	for i := range 1200 {
		mem.blobs[fmt.Sprintf("%sextractions/%04d.json.gz", document.Prefix("ws1", "doc1"), i)] = memBlob{}
	}
	keys, err := docs.List(ctx, document.Prefix("ws1", "doc1"))
	if err != nil || len(keys) != 1203 {
		t.Fatalf("listed %d, %v", len(keys), err)
	}
	if err := docs.DeletePrefix(ctx, document.Prefix("ws1", "doc1")); err != nil || len(mem.blobs) != 0 {
		t.Fatalf("left %d, %v", len(mem.blobs), err)
	}
}

// A body that can't seek, or one read partway, goes up in blocks; a
// seekable one from its start in one request.
func TestPutChoosesHowToSend(t *testing.T) {
	ctx := context.Background()
	c, mem := newTestClient()
	put := func(key string, body io.Reader) {
		t.Helper()
		if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("foundry-data"), Key: aws.String(key), Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	put("seekable", strings.NewReader("abc"))
	put("stream", io.MultiReader(strings.NewReader("abc")))
	partway := strings.NewReader("abcdef")
	_, _ = partway.Seek(3, io.SeekStart)
	put("partway", partway)
	put("empty", nil)
	if !slices.Equal(mem.streamed, []string{"stream", "partway"}) {
		t.Fatalf("streamed %v", mem.streamed)
	}
	if got := string(mem.blobs["partway"].data); got != "def" {
		t.Fatalf("partway stored %q", got)
	}
}

// Every call is of the one container, and a put's IfNoneMatch is "*" or
// nothing: Foundry asks nothing else.
func TestRefusesWhatBlobCantAnswer(t *testing.T) {
	ctx := context.Background()
	c, _ := newTestClient()
	if _, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("other"), Key: aws.String("k")}); err == nil {
		t.Fatal("another bucket was read")
	}
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("foundry-data"), Key: aws.String("k"), IfNoneMatch: aws.String(`"etag"`)}); err == nil {
		t.Fatal("an IfNoneMatch of an ETag was taken")
	}
	if _, err := c.PresignPutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("foundry-data"), Key: aws.String("k")},
		s3.WithPresignExpires(8*24*time.Hour)); err == nil {
		t.Fatal("a SAS longer than a user delegation key lives was signed")
	}
}

func TestParseRange(t *testing.T) {
	for raw, want := range map[string]struct {
		r      blob.HTTPRange
		suffix int64
	}{
		"":            {},
		"bytes=0-9":   {r: blob.HTTPRange{Offset: 0, Count: 10}},
		"bytes=5-5":   {r: blob.HTTPRange{Offset: 5, Count: 1}},
		"bytes=100-":  {r: blob.HTTPRange{Offset: 100}},
		"bytes=-4096": {suffix: 4096},
	} {
		r, suffix, err := parseRange(raw)
		if err != nil || r != want.r || suffix != want.suffix {
			t.Errorf("%q = %+v, %d, %v", raw, r, suffix, err)
		}
	}
	for _, raw := range []string{"bytes=-0", "bytes=9-5", "bytes=0-1,4-5", "items=0-1", "bytes=a-b", "bytes=5"} {
		if _, _, err := parseRange(raw); err == nil {
			t.Errorf("%q was taken", raw)
		}
	}
}

// A user delegation key is asked for once and kept while it outlives the
// SAS signed with it.
func TestDelegationKeyIsKept(t *testing.T) {
	var d delegationKey[int]
	asked := 0
	fetch := func(time.Time) (int, error) { asked++; return asked, nil }
	day := clock.Add(24 * time.Hour)
	for range 3 {
		if k, err := d.get(clock.Add(time.Hour), day, fetch); err != nil || k != 1 {
			t.Fatalf("key = %d, %v", k, err)
		}
	}
	if k, _ := d.get(day.Add(time.Minute), day.Add(time.Hour), fetch); k != 2 || asked != 2 {
		t.Fatalf("a SAS past the key's life kept it: key %d, asked %d", k, asked)
	}
	failing := func(time.Time) (int, error) { return 0, errors.New("forbidden") }
	if _, err := d.get(day.Add(2*time.Hour), day.Add(3*time.Hour), failing); err == nil {
		t.Fatal("a failed fetch was taken")
	}
}
