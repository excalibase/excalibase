package storagesvc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

// ErrRangeNotSatisfiable is a read whose Range names nothing the object holds.
var ErrRangeNotSatisfiable = errors.New("range not satisfiable")

// streamPartSize is what one upload holds in memory while it streams: the
// store takes the body in parts of this size, one at a time. A single put under
// it is sent whole.
const streamPartSize int64 = 8 * 1024 * 1024

// StreamedObject is an object being read: the body and what the answer to the
// reader must say about it.
type StreamedObject struct {
	Body          io.ReadCloser
	Partial       bool // the store answered a range
	ContentLength int64
	ContentRange  string
	ContentType   string
	ETag          string
	LastModified  time.Time
}

// ObjectStreamer is an ObjectStore that the platform can stream bytes through:
// it writes a body it is handed and reads an object with an optional range.
// Links on our own host rest on it, so no browser ever talks to the store.
type ObjectStreamer interface {
	// PutStream stores exactly the bytes body yields under the key. The caller
	// checks the count it read; the store only takes what it is given.
	PutStream(ctx context.Context, projectID, bucketID, key, mimeType string, body io.Reader) error
	// GetStream opens an object. rangeHeader is the reader's Range value or "".
	GetStream(ctx context.Context, projectID, bucketID, key, rangeHeader string) (*StreamedObject, error)
}

// PutStream implements ObjectStreamer over the S3 API. The body is not seekable
// and its length is not trusted here, so the SDK's uploader sends it in parts
// of streamPartSize, one in flight, and holds one part in memory.
func (r *R2Client) PutStream(ctx context.Context, projectID, bucketID, key, mimeType string, body io.Reader) error {
	storeKey, err := objectKey(projectID, bucketID, key)
	if err != nil {
		return err
	}
	uploader := manager.NewUploader(r.s3, func(u *manager.Uploader) {
		u.PartSize = streamPartSize
		u.Concurrency = 1
	})
	_, err = uploader.Upload(ctx, &s3.PutObjectInput{
		Bucket:      aws.String(r.cfg.Bucket),
		Key:         aws.String(storeKey),
		ContentType: aws.String(mimeType),
		Body:        body,
	})
	if err != nil {
		return fmt.Errorf("stream put: %w", err)
	}
	return nil
}

// GetStream implements ObjectStreamer over the S3 API.
func (r *R2Client) GetStream(ctx context.Context, projectID, bucketID, key, rangeHeader string) (*StreamedObject, error) {
	storeKey, err := objectKey(projectID, bucketID, key)
	if err != nil {
		return nil, err
	}
	in := &s3.GetObjectInput{Bucket: aws.String(r.cfg.Bucket), Key: aws.String(storeKey)}
	if rangeHeader != "" {
		in.Range = aws.String(rangeHeader)
	}
	out, err := r.s3.GetObject(ctx, in)
	if err != nil {
		var apiErr smithy.APIError
		switch {
		case isNotFound(err):
			return nil, fmt.Errorf("get object %q: %w", key, ErrObjectNotFound)
		case errors.As(err, &apiErr) && apiErr.ErrorCode() == "InvalidRange":
			return nil, ErrRangeNotSatisfiable
		}
		return nil, fmt.Errorf("stream get: %w", err)
	}
	streamed := &StreamedObject{Body: out.Body, Partial: out.ContentRange != nil}
	if out.ContentLength != nil {
		streamed.ContentLength = *out.ContentLength
	}
	streamed.ContentRange = aws.ToString(out.ContentRange)
	streamed.ContentType = aws.ToString(out.ContentType)
	streamed.ETag = strings.Trim(aws.ToString(out.ETag), "\"")
	if out.LastModified != nil {
		streamed.LastModified = *out.LastModified
	}
	return streamed, nil
}
