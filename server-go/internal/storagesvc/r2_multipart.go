package storagesvc

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// ErrNoSuchUpload is a multipart upload the store does not know: finished,
// aborted or never started.
var ErrNoSuchUpload = errors.New("multipart upload not found")

// MultipartPart is one uploaded part as the store reports it.
type MultipartPart struct {
	Number       int32
	ETag         string
	Size         int64
	LastModified time.Time
}

// PartLink is a part a link is wanted for: the staging key and the store's
// upload id it belongs to, its number and its exact length.
type PartLink struct {
	Key      string
	UploadID string
	Number   int32
	Size     int64
}

// MultipartStore is an ObjectStore that can run S3 multipart uploads on a key
// of its own: the S3 gateway stages large objects this way and never holds the
// store's credentials. Part links are signed for the platform's own network.
type MultipartStore interface {
	CreateMultipartUpload(ctx context.Context, projectID, bucketID, key, mimeType string) (string, error)
	InternalSignedPartURL(ctx context.Context, projectID, bucketID string, part PartLink, ttl time.Duration) (string, error)
	CompleteMultipartUpload(ctx context.Context, projectID, bucketID, key, uploadID string, parts []MultipartPart) error
	AbortMultipartUpload(ctx context.Context, projectID, bucketID, key, uploadID string) error
	// ListMultipartParts returns up to limit parts numbered above after, and
	// whether more follow.
	ListMultipartParts(ctx context.Context, projectID, bucketID, key, uploadID string, after, limit int32) ([]MultipartPart, bool, error)
	// ListOpenMultipartUploads returns up to limit of the project's gateway
	// uploads (staged under the multipart id prefix, so never a resumable
	// upload) that are neither completed nor aborted and were started inside
	// the window.
	ListOpenMultipartUploads(ctx context.Context, projectID string, window UploadWindow, limit int) ([]OpenUpload, error)
}

// OpenUpload is a multipart upload the store still holds parts for.
type OpenUpload struct {
	ProjectID string
	BucketID  string
	Key       string
	UploadID  string
	Initiated time.Time
}

// UploadWindow selects uploads by when they were started; a zero bound is open.
type UploadWindow struct {
	StartedAfter  time.Time
	StartedBefore time.Time
}

func (w UploadWindow) holds(started time.Time) bool {
	return (w.StartedAfter.IsZero() || started.After(w.StartedAfter)) &&
		(w.StartedBefore.IsZero() || started.Before(w.StartedBefore))
}

func multipartFault(action string, err error) error {
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "NoSuchUpload":
			return fmt.Errorf("%s: %w", action, ErrNoSuchUpload)
		case "InvalidPart", "InvalidPartOrder", "EntityTooSmall":
			return invalidf("%s", api.ErrorMessage())
		}
	}
	return fmt.Errorf("%s: %w", action, err)
}

func (r *R2Client) CreateMultipartUpload(ctx context.Context, projectID, bucketID, key, mimeType string) (string, error) {
	storeKey, err := objectKey(projectID, bucketID, key)
	if err != nil {
		return "", err
	}
	out, err := r.s3.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: aws.String(r.cfg.Bucket), Key: aws.String(storeKey), ContentType: aws.String(mimeType),
	})
	if err != nil {
		return "", multipartFault("create multipart upload", err)
	}
	return aws.ToString(out.UploadId), nil
}

func (r *R2Client) InternalSignedPartURL(ctx context.Context, projectID, bucketID string, part PartLink, ttl time.Duration) (string, error) {
	storeKey, err := objectKey(projectID, bucketID, part.Key)
	if err != nil {
		return "", err
	}
	signed, err := r.internalPresign.PresignUploadPart(ctx, &s3.UploadPartInput{
		Bucket: aws.String(r.cfg.Bucket), Key: aws.String(storeKey), UploadId: aws.String(part.UploadID),
		PartNumber: aws.Int32(part.Number), ContentLength: aws.Int64(part.Size),
	}, s3.WithPresignExpires(ttl))
	if err != nil {
		return "", fmt.Errorf("presign part: %w", err)
	}
	return signed.URL, nil
}

func (r *R2Client) CompleteMultipartUpload(ctx context.Context, projectID, bucketID, key, uploadID string, parts []MultipartPart) error {
	storeKey, err := objectKey(projectID, bucketID, key)
	if err != nil {
		return err
	}
	completed := make([]types.CompletedPart, 0, len(parts))
	for _, p := range parts {
		completed = append(completed, types.CompletedPart{PartNumber: aws.Int32(p.Number), ETag: aws.String(p.ETag)})
	}
	_, err = r.s3.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: aws.String(r.cfg.Bucket), Key: aws.String(storeKey), UploadId: aws.String(uploadID),
		MultipartUpload: &types.CompletedMultipartUpload{Parts: completed},
	})
	if err != nil {
		return multipartFault("complete multipart upload", err)
	}
	return nil
}

func (r *R2Client) AbortMultipartUpload(ctx context.Context, projectID, bucketID, key, uploadID string) error {
	storeKey, err := objectKey(projectID, bucketID, key)
	if err != nil {
		return err
	}
	_, err = r.s3.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
		Bucket: aws.String(r.cfg.Bucket), Key: aws.String(storeKey), UploadId: aws.String(uploadID),
	})
	if err != nil {
		return multipartFault("abort multipart upload", err)
	}
	return nil
}

func (r *R2Client) ListMultipartParts(ctx context.Context, projectID, bucketID, key, uploadID string, after, limit int32) ([]MultipartPart, bool, error) {
	storeKey, err := objectKey(projectID, bucketID, key)
	if err != nil {
		return nil, false, err
	}
	out, err := r.s3.ListParts(ctx, &s3.ListPartsInput{
		Bucket: aws.String(r.cfg.Bucket), Key: aws.String(storeKey), UploadId: aws.String(uploadID),
		PartNumberMarker: aws.String(fmt.Sprint(after)), MaxParts: aws.Int32(limit),
	})
	if err != nil {
		return nil, false, multipartFault("list parts", err)
	}
	parts := make([]MultipartPart, 0, len(out.Parts))
	for _, p := range out.Parts {
		parts = append(parts, MultipartPart{Number: aws.ToInt32(p.PartNumber), ETag: aws.ToString(p.ETag), Size: aws.ToInt64(p.Size), LastModified: aws.ToTime(p.LastModified)})
	}
	return parts, aws.ToBool(out.IsTruncated), nil
}

func (r *R2Client) ListOpenMultipartUploads(ctx context.Context, projectID string, window UploadWindow, limit int) ([]OpenUpload, error) {
	return r.listOpenUploads(ctx, projectID, stagingObjectKey(multipartStagingPrefix+"_"), window, limit)
}

// ListOpenResumableUploads is ListOpenMultipartUploads for resumable uploads.
func (r *R2Client) ListOpenResumableUploads(ctx context.Context, projectID string, window UploadWindow, limit int) ([]OpenUpload, error) {
	return r.listOpenUploads(ctx, projectID, stagingObjectKey(resumableStagingPrefix+"_"), window, limit)
}

// listOpenUploads lists the project's open uploads on staging keys that start with staged.
func (r *R2Client) listOpenUploads(ctx context.Context, projectID, staged string, window UploadWindow, limit int) ([]OpenUpload, error) {
	if projectID == "" {
		return nil, fmt.Errorf("r2: project id required")
	}
	prefix := fmt.Sprintf("projects/%s/buckets/", projectID)
	var open []OpenUpload
	input := &s3.ListMultipartUploadsInput{Bucket: aws.String(r.cfg.Bucket), Prefix: aws.String(prefix)}
	for len(open) < limit {
		out, err := r.s3.ListMultipartUploads(ctx, input)
		if err != nil {
			return nil, multipartFault("list multipart uploads", err)
		}
		for _, upload := range out.Uploads {
			bucketID, key, found := strings.Cut(strings.TrimPrefix(aws.ToString(upload.Key), prefix), "/")
			started := aws.ToTime(upload.Initiated)
			if found && len(open) < limit && strings.HasPrefix(key, staged) && window.holds(started) {
				open = append(open, OpenUpload{ProjectID: projectID, BucketID: bucketID, Key: key, UploadID: aws.ToString(upload.UploadId), Initiated: started})
			}
		}
		if !aws.ToBool(out.IsTruncated) {
			break
		}
		input.KeyMarker, input.UploadIdMarker = out.NextKeyMarker, out.NextUploadIdMarker
	}
	return open, nil
}
