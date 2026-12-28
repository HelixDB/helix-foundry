package azureblob

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/streaming"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blockblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/sas"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/service"
)

const (
	// blockSize and blockUploads are how a body goes up in blocks: 32 MiB
	// buffered at most.
	blockSize    = 8 << 20
	blockUploads = 4
	// downloadRetries is how often a read that broke off asks again for
	// the rest of the same blob.
	downloadRetries = 3
	// keyLife is how long a user delegation key is asked for: one key signs
	// a day of uploads.
	keyLife = 24 * time.Hour
	// skew is how far back a key or a SAS starts, for a clock behind ours.
	skew = 5 * time.Minute
)

// containerBlobs is the container through Azure's SDK.
type containerBlobs struct {
	container string
	svc       *service.Client
	cc        *container.Client
	// https is that the account is reached over HTTPS, as every Azure
	// account is; a SAS then refuses plain HTTP.
	https bool
	key   delegationKey[*service.UserDelegationCredential]
	now   func() time.Time
}

func newContainerBlobs(accountURL, name string, cred azcore.TokenCredential) (*containerBlobs, error) {
	u, err := url.Parse(accountURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("azure blob: %q is not a storage account's blob URL", accountURL)
	}
	if name == "" {
		return nil, fmt.Errorf("azure blob: no container")
	}
	svc, err := service.NewClient(strings.TrimRight(accountURL, "/"), cred, clientOptions())
	if err != nil {
		return nil, fmt.Errorf("azure blob: %w", err)
	}
	return serviceBlobs(svc, name, u.Scheme == "https"), nil
}

// clientOptions are every Blob client's: each request says it takes the
// bytes as stored. Snapshots and artifacts are stored gzipped with
// Content-Encoding gzip, and Go's transport would otherwise ungzip a
// download whose request didn't name an encoding, handing the stores plain
// text where they read gzip; S3's SDK names one for the same reason.
func clientOptions() *service.ClientOptions {
	return &service.ClientOptions{ClientOptions: policy.ClientOptions{PerCallPolicies: []policy.Policy{storedBytes{}}}}
}

// storedBytes asks for a blob's bytes as stored (Accept-Encoding:
// identity).
type storedBytes struct{}

func (storedBytes) Do(req *policy.Request) (*http.Response, error) {
	req.Raw().Header.Set("Accept-Encoding", "identity")
	return req.Next()
}

// serviceBlobs is the container name of svc's account.
func serviceBlobs(svc *service.Client, name string, https bool) *containerBlobs {
	return &containerBlobs{container: name, svc: svc, cc: svc.NewContainerClient(name), https: https, now: time.Now}
}

func (b *containerBlobs) name() string { return b.container }

// conditions is "only while the blob doesn't exist", or none.
func conditions(ifAbsent bool) *blob.AccessConditions {
	if !ifAbsent {
		return nil
	}
	return &blob.AccessConditions{ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfNoneMatch: to.Ptr(azcore.ETagAny)}}
}

func (b *containerBlobs) put(ctx context.Context, key string, body io.ReadSeeker, headers blob.HTTPHeaders, ifAbsent bool) error {
	_, err := b.cc.NewBlockBlobClient(key).Upload(ctx, streaming.NopCloser(body), &blockblob.UploadOptions{
		HTTPHeaders: &headers, AccessConditions: conditions(ifAbsent),
	})
	return err
}

func (b *containerBlobs) putStream(ctx context.Context, key string, body io.Reader, headers blob.HTTPHeaders, ifAbsent bool) error {
	_, err := b.cc.NewBlockBlobClient(key).UploadStream(ctx, body, &blockblob.UploadStreamOptions{
		BlockSize: blockSize, Concurrency: blockUploads, HTTPHeaders: &headers, AccessConditions: conditions(ifAbsent),
	})
	return err
}

// get reads through a retry reader, which asks for the rest of the same
// version of the blob when a read breaks off.
func (b *containerBlobs) get(ctx context.Context, key string, r blob.HTTPRange) (io.ReadCloser, *string, error) {
	resp, err := b.cc.NewBlobClient(key).DownloadStream(ctx, &blob.DownloadStreamOptions{Range: r})
	if err != nil {
		return nil, nil, err
	}
	return resp.NewRetryReader(ctx, &blob.RetryReaderOptions{MaxRetries: downloadRetries}), resp.ContentType, nil
}

func (b *containerBlobs) size(ctx context.Context, key string) (int64, error) {
	resp, err := b.cc.NewBlobClient(key).GetProperties(ctx, nil)
	if err != nil {
		return 0, err
	}
	if resp.ContentLength == nil {
		return 0, fmt.Errorf("azure blob: %s has no length", key)
	}
	return *resp.ContentLength, nil
}

func (b *containerBlobs) delete(ctx context.Context, key string) error {
	_, err := b.cc.NewBlobClient(key).Delete(ctx, nil)
	return err
}

func (b *containerBlobs) list(ctx context.Context, prefix, marker string, max int32) ([]string, string, error) {
	opts := &container.ListBlobsFlatOptions{MaxResults: to.Ptr(max)}
	if prefix != "" {
		opts.Prefix = to.Ptr(prefix)
	}
	if marker != "" {
		opts.Marker = to.Ptr(marker)
	}
	page, err := b.cc.NewListBlobsFlatPager(opts).NextPage(ctx)
	if err != nil {
		return nil, "", err
	}
	var keys []string
	if page.Segment != nil {
		for _, item := range page.Segment.BlobItems {
			if item != nil && item.Name != nil {
				keys = append(keys, *item.Name)
			}
		}
	}
	next := ""
	if page.NextMarker != nil {
		next = *page.NextMarker
	}
	return keys, next, nil
}

// sign signs with a user delegation key that outlives the SAS, asking for a
// new one (good for keyLife, or past expiry) once the one held doesn't.
func (b *containerBlobs) sign(ctx context.Context, key, permissions string, start, expiry time.Time) (string, error) {
	now := b.now()
	want := now.Add(keyLife)
	if past := expiry.Add(time.Hour); past.After(want) {
		want = past
	}
	if limit := now.Add(maxExpiry); want.After(limit) {
		want = limit
	}
	cred, err := b.key.get(expiry.Add(time.Minute), want, func(until time.Time) (*service.UserDelegationCredential, error) {
		return b.svc.GetUserDelegationCredential(ctx, service.KeyInfo{
			Start:  to.Ptr(now.Add(-skew).UTC().Format(sas.TimeFormat)),
			Expiry: to.Ptr(until.UTC().Format(sas.TimeFormat)),
		}, nil)
	})
	if err != nil {
		return "", fmt.Errorf("user delegation key: %w", err)
	}
	protocol := sas.ProtocolHTTPS
	if !b.https {
		protocol = sas.ProtocolHTTPSandHTTP
	}
	query, err := sas.BlobSignatureValues{
		Protocol: protocol, StartTime: start.UTC(), ExpiryTime: expiry.UTC(), Permissions: permissions,
		ContainerName: b.container, BlobName: key,
	}.SignWithUserDelegation(cred)
	if err != nil {
		return "", err
	}
	return b.cc.NewBlobClient(key).URL() + "?" + query.Encode(), nil
}
