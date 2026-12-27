package local

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// S3 is an install's object store: an S3-compatible store at Endpoint
// (SeaweedFS in the compose file), addressed path-style, or, with no
// Endpoint, AWS S3 itself (a team install's bucket in the customer's
// account). Browsers PUT documents to URLs presigned for it, so it must be
// the same address from the install and from the browser. Without keys the
// install signs with the default AWS credentials (EKS Pod Identity in a
// customer's cluster).
type S3 struct {
	Endpoint        string `koanf:"endpoint"`
	AccessKeyID     string `koanf:"access_key_id"`
	SecretAccessKey string `koanf:"secret_access_key"`
}

// AWS reports whether the store is AWS S3 itself, whose bucket the install
// is given rather than makes.
func (s S3) AWS() bool { return s.Endpoint == "" }

// LoadAWSConfig is the AWS configuration the install's object store is
// reached with: AWSConfig's for a store with keys, else the default
// credentials in region, addressed as AWSConfig addresses an Endpoint when
// there is one.
func LoadAWSConfig(ctx context.Context, region string, store S3) (aws.Config, error) {
	if store.AccessKeyID != "" {
		return AWSConfig(region, store), nil
	}
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return aws.Config{}, fmt.Errorf("load AWS credentials: %w", err)
	}
	if store.Endpoint != "" {
		addressStore(&cfg, store.Endpoint)
	}
	return cfg, nil
}

// addressStore points cfg's S3 clients path-style at endpoint, asking for
// no checksum S3 does not require.
func addressStore(cfg *aws.Config, endpoint string) {
	cfg.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	cfg.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	cfg.ServiceOptions = append(cfg.ServiceOptions, func(_ string, options any) {
		if o, ok := options.(*s3.Options); ok {
			o.BaseEndpoint, o.UsePathStyle = aws.String(endpoint), true
		}
	})
}

// AWSConfig addresses store: every S3 client built from it (snapshots,
// documents and their presigned URLs) talks path-style to store.Endpoint
// with its static keys, signing for region. Connectors to a customer's S3
// build clients of their own and never inherit it.
func AWSConfig(region string, store S3) aws.Config {
	cfg := aws.Config{
		Region:      region,
		Credentials: credentials.NewStaticCredentialsProvider(store.AccessKeyID, store.SecretAccessKey, ""),
	}
	if store.Endpoint != "" {
		// S3-compatible stores need no checksum S3 does not require.
		addressStore(&cfg, store.Endpoint)
	}
	return cfg
}

// Bucketer creates buckets; *s3.Client is one.
type Bucketer interface {
	CreateBucket(ctx context.Context, in *s3.CreateBucketInput, opts ...func(*s3.Options)) (*s3.CreateBucketOutput, error)
}

// CreateBucket creates the install's bucket unless it is there already:
// every start runs it.
func CreateBucket(ctx context.Context, client Bucketer, bucket string) error {
	_, err := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucket)})
	var owned *types.BucketAlreadyOwnedByYou
	var exists *types.BucketAlreadyExists
	if err != nil && !errors.As(err, &owned) && !errors.As(err, &exists) {
		return fmt.Errorf("create bucket %s: %w", bucket, err)
	}
	return nil
}
