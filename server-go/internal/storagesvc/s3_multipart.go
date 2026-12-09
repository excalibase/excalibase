package storagesvc

import (
	"context"
	"errors"
	"fmt"
)

const (
	// MaxMultipartParts is S3's limit on the parts of one upload.
	MaxMultipartParts = 10000
	partsPage         = 1000
)

var errNoMultipart = errors.New("the object store cannot run multipart uploads")

// MultipartRef names a multipart upload: the staging id its bytes will be
// accepted under, and the store's own upload id.
type MultipartRef struct {
	StagingID string
	BackendID string
}

// S3Part is a part the client lists when it completes an upload.
type S3Part struct {
	Number int32
	ETag   string
}

// S3Completion is what a client asks to join: the object's key, the upload and
// the parts it lists.
type S3Completion struct {
	Key   string
	Ref   MultipartRef
	Parts []S3Part
}

// S3PartInfo is a stored part as a listing shows it.
type S3PartInfo struct {
	Number       int32
	ETag         string
	Size         int64
	LastModified int64
}

// S3PartsPage is one page of ListParts.
type S3PartsPage struct {
	Parts     []S3PartInfo
	Truncated bool
	NextAfter int32
}

func (s *Service) multipartStore() (MultipartStore, error) {
	store, ok := s.objects.(MultipartStore)
	if !ok {
		return nil, errNoMultipart
	}
	return store, nil
}

// S3CreateMultipart starts an upload on a staging key after the checks that
// need no size: the key, the type and the bucket's rules. Nothing is recorded;
// the object exists only once S3CompleteMultipart has had its bytes accepted.
func (s *Service) S3CreateMultipart(ctx context.Context, projectID, bucketName, key, mimeType string) (*MultipartRef, error) {
	bucket, err := s.uploadTarget(ctx, projectID, bucketName)
	if err != nil {
		return nil, err
	}
	if err := validateObjectKey(key); err != nil {
		return nil, err
	}
	mediaType, err := normaliseMIME(mimeType)
	if err != nil {
		return nil, err
	}
	if err := checkMIMEAllowlist(bucket.AllowedTypes, mediaType); err != nil {
		return nil, err
	}
	if err := checkPublicBucketType(bucket, mediaType); err != nil {
		return nil, err
	}
	store, err := s.multipartStore()
	if err != nil {
		return nil, err
	}
	stagingID, err := randomID("upl")
	if err != nil {
		return nil, err
	}
	backendID, err := store.CreateMultipartUpload(ctx, projectID, bucket.ID, stagingObjectKey(stagingID), mediaType)
	if err != nil {
		return nil, err
	}
	return &MultipartRef{StagingID: stagingID, BackendID: backendID}, nil
}

// uploadedBytes is what the upload holds besides part number skip.
func (s *Service) uploadedBytes(ctx context.Context, store MultipartStore, projectID, bucketID string, ref MultipartRef, skip int32) (int64, error) {
	var total int64
	var after int32
	for {
		parts, more, err := store.ListMultipartParts(ctx, projectID, bucketID, stagingObjectKey(ref.StagingID), ref.BackendID, after, partsPage)
		if err != nil {
			return 0, err
		}
		for _, p := range parts {
			if p.Number != skip {
				total += p.Size
			}
			after = p.Number
		}
		if !more || len(parts) == 0 {
			return total, nil
		}
	}
}

// S3PartLink checks a part against the bucket's cap and the 5 GiB one copy can
// move, counting what the upload already holds, and returns the staging link
// for it. A part number uploaded again replaces the earlier one.
func (s *Service) S3PartLink(ctx context.Context, projectID, bucketName string, ref MultipartRef, number int32, size int64) (string, error) {
	bucket, err := s.uploadTarget(ctx, projectID, bucketName)
	if err != nil {
		return "", err
	}
	if number < 1 || number > MaxMultipartParts {
		return "", invalidf("part number must be from 1 to %d", MaxMultipartParts)
	}
	if size <= 0 {
		return "", invalidf("a part must have a length")
	}
	store, err := s.multipartStore()
	if err != nil {
		return "", err
	}
	held, err := s.uploadedBytes(ctx, store, projectID, bucket.ID, ref, number)
	if err != nil {
		return "", err
	}
	if limit := effectiveLimit(bucket); held+size > limit {
		return "", ErrEntityTooLarge
	}
	link, err := store.InternalSignedPartURL(ctx, projectID, bucket.ID,
		PartLink{Key: stagingObjectKey(ref.StagingID), UploadID: ref.BackendID, Number: number, Size: size}, uploadURLTTL)
	if err != nil {
		return "", fmt.Errorf("sign part link: %w", err)
	}
	return link, nil
}

func effectiveLimit(bucket *Bucket) int64 {
	if bucket.FileSize > 0 && bucket.FileSize < MaxSingleCopyBytes {
		return bucket.FileSize
	}
	return MaxSingleCopyBytes
}

// S3CompleteMultipart joins the parts on the staging key and accepts the
// result through the one confirm path every writer uses.
func (s *Service) S3CompleteMultipart(ctx context.Context, projectID, bucketName, tier, ownerID string, done S3Completion) (*S3Object, error) {
	ref, parts := done.Ref, done.Parts
	bucket, err := s.uploadTarget(ctx, projectID, bucketName)
	if err != nil {
		return nil, err
	}
	if len(parts) == 0 || len(parts) > MaxMultipartParts {
		return nil, invalidf("an upload completes with 1 to %d parts", MaxMultipartParts)
	}
	store, err := s.multipartStore()
	if err != nil {
		return nil, err
	}
	listed := make([]MultipartPart, 0, len(parts))
	for _, p := range parts {
		listed = append(listed, MultipartPart{Number: p.Number, ETag: p.ETag})
	}
	if err := store.CompleteMultipartUpload(ctx, projectID, bucket.ID, stagingObjectKey(ref.StagingID), ref.BackendID, listed); err != nil {
		return nil, err
	}
	return s.S3ConfirmPut(ctx, projectID, bucketName, tier, ownerID, done.Key, ref.StagingID)
}

// S3AbortMultipart drops an upload and the parts it holds.
func (s *Service) S3AbortMultipart(ctx context.Context, projectID, bucketName string, ref MultipartRef) error {
	bucket, err := s.s3Bucket(ctx, projectID, bucketName)
	if err != nil {
		return err
	}
	store, err := s.multipartStore()
	if err != nil {
		return err
	}
	return store.AbortMultipartUpload(ctx, projectID, bucket.ID, stagingObjectKey(ref.StagingID), ref.BackendID)
}

// S3ListParts lists the parts above the marker.
func (s *Service) S3ListParts(ctx context.Context, projectID, bucketName string, ref MultipartRef, after, limit int32) (*S3PartsPage, error) {
	bucket, err := s.s3Bucket(ctx, projectID, bucketName)
	if err != nil {
		return nil, err
	}
	store, err := s.multipartStore()
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > partsPage {
		limit = partsPage
	}
	parts, more, err := store.ListMultipartParts(ctx, projectID, bucket.ID, stagingObjectKey(ref.StagingID), ref.BackendID, after, limit)
	if err != nil {
		return nil, err
	}
	page := &S3PartsPage{Parts: make([]S3PartInfo, 0, len(parts)), Truncated: more}
	for _, p := range parts {
		page.Parts = append(page.Parts, S3PartInfo{Number: p.Number, ETag: p.ETag, Size: p.Size, LastModified: p.LastModified.Unix()})
		page.NextAfter = p.Number
	}
	return page, nil
}

// The production client carries every optional capability the S3 gateway's
// calls need; a client that lost one would silently turn a feature off.
var (
	_ MultipartStore      = (*R2Client)(nil)
	_ InternalWriteSigner = (*R2Client)(nil)
	_ InternalReadSigner  = (*R2Client)(nil)
)
