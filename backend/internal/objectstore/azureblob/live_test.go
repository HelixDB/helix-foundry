package azureblob

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/service"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"

	"github.com/helixdb/helix-foundry/backend/data/document"
	"github.com/helixdb/helix-foundry/backend/data/snapshot"
	"github.com/helixdb/helix-foundry/backend/store/model"
)

// liveClient is the container the environment names, or a skip:
//
//   - FOUNDRY_TEST_AZURE_BLOB_URL, the account's blob endpoint, and
//     FOUNDRY_TEST_AZURE_BLOB_CONTAINER, the container, reached as whoever
//     runs the test (the Azure CLI's sign-in), which needs Storage Blob Data
//     Contributor there;
//   - or, for an emulator (Azurite), also FOUNDRY_TEST_AZURE_BLOB_ACCOUNT and
//     FOUNDRY_TEST_AZURE_BLOB_ACCOUNT_KEY: its account and key, which make
//     the container, and no user delegation keys, so no presigned PUT.
//
// delegates says whether presigned PUTs can be signed.
func liveClient(t *testing.T) (c *Client, delegates bool) {
	t.Helper()
	accountURL, container := os.Getenv("FOUNDRY_TEST_AZURE_BLOB_URL"), os.Getenv("FOUNDRY_TEST_AZURE_BLOB_CONTAINER")
	if accountURL == "" || container == "" {
		t.Skip("no test storage account: set FOUNDRY_TEST_AZURE_BLOB_URL and FOUNDRY_TEST_AZURE_BLOB_CONTAINER")
	}
	if key := os.Getenv("FOUNDRY_TEST_AZURE_BLOB_ACCOUNT_KEY"); key != "" {
		cred, err := service.NewSharedKeyCredential(os.Getenv("FOUNDRY_TEST_AZURE_BLOB_ACCOUNT"), key)
		if err != nil {
			t.Fatal(err)
		}
		svc, err := service.NewClientWithSharedKeyCredential(accountURL, cred, clientOptions())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.CreateContainer(context.Background(), container, nil); err != nil && !bloberror.HasCode(err, bloberror.ContainerAlreadyExists) {
			t.Fatal(err)
		}
		return &Client{blobs: serviceBlobs(svc, container, strings.HasPrefix(accountURL, "https://")), now: time.Now}, false
	}
	cred, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err = New(accountURL, container, cred)
	if err != nil {
		t.Fatal(err)
	}
	return c, true
}

// Foundry's snapshot and document stores on a real container: everything
// they do of a bucket, under a folder of the test's own, deleted after.
func TestLiveBlob(t *testing.T) {
	c, delegates := liveClient(t)
	ctx := context.Background()
	container := c.blobs.name()
	id := make([]byte, 4)
	_, _ = rand.Read(id)
	root := "foundry-live-test/" + hex.EncodeToString(id) + "/"
	snaps := snapshot.NewS3(c.Store().API, container)
	docs := document.On(c.Store(), container)
	t.Cleanup(func() {
		if err := snaps.DeletePrefix(context.Background(), root); err != nil {
			t.Logf("clean up %s: %v", root, err)
		}
	})

	t.Run("snapshots", func(t *testing.T) {
		body := bytes.Repeat([]byte("row\n"), 1000)
		key := root + "ws/a/connectors/c/t/1.jsonl.gz"
		if err := snaps.Put(ctx, key, bytes.NewReader(body)); err != nil {
			t.Fatal(err)
		}
		r, err := snaps.Open(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		read, err := io.ReadAll(r)
		_ = r.Close()
		if err != nil || !bytes.Equal(read, body) {
			t.Fatalf("read %d bytes, %v", len(read), err)
		}
		if tail, err := snaps.Tail(ctx, key, 8); err != nil || string(tail) != "row\nrow\n" {
			t.Fatalf("tail = %q, %v", tail, err)
		}
		if tail, err := snaps.Tail(ctx, key, 1<<20); err != nil || len(tail) != len(body) {
			t.Fatalf("tail of more than it holds = %d bytes, %v", len(tail), err)
		}
		if _, err := snaps.Open(ctx, root+"missing"); !errors.Is(err, snapshot.ErrMissing) {
			t.Fatalf("missing = %v", err)
		}
		if err := snaps.Delete(ctx, root+"missing"); err != nil {
			t.Fatalf("delete missing = %v", err)
		}
	})

	t.Run("listing pages", func(t *testing.T) {
		prefix := root + "many/"
		for i := range 23 {
			if err := snaps.Put(ctx, fmt.Sprintf("%s%02d", prefix, i), strings.NewReader("x")); err != nil {
				t.Fatal(err)
			}
		}
		var keys []string
		var token *string
		for pages := 0; ; pages++ {
			out, err := c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(container), Prefix: aws.String(prefix), MaxKeys: aws.Int32(7), ContinuationToken: token})
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range out.Contents {
				keys = append(keys, aws.ToString(o.Key))
			}
			if !aws.ToBool(out.IsTruncated) {
				if pages != 3 {
					t.Fatalf("%d pages of 7 for 23 keys", pages+1)
				}
				break
			}
			token = out.NextContinuationToken
		}
		if len(keys) != 23 || keys[0] != prefix+"00" || keys[22] != prefix+"22" {
			t.Fatalf("listed %d: %v", len(keys), keys)
		}
		if err := snaps.DeletePrefix(ctx, prefix); err != nil {
			t.Fatal(err)
		}
		if left, err := docs.List(ctx, prefix); err != nil || len(left) != 0 {
			t.Fatalf("left %v, %v", left, err)
		}
	})

	t.Run("put once", func(t *testing.T) {
		key := root + "ws/a/documents/d/read/text-abc.txt"
		if err := docs.PutOnce(ctx, key, "text/plain", strings.NewReader("first")); err != nil {
			t.Fatal(err)
		}
		if err := docs.PutOnce(ctx, key, "text/plain", strings.NewReader("second")); err != nil {
			t.Fatalf("second = %v", err)
		}
		r, err := docs.Open(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(r)
		_ = r.Close()
		if string(got) != "first" {
			t.Fatalf("read %q", got)
		}
		if err := docs.PutArtifact(ctx, root+"ws/a/documents/d/extractions/k.json.gz", []byte(`{"k":1}`)); err != nil {
			t.Fatal(err)
		}
		if raw, err := docs.OpenArtifact(ctx, root+"ws/a/documents/d/extractions/k.json.gz"); err != nil || string(raw) != `{"k":1}` {
			t.Fatalf("artifact %s, %v", raw, err)
		}
	})

	// A body that can't seek goes up in blocks: 9 MiB is two of them. Put
	// once over blocks is refused at the commit, as S3's PreconditionFailed.
	t.Run("blocks", func(t *testing.T) {
		key := root + "big"
		body := bytes.Repeat([]byte{7}, 9<<20)
		put := func() error {
			_, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(container), Key: aws.String(key),
				Body: io.MultiReader(bytes.NewReader(body)), IfNoneMatch: aws.String("*"), ContentType: aws.String("application/octet-stream")})
			return err
		}
		if err := put(); err != nil {
			t.Fatal(err)
		}
		var api smithy.APIError
		if err := put(); !errors.As(err, &api) || api.ErrorCode() != "PreconditionFailed" {
			t.Fatalf("a second put once = %v", err)
		}
		r, err := snaps.Open(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(r)
		_ = r.Close()
		if !bytes.Equal(got, body) {
			t.Fatalf("read %d bytes back", len(got))
		}
	})

	// The browser's upload: a PUT to the SAS with the headers it was given,
	// then completing it checks what was stored.
	t.Run("presigned put", func(t *testing.T) {
		if !delegates {
			t.Skip("an emulator's account key makes no user delegation key")
		}
		body := []byte("# Renewal terms\n\nNet 30.\n")
		sum := sha256.Sum256(body)
		declared := document.Declared{Size: int64(len(body)), MediaType: model.FoundryMediaMarkdown, SHA256: hex.EncodeToString(sum[:])}
		key := root + "ws/a/documents/up/original"
		up, err := docs.PresignPut(ctx, key, declared, 10*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		send := func(b []byte, headers map[string]string) int {
			req, err := http.NewRequest(up.Method, up.URL, bytes.NewReader(b))
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			return resp.StatusCode
		}
		if code := send(body, up.Headers); code != http.StatusCreated {
			t.Fatalf("PUT answered %d", code)
		}
		if err := docs.Verify(ctx, key, declared); err != nil {
			t.Fatal(err)
		}
		// Bytes other than those declared are refused at completion.
		if code := send(append(body, '!'), up.Headers); code != http.StatusCreated {
			t.Fatalf("second PUT answered %d", code)
		}
		if err := docs.Verify(ctx, key, declared); !errors.Is(err, document.ErrMismatch) {
			t.Fatalf("verify other bytes = %v", err)
		}
		// The SAS is that one blob's.
		other := strings.Replace(up.URL, "/up/original?", "/other/original?", 1)
		req, _ := http.NewRequest(http.MethodPut, other, bytes.NewReader(body))
		for k, v := range up.Headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("PUT to another blob answered %d", resp.StatusCode)
		}
	})
}
