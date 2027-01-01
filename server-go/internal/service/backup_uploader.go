package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

// AWSS3Uploader is the production S3Uploader. It uses
// aws-sdk-go-v2's TransferManager so multi-GB backups stream in
// 5MB parts (R2's minimum) and abort cleanly on context cancel —
// the manager calls AbortMultipartUpload internally so we don't
// pay for orphaned bytes.
type AWSS3Uploader struct {
	client  *s3.Client
	silence time.Duration
}

// AWSS3UploaderConfig configures the uploader. Region is required by
// the SDK but R2 ignores it; "auto" works.
type AWSS3UploaderConfig struct {
	AccessKeyID     string
	SecretAccessKey string
	Region          string
	Endpoint        string // R2 / MinIO / LocalStack endpoint; empty for real AWS S3
	// UsePathStyle controls bucket addressing:
	//   true  — https://<endpoint>/<bucket>/<key>  (R2, MinIO, LocalStack)
	//   false — https://<bucket>.<endpoint>/<key>  (AWS S3 — virtual-host)
	// R2 needs path-style on because the TLS cert covers the shared
	// account endpoint, not per-bucket subdomains. Match the existing
	// storagesvc.R2Client behaviour. Default in production is true.
	UsePathStyle bool
	// silence is how long a connection may move nothing; zero is storeSilenceLimit.
	silence time.Duration
}

func NewAWSS3Uploader(ctx context.Context, c AWSS3UploaderConfig) (*AWSS3Uploader, error) {
	if c.AccessKeyID == "" || c.SecretAccessKey == "" {
		return nil, errors.New("backup uploader: AccessKeyID and SecretAccessKey are required")
	}
	region := c.Region
	if region == "" {
		region = "auto"
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithRegion(region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, "")),
	)
	if err != nil {
		return nil, fmt.Errorf("aws config: %w", err)
	}
	silence := c.silence
	if silence == 0 {
		silence = storeSilenceLimit
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.HTTPClient = endingSilentConnections(cfg.HTTPClient, silence)
		if c.Endpoint != "" {
			o.BaseEndpoint = aws.String(c.Endpoint)
		}
		o.UsePathStyle = c.UsePathStyle
	})
	return &AWSS3Uploader{client: client, silence: silence}, nil
}

func (u *AWSS3Uploader) Upload(ctx context.Context, bucket, key string, body io.Reader) (int64, error) {
	uploader := manager.NewUploader(checkedStarts{u.client}, func(opts *manager.Uploader) {
		// 5MiB part — R2's minimum-but-not-maximum. Smaller parts give
		// finer cancellation granularity at the cost of extra requests.
		opts.PartSize = 5 * 1024 * 1024
		opts.LeavePartsOnError = true // giveUpParts drops them
	})
	_, err := uploader.Upload(ctx, &s3.PutObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
		Body:   body,
	})
	if err != nil {
		u.giveUpParts(ctx, bucket, key, err)
		return 0, fmt.Errorf("s3 upload %s/%s: %w", bucket, key, err)
	}
	// HeadObject is the only way to get the final object size cheaply
	// without buffering. Cheaper than ListObjects on a single key.
	head, err := u.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return 0, nil // size unknown, but the upload itself succeeded
	}
	if head.ContentLength == nil {
		return 0, nil
	}
	return *head.ContentLength, nil
}

// checkedStarts fails a start the store answered with no upload id: the manager reads it unchecked and panics.
type checkedStarts struct{ *s3.Client }

func (c checkedStarts) CreateMultipartUpload(ctx context.Context, in *s3.CreateMultipartUploadInput,
	opts ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	out, err := c.Client.CreateMultipartUpload(ctx, in, opts...)
	if err == nil && out.UploadId == nil {
		return nil, errors.New("the store answered the start of an upload with no upload id")
	}
	return out, err
}

func (u *AWSS3Uploader) Download(ctx context.Context, bucket, key string) (io.ReadCloser, error) {
	out, err := u.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, fmt.Errorf("s3 download %s/%s: %w", bucket, key, err)
	}
	return out.Body, nil
}

func (u *AWSS3Uploader) Delete(ctx context.Context, bucket, key string) error {
	// A failed backup deletes what it left while the pause lock is held.
	ctx, cancel := u.shortly(ctx)
	defer cancel()
	_, err := u.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		var nf *types.NoSuchKey
		if errors.As(err, &nf) {
			return nil
		}
		return fmt.Errorf("s3 delete %s/%s: %w", bucket, key, err)
	}
	return nil
}

// ListKeys returns one page of keys under prefix (ObjectDeleter). A page is
// at most maxKeys entries; the returned token continues the listing.
func (u *AWSS3Uploader) ListKeys(ctx context.Context, bucket, prefix, continuationToken string, maxKeys int32) ([]string, string, error) {
	objects, next, err := u.ListObjects(ctx, bucket, prefix, continuationToken, maxKeys)
	if err != nil {
		return nil, "", err
	}
	keys := make([]string, 0, len(objects))
	for _, obj := range objects {
		keys = append(keys, obj.Key)
	}
	return keys, next, nil
}

// ListObjects is ListKeys with each object's size and date (ObjectLister).
func (u *AWSS3Uploader) ListObjects(ctx context.Context, bucket, prefix, continuationToken string, maxKeys int32) ([]StoredObject, string, error) {
	input := &s3.ListObjectsV2Input{
		Bucket:  aws.String(bucket),
		Prefix:  aws.String(prefix),
		MaxKeys: aws.Int32(maxKeys),
	}
	if continuationToken != "" {
		input.ContinuationToken = aws.String(continuationToken)
	}
	page, err := u.client.ListObjectsV2(ctx, input)
	if err != nil {
		return nil, "", fmt.Errorf("s3 list %s/%s: %w", bucket, prefix, err)
	}
	objects := make([]StoredObject, 0, len(page.Contents))
	for _, obj := range page.Contents {
		if obj.Key != nil {
			objects = append(objects, StoredObject{Key: *obj.Key, Size: aws.ToInt64(obj.Size), Written: aws.ToTime(obj.LastModified)})
		}
	}
	next := ""
	if page.IsTruncated != nil && *page.IsTruncated && page.NextContinuationToken != nil {
		next = *page.NextContinuationToken
	}
	return objects, next, nil
}

// DeleteKeys removes up to 1000 keys in one DeleteObjects call
// (ObjectDeleter). Per-key failures reported by S3 surface as an error so the
// caller keeps its retry marker instead of assuming the prefix is clean.
func (u *AWSS3Uploader) DeleteKeys(ctx context.Context, bucket string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	objects := make([]types.ObjectIdentifier, 0, len(keys))
	for _, key := range keys {
		objects = append(objects, types.ObjectIdentifier{Key: aws.String(key)})
	}
	out, err := u.client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
		Bucket: aws.String(bucket),
		Delete: &types.Delete{Objects: objects, Quiet: aws.Bool(true)},
	})
	if err != nil {
		return fmt.Errorf("s3 delete objects in %s: %w", bucket, err)
	}
	if len(out.Errors) > 0 {
		first := out.Errors[0]
		return fmt.Errorf("s3 delete objects in %s: %d failed, first %s: %s",
			bucket, len(out.Errors), aws.ToString(first.Key), aws.ToString(first.Message))
	}
	return nil
}

func (u *AWSS3Uploader) List(ctx context.Context, bucket, prefix string) ([]S3Object, error) {
	paginator := s3.NewListObjectsV2Paginator(u.client, &s3.ListObjectsV2Input{
		Bucket: aws.String(bucket),
		Prefix: aws.String(prefix),
	})
	var out []S3Object
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("s3 list %s/%s: %w", bucket, prefix, err)
		}
		for _, obj := range page.Contents {
			size := int64(0)
			if obj.Size != nil {
				size = *obj.Size
			}
			key := ""
			if obj.Key != nil {
				key = *obj.Key
			}
			out = append(out, S3Object{Key: key, SizeBytes: size, LastModified: aws.ToTime(obj.LastModified)})
		}
	}
	return out, nil
}

// Head says what one object is, with no body.
func (u *AWSS3Uploader) Head(ctx context.Context, bucket, key string) (*storagesvc.StreamedObject, error) {
	out, err := u.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		return nil, readError(bucket, key, err)
	}
	return &storagesvc.StreamedObject{ContentLength: aws.ToInt64(out.ContentLength),
		ETag: strings.Trim(aws.ToString(out.ETag), `"`), LastModified: aws.ToTime(out.LastModified)}, nil
}

// Get opens one object; rangeHeader is the reader's Range value or "".
func (u *AWSS3Uploader) Get(ctx context.Context, bucket, key, rangeHeader string) (*storagesvc.StreamedObject, error) {
	in := &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)}
	if rangeHeader != "" {
		in.Range = aws.String(rangeHeader)
	}
	out, err := u.client.GetObject(ctx, in)
	if err != nil {
		return nil, readError(bucket, key, err)
	}
	return &storagesvc.StreamedObject{Body: out.Body, Partial: out.ContentRange != nil,
		ContentLength: aws.ToInt64(out.ContentLength), ContentRange: aws.ToString(out.ContentRange),
		ETag: strings.Trim(aws.ToString(out.ETag), `"`), LastModified: aws.ToTime(out.LastModified)}, nil
}

// readError tells a missing object and an impossible range apart from a store that failed.
func readError(bucket, key string, err error) error {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "NoSuchKey", "NotFound":
			return storagesvc.ErrObjectNotFound
		case "InvalidRange":
			return storagesvc.ErrRangeNotSatisfiable
		}
	}
	return fmt.Errorf("s3 read %s/%s: %w", bucket, key, err)
}
