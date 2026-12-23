package storagesvc

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// ErrEntityTooLarge is an object over the bucket's size cap or over what one
// copy can move.
var ErrEntityTooLarge = errors.New("the object is larger than this bucket accepts")

// InternalWriteSigner is an ObjectStore that can sign upload links for the
// platform's own network: the S3 gateway stages bytes through them and never
// holds the store's credentials.
type InternalWriteSigner interface {
	InternalSignedPutURL(ctx context.Context, projectID, bucketID, key, mimeType string, size int64, ttl time.Duration) (string, error)
}

// S3PutRequest is what an S3 client declares about a single-part put.
type S3PutRequest struct {
	Key      string
	MimeType string
	Size     int64
}

// S3PutDone names the staged upload to accept: the key it lands on, and the user-defined metadata (x-amz-meta-*) the
// client sent with the put, which replaces whatever the key held.
type S3PutDone struct {
	Key      string
	UploadID string
	Metadata map[string]string
}

// S3PutTicket is where a put's bytes go: a link on the platform's network onto
// a staging key, with the headers its signature pins.
type S3PutTicket struct {
	UploadID string
	URL      string
	Headers  map[string]string
}

// S3BeginPut applies the bucket's limits and the project's quota to the
// declared object, then names a staging key for its bytes. Nothing is
// recorded: the object exists only once S3ConfirmPut has read the staged bytes
// back and accepted them.
func (s *Service) S3BeginPut(ctx context.Context, projectID, bucketName, tier string, req S3PutRequest) (*S3PutTicket, error) {
	bucket, err := s.uploadTarget(ctx, projectID, bucketName)
	if err != nil {
		return nil, err
	}
	if err := validateObjectKey(req.Key); err != nil {
		return nil, err
	}
	if req.Size > MaxSingleCopyBytes || (bucket.FileSize > 0 && req.Size > bucket.FileSize) {
		return nil, ErrEntityTooLarge
	}
	if err := s.validateUploadRequest(ctx, projectID, tier, bucket, UploadURLRequest{Key: req.Key, MimeType: req.MimeType, Size: req.Size}, true); err != nil {
		return nil, err
	}
	signer, ok := s.objects.(InternalWriteSigner)
	if !ok {
		return nil, errors.New("the object store cannot sign internal links")
	}
	mediaType, err := normaliseMIME(req.MimeType)
	if err != nil {
		return nil, err
	}
	uploadID, err := randomID("upl")
	if err != nil {
		return nil, err
	}
	link, err := signer.InternalSignedPutURL(ctx, projectID, bucket.ID, stagingObjectKey(uploadID), mediaType, req.Size, uploadURLTTL)
	if err != nil {
		return nil, fmt.Errorf("sign staging link: %w", err)
	}
	return &S3PutTicket{UploadID: uploadID, URL: link, Headers: map[string]string{
		"Content-Type": mediaType, "Content-Length": strconv.FormatInt(req.Size, 10),
	}}, nil
}

// S3ConfirmPut accepts staged bytes through the one path every writer uses:
// read back, checked against the bucket's limits and the quota, copied onto
// the key and recorded in a single charging write.
func (s *Service) S3ConfirmPut(ctx context.Context, projectID, bucketName, tier, ownerID string, done S3PutDone) (*S3Object, error) {
	return s.s3Confirm(ctx, projectID, bucketName, tier, ownerID, ConfirmUploadRequest{Key: done.Key, UploadID: done.UploadID, userMetadata: done.Metadata})
}

func (s *Service) s3Confirm(ctx context.Context, projectID, bucketName, tier, ownerID string, req ConfirmUploadRequest) (*S3Object, error) {
	object, err := s.ConfirmUpload(ctx, projectID, bucketName, tier, ownerID, req)
	if err != nil {
		return nil, err
	}
	accepted := NewS3Object(object)
	return &accepted, nil
}

// S3DiscardPut drops staged bytes a put did not complete; the reaper would
// collect them later, this just does not leave them for an hour.
func (s *Service) S3DiscardPut(ctx context.Context, projectID, bucketName, uploadID string) error {
	bucket, err := s.s3Bucket(ctx, projectID, bucketName)
	if err != nil {
		return err
	}
	return s.objects.DeleteStagingObject(ctx, projectID, bucket.ID, uploadID)
}

// S3Delete removes an object's bytes and its row; a key with no row is already
// deleted, as in S3.
func (s *Service) S3Delete(ctx context.Context, projectID, bucketName, key string) error {
	bucket, err := s.s3Bucket(ctx, projectID, bucketName)
	if err != nil {
		return err
	}
	if err := validateObjectKey(key); err != nil {
		return err
	}
	return s.purgeObject(ctx, projectID, bucket.ID, key)
}
