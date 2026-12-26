// Package objectstore is the bucket Foundry keeps its snapshots, event
// batches and documents in (foundry.sync.data_bucket), as Foundry calls it:
// with S3's calls. The S3 SDK's client makes them on S3 itself and on the
// S3-compatible stores an install may run (SeaweedFS); a host whose bucket is
// elsewhere provides a Store that makes the same calls there, as an install
// on Azure does with package objectstore/azureblob.
//
// A host that provides no Store reaches S3 with the aws.Config it supplies
// (Or), as every host did before there was a choice.
package objectstore

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// API is every call Foundry makes of its bucket; *s3.Client makes them.
// The snapshot and document stores each use some of them.
type API interface {
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	DeleteObject(context.Context, *s3.DeleteObjectInput, ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
	ListObjectsV2(context.Context, *s3.ListObjectsV2Input, ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
	DeleteObjects(context.Context, *s3.DeleteObjectsInput, ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error)
}

// Presigner signs the PUT a browser sends a document's bytes with, so they
// never pass through Foundry; *s3.PresignClient is one. Every header in the
// answer's SignedHeader but Host and Content-Length is one the browser must
// send (document.Upload's Headers).
type Presigner interface {
	PresignPutObject(ctx context.Context, in *s3.PutObjectInput, opts ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error)
}

var (
	_ API       = (*s3.Client)(nil)
	_ Presigner = (*s3.PresignClient)(nil)
)

// Store is a bucket's client and the signer of its uploads.
type Store struct {
	API       API
	Presigner Presigner
}

// S3 is the bucket cfg reaches: S3, or the S3-compatible store cfg addresses.
// Presigning signs locally with cfg's credentials; it makes no request.
func S3(cfg aws.Config) *Store {
	client := s3.NewFromConfig(cfg)
	return &Store{API: client, Presigner: s3.NewPresignClient(client)}
}

// Or is provided when the host provides a Store, else S3(cfg).
func Or(provided *Store, cfg aws.Config) *Store {
	if provided != nil {
		return provided
	}
	return S3(cfg)
}
