// Package azureblob is Foundry's bucket on Azure Blob Storage: one container
// of a storage account, which an install on Azure keeps its snapshots, event
// batches and documents in (foundry.sync.data_bucket names the container). It
// makes the S3 calls Foundry makes of its bucket (objectstore.API) on Blob,
// with S3's answers, so the snapshot and document stores read it as they read
// S3:
//
//   - a missing blob is S3's NoSuchKey, and deleting one is no error;
//   - a put with IfNoneMatch "*" of a key that is taken is S3's
//     PreconditionFailed;
//   - a range of the last n bytes ("bytes=-n"), which Blob doesn't take, reads
//     the blob's size first;
//   - a listing pages by Blob's marker, at most 1,000 keys a page, so a page
//     is one DeleteObjects;
//   - a presigned PUT is a user delegation SAS of that one blob, which may
//     create or write it until the PUT's expiry, sent over HTTPS with
//     x-ms-blob-type: BlockBlob and the declared Content-Type.
//
// A SAS can't sign a body's length or SHA-256 as S3's presigned PUT does:
// completing an upload reads the blob back and checks both
// (document.Store.Verify), and a blob that differs is refused there.
//
// It signs in as a Microsoft Entra identity (the pod's AKS workload identity,
// through azidentity's default credential), which needs Storage Blob Data
// Contributor on the container: that role also makes the user delegation
// keys the SAS are signed with. The storage account's CORS must let the
// site's origin PUT with the content-type and x-ms-blob-type headers.
package azureblob

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"golang.org/x/sync/errgroup"

	"github.com/helixdb/helix-foundry/backend/internal/objectstore"
)

const (
	// pageKeys is the most keys a listing returns when the call asks for
	// none: S3's own, and the most one DeleteObjects takes.
	pageKeys = 1000
	// maxPageKeys is the most Blob lists in one page.
	maxPageKeys = 5000
	// singlePut is the largest seekable body sent as one Put Blob; a larger
	// one, or any body that can't seek, goes up in blocks.
	singlePut = 256 << 20
	// deletes is how many blobs one DeleteObjects deletes at once.
	deletes = 16
	// defaultExpiry is a presigned PUT's life when the call names none, as S3
	// presigns.
	defaultExpiry = 15 * time.Minute
	// maxExpiry is the longest a user delegation key, and so a SAS signed
	// with it, may live.
	maxExpiry = 7 * 24 * time.Hour
)

// blobs is the container, as Client calls it; container is the SDK's
// (containerBlobs), and tests hold one in memory.
type blobs interface {
	// name is the container's.
	name() string
	// put stores body (size bytes) under key as one request; putStream
	// stores a body of unknown size in blocks. With ifAbsent, a key that is
	// taken fails with Blob's BlobAlreadyExists or ConditionNotMet.
	put(ctx context.Context, key string, body io.ReadSeeker, headers blob.HTTPHeaders, ifAbsent bool) error
	putStream(ctx context.Context, key string, body io.Reader, headers blob.HTTPHeaders, ifAbsent bool) error
	// get reads the blob, only r of it when r is set, with its content type.
	get(ctx context.Context, key string, r blob.HTTPRange) (io.ReadCloser, *string, error)
	// size is the blob's length.
	size(ctx context.Context, key string) (int64, error)
	delete(ctx context.Context, key string) error
	// list is up to max keys under prefix after marker, and the marker of
	// the next page ("" after the last).
	list(ctx context.Context, prefix, marker string, max int32) ([]string, string, error)
	// sign is the URL of the blob under key with a SAS of permissions, good
	// from start until expiry.
	sign(ctx context.Context, key, permissions string, start, expiry time.Time) (string, error)
}

// Client makes Foundry's bucket calls on one container.
type Client struct {
	blobs blobs
	now   func() time.Time
}

var (
	_ objectstore.API       = (*Client)(nil)
	_ objectstore.Presigner = (*Client)(nil)
)

// New is the container named container of the storage account at
// accountURL (https://<account>.blob.core.windows.net), reached as cred.
func New(accountURL, container string, cred azcore.TokenCredential) (*Client, error) {
	c, err := newContainerBlobs(accountURL, container, cred)
	if err != nil {
		return nil, err
	}
	return &Client{blobs: c, now: time.Now}, nil
}

// Store is the client as the bucket Foundry's workers and API are given.
func (c *Client) Store() *objectstore.Store { return &objectstore.Store{API: c, Presigner: c} }

// key is in's key, refusing a bucket other than the container: Foundry has
// one bucket, and an install on Azure names its container as it.
func (c *Client) key(bucket, key *string) (string, error) {
	if b := aws.ToString(bucket); b != c.blobs.name() {
		return "", fmt.Errorf("azure blob: bucket %q is not the container %q", b, c.blobs.name())
	}
	k := aws.ToString(key)
	if k == "" {
		return "", errors.New("azure blob: no key")
	}
	return k, nil
}

// PutObject stores in.Body under in.Key with its content type and encoding.
// IfNoneMatch "*" stores it only while the key is free, else answers S3's
// PreconditionFailed; any other IfNoneMatch is refused.
func (c *Client) PutObject(ctx context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	key, err := c.key(in.Bucket, in.Key)
	if err != nil {
		return nil, err
	}
	ifAbsent := false
	switch m := aws.ToString(in.IfNoneMatch); m {
	case "":
	case "*":
		ifAbsent = true
	default:
		return nil, fmt.Errorf("azure blob: put %s: IfNoneMatch %q is not supported, only \"*\"", key, m)
	}
	headers := blob.HTTPHeaders{BlobContentType: in.ContentType, BlobContentEncoding: in.ContentEncoding}
	body := in.Body
	if body == nil {
		body = bytes.NewReader(nil)
	}
	// One request sends a seekable body read from its start; the SDK takes
	// no other. Any other body, one that says it seeks but can't (a pipe)
	// included, goes up in blocks as it reads.
	seeker, ok := body.(io.ReadSeeker)
	if ok {
		at, size, err := position(seeker)
		ok = err == nil && at == 0 && size <= singlePut
	}
	if ok {
		err = c.blobs.put(ctx, key, seeker, headers, ifAbsent)
	} else {
		err = c.blobs.putStream(ctx, key, body, headers, ifAbsent)
	}
	if ifAbsent && bloberror.HasCode(err, bloberror.BlobAlreadyExists, bloberror.ConditionNotMet) {
		return nil, &smithy.GenericAPIError{Code: "PreconditionFailed", Message: "the key is taken: " + err.Error()}
	}
	if err != nil {
		return nil, err
	}
	return &s3.PutObjectOutput{}, nil
}

// position is where s is and how long it is, leaving it where it is.
func position(s io.ReadSeeker) (at, size int64, err error) {
	if at, err = s.Seek(0, io.SeekCurrent); err != nil {
		return 0, 0, err
	}
	if size, err = s.Seek(0, io.SeekEnd); err != nil {
		return 0, 0, err
	}
	if _, err := s.Seek(at, io.SeekStart); err != nil {
		return 0, 0, err
	}
	return at, size, nil
}

// GetObject reads the blob under in.Key, only in.Range of it when set
// (bytes=a-b, bytes=a- or bytes=-n), with its content type: S3's NoSuchKey
// when there is none.
func (c *Client) GetObject(ctx context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	key, err := c.key(in.Bucket, in.Key)
	if err != nil {
		return nil, err
	}
	r, suffix, err := parseRange(aws.ToString(in.Range))
	if err != nil {
		return nil, fmt.Errorf("azure blob: get %s: %w", key, err)
	}
	if suffix > 0 {
		size, err := c.blobs.size(ctx, key)
		if err != nil {
			return nil, missing(key, err)
		}
		// The whole of a blob no longer than n, as S3 answers.
		if size > suffix {
			r = blob.HTTPRange{Offset: size - suffix, Count: suffix}
		}
	}
	body, contentType, err := c.blobs.get(ctx, key, r)
	if err != nil {
		return nil, missing(key, err)
	}
	return &s3.GetObjectOutput{Body: body, ContentType: contentType}, nil
}

// missing is S3's NoSuchKey for Blob's BlobNotFound, err otherwise.
func missing(key string, err error) error {
	if bloberror.HasCode(err, bloberror.BlobNotFound) {
		return &s3types.NoSuchKey{Message: aws.String("no blob " + key)}
	}
	return err
}

// parseRange reads an HTTP byte range as S3 takes it: one range, of bytes a
// to b, from a to the end, or (suffix) the last n.
func parseRange(raw string) (r blob.HTTPRange, suffix int64, err error) {
	if raw == "" {
		return blob.HTTPRange{}, 0, nil
	}
	spec, ok := strings.CutPrefix(raw, "bytes=")
	first, last, dash := strings.Cut(spec, "-")
	if !ok || !dash || strings.Contains(spec, ",") {
		return blob.HTTPRange{}, 0, fmt.Errorf("range %q is not one byte range", raw)
	}
	if first == "" {
		n, err := strconv.ParseInt(last, 10, 64)
		if err != nil || n <= 0 {
			return blob.HTTPRange{}, 0, fmt.Errorf("range %q is not the last n bytes", raw)
		}
		return blob.HTTPRange{}, n, nil
	}
	from, err := strconv.ParseInt(first, 10, 64)
	if err != nil || from < 0 {
		return blob.HTTPRange{}, 0, fmt.Errorf("range %q has no start", raw)
	}
	if last == "" {
		return blob.HTTPRange{Offset: from}, 0, nil
	}
	to, err := strconv.ParseInt(last, 10, 64)
	if err != nil || to < from {
		return blob.HTTPRange{}, 0, fmt.Errorf("range %q ends before it starts", raw)
	}
	return blob.HTTPRange{Offset: from, Count: to - from + 1}, 0, nil
}

// DeleteObject deletes the blob under in.Key; a missing one is no error, as
// S3 answers.
func (c *Client) DeleteObject(ctx context.Context, in *s3.DeleteObjectInput, _ ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	key, err := c.key(in.Bucket, in.Key)
	if err != nil {
		return nil, err
	}
	if err := c.blobs.delete(ctx, key); err != nil && !bloberror.HasCode(err, bloberror.BlobNotFound) {
		return nil, err
	}
	return &s3.DeleteObjectOutput{}, nil
}

// ListObjectsV2 lists one page of the keys under in.Prefix: in.MaxKeys of
// them (1,000 when unset, at most 5,000), after in.ContinuationToken.
func (c *Client) ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	if b := aws.ToString(in.Bucket); b != c.blobs.name() {
		return nil, fmt.Errorf("azure blob: bucket %q is not the container %q", b, c.blobs.name())
	}
	max := int32(pageKeys)
	if m := aws.ToInt32(in.MaxKeys); m > 0 {
		max = min(m, maxPageKeys)
	}
	keys, next, err := c.blobs.list(ctx, aws.ToString(in.Prefix), aws.ToString(in.ContinuationToken), max)
	if err != nil {
		return nil, err
	}
	out := &s3.ListObjectsV2Output{
		Name: in.Bucket, Prefix: in.Prefix, MaxKeys: aws.Int32(max), KeyCount: aws.Int32(int32(len(keys))),
		ContinuationToken: in.ContinuationToken, IsTruncated: aws.Bool(next != ""),
	}
	if next != "" {
		out.NextContinuationToken = aws.String(next)
	}
	for _, k := range keys {
		out.Contents = append(out.Contents, s3types.Object{Key: aws.String(k)})
	}
	return out, nil
}

// DeleteObjects deletes each listed blob, deletes at a time. Each refusal is
// one of the answer's Errors, as S3 answers it, and the call succeeds; a
// missing blob is deleted. Without Quiet, the answer lists the deleted keys.
func (c *Client) DeleteObjects(ctx context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	if b := aws.ToString(in.Bucket); b != c.blobs.name() {
		return nil, fmt.Errorf("azure blob: bucket %q is not the container %q", b, c.blobs.name())
	}
	if in.Delete == nil {
		return nil, errors.New("azure blob: delete names no keys")
	}
	objects := in.Delete.Objects
	refused := make([]error, len(objects))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(deletes)
	for i, o := range objects {
		g.Go(func() error {
			if err := c.blobs.delete(gctx, aws.ToString(o.Key)); err != nil && !bloberror.HasCode(err, bloberror.BlobNotFound) {
				refused[i] = err
			}
			return nil
		})
	}
	_ = g.Wait() // each delete records its own refusal
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := &s3.DeleteObjectsOutput{}
	for i, o := range objects {
		if err := refused[i]; err != nil {
			out.Errors = append(out.Errors, s3types.Error{Key: o.Key, Code: aws.String(errorCode(err)), Message: aws.String(err.Error())})
		} else if !aws.ToBool(in.Delete.Quiet) {
			out.Deleted = append(out.Deleted, s3types.DeletedObject{Key: o.Key})
		}
	}
	return out, nil
}

// errorCode is the Blob error code of err, or "InternalError".
func errorCode(err error) string {
	var re *azcore.ResponseError
	if errors.As(err, &re) && re.ErrorCode != "" {
		return re.ErrorCode
	}
	return "InternalError"
}

// PresignPutObject signs a PUT of in.Key: a user delegation SAS that may
// create or write that blob, over HTTPS, until the presign options' Expires
// (15 minutes when unset) from now. The PUT must send x-ms-blob-type:
// BlockBlob and in.ContentType, which the answer's SignedHeader holds; Blob
// stores the blob with that type. in.ContentLength and in.ChecksumSHA256 are
// not signed: Blob can't hold a PUT to them.
func (c *Client) PresignPutObject(ctx context.Context, in *s3.PutObjectInput, opts ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error) {
	key, err := c.key(in.Bucket, in.Key)
	if err != nil {
		return nil, err
	}
	var o s3.PresignOptions
	for _, f := range opts {
		f(&o)
	}
	ttl := o.Expires
	if ttl <= 0 {
		ttl = defaultExpiry
	}
	if ttl > maxExpiry {
		return nil, fmt.Errorf("azure blob: presign %s: %s is longer than a SAS may live (%s)", key, ttl, maxExpiry)
	}
	now := c.now()
	// Valid from a few minutes back, for a browser whose clock is behind.
	url, err := c.blobs.sign(ctx, key, "cw", now.Add(-5*time.Minute), now.Add(ttl))
	if err != nil {
		return nil, fmt.Errorf("azure blob: presign %s: %w", key, err)
	}
	headers := http.Header{}
	headers.Set("x-ms-blob-type", "BlockBlob")
	if ct := aws.ToString(in.ContentType); ct != "" {
		headers.Set("Content-Type", ct)
	}
	return &v4.PresignedHTTPRequest{URL: url, Method: http.MethodPut, SignedHeader: headers}, nil
}

// delegationKey is a user delegation key and when it stops signing.
type delegationKey[K any] struct {
	mu     sync.Mutex
	key    K
	expiry time.Time
}

// get is the key held while it outlives until, else a new one fetch makes,
// good until want.
func (d *delegationKey[K]) get(until, want time.Time, fetch func(expiry time.Time) (K, error)) (K, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.expiry.IsZero() && d.expiry.After(until) {
		return d.key, nil
	}
	k, err := fetch(want)
	if err != nil {
		var zero K
		return zero, err
	}
	d.key, d.expiry = k, want
	return k, nil
}
