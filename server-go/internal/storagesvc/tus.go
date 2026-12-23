package storagesvc

import (
	"context"

	tusd "github.com/tus/tusd/v2/pkg/handler"
	"github.com/tus/tusd/v2/pkg/memorylocker"
	"github.com/tus/tusd/v2/pkg/s3store"
)

// resumableStagingPrefix starts the upload id of a resumable upload, and of a
// single-PUT one, which never has parts.
const resumableStagingPrefix = "upl"

// TusComposer builds a tusd StoreComposer backed by the same R2/S3 client the
// presigned-PUT path uses, so resumable (multipart) uploads land at the
// identical key layout (projects/{projectId}/buckets/{bucket}/{key}) and are
// therefore indistinguishable from presigned uploads on download and list.
//
// ObjectPrefix is left empty: the per-upload object id already carries the full
// projects/... prefix (see StartResumableUpload + the handler's pre-create
// callback). One request at a time works on an upload, on whichever replica it
// arrives. Returns nil when no R2 client is configured, letting the caller skip
// mounting the tus routes. Concatenation is not offered: every upload is
// recorded as an object of its own when it completes, so there is nothing left
// to join.
func (s *Service) TusComposer() *tusd.StoreComposer {
	if s.tusR2 == nil {
		return nil
	}
	store := &ResumableStore{base: s3store.New(s.tusR2.cfg.Bucket, s.tusR2.s3)}
	composer := tusd.NewStoreComposer()
	composer.UseCore(store)
	composer.UseTerminater(store)
	composer.UseLengthDeferrer(store)
	composer.UseContentServer(store)
	leases, _ := s.store.(UploadLeases)
	composer.UseLocker(newUploadLocker(memorylocker.New(), leases))
	return composer
}

// StartResumableUpload validates a resumable upload against its target bucket
// (existence, MIME allowlist, per-project quota) and returns the S3 object key
// the bytes must land at. It mirrors SignUploadURL minus the presign step, so a
// tus upload is subject to the same guardrails as a single-PUT upload.
// The upload lands on a staging key of its own, exactly as a presigned PUT
// does, and becomes the object only when it is confirmed. Returns the store
// key the bytes must land at and the upload id that names them.
func (s *Service) StartResumableUpload(ctx context.Context, projectID, bucketName, tier string, req UploadURLRequest) (string, string, error) {
	bucket, err := s.uploadTarget(ctx, projectID, bucketName)
	if err != nil {
		return "", "", err
	}
	if err := validateObjectKey(req.Key); err != nil {
		return "", "", err
	}
	if err := s.validateUploadRequest(ctx, projectID, tier, bucket, req, false); err != nil {
		return "", "", err
	}
	uploadID, err := randomID(resumableStagingPrefix)
	if err != nil {
		return "", "", err
	}
	storeKey, err := objectKey(projectID, bucket.ID, stagingObjectKey(uploadID))
	if err != nil {
		return "", "", err
	}
	return storeKey, uploadID, nil
}

// ConfirmResumableUpload records a finished resumable upload. The store may date
// the joined object from the start of the upload, so its age says nothing about
// whether the confirmation is late. noteRecorded runs once the object is
// recorded and before the staged bytes go, so that a failure of either leaves
// an upload the same confirmation can finish.
func (s *Service) ConfirmResumableUpload(ctx context.Context, projectID, bucketName, tier, ownerID string, req ConfirmUploadRequest, noteRecorded func(context.Context) error) (*Object, error) {
	req.joined, req.noteRecorded = true, noteRecorded
	return s.ConfirmUpload(ctx, projectID, bucketName, tier, ownerID, req)
}
