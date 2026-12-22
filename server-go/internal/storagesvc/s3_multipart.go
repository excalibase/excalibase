package storagesvc

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const (
	// MaxMultipartParts is S3's limit on the parts of one upload.
	MaxMultipartParts = 10000
	partsPage         = 1000
	// MaxOpenUploads is how many multipart uploads a project may have open: what they hold is
	// counted against its quota, so the count bounds the cost of that check.
	MaxOpenUploads = 16
	// multipartStagingPrefix starts the staging id of every multipart upload.
	multipartStagingPrefix = "mpu"
	// multipartLockPrefix names the per-project lock that makes an upload's check-and-grant one step.
	multipartLockPrefix = "multipart:"
	// MultipartTTL is how long a multipart upload may stay open; the S3 gateway's grant lasts as long. A store
	// may date the joined object from the start of the upload, so the reaper leaves a multipart staging object
	// this much longer than a single put's.
	MultipartTTL = 24 * time.Hour
	// PartInFlightLimit is the longest one part can take to upload after its link was accepted: the S3
	// gateway's PutDeadline. The store checks a link's expiry when the request starts, so a part runs on
	// past uploadURLTTL and must keep counting until this has passed too.
	PartInFlightLimit = 45 * time.Minute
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
	// Metadata is the user-defined metadata (x-amz-meta-*) the client gave when it started the upload.
	Metadata map[string]string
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
func (s *Service) S3CreateMultipart(ctx context.Context, projectID, bucketName, tier, key, mimeType string) (*MultipartRef, error) {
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
	unlock, err := s.lockProject(ctx, multipartLockPrefix+projectID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	// The bucket may have started to be deleted while this waited for the lock.
	if _, err := s.uploadTarget(ctx, projectID, bucketName); err != nil {
		return nil, err
	}
	open, err := s.openUploads(ctx, store, projectID, "")
	if err != nil {
		return nil, err
	}
	if open.count >= MaxOpenUploads {
		return nil, invalidf("a project may have %d multipart uploads open: complete or abort one", MaxOpenUploads)
	}
	if err := s.checkQuotaRoom(ctx, tier, projectID, open.bytes, 1); err != nil {
		return nil, err
	}
	stagingID, err := randomID(multipartStagingPrefix)
	if err != nil {
		return nil, err
	}
	backendID, err := store.CreateMultipartUpload(ctx, projectID, bucket.ID, stagingObjectKey(stagingID), mediaType)
	if err != nil {
		return nil, err
	}
	return &MultipartRef{StagingID: stagingID, BackendID: backendID}, nil
}

// openHeld is what a project's open uploads hold.
type openHeld struct {
	count int
	bytes int64
}

// openUploads sums the bytes the project's open uploads hold, apart from the
// upload named except: bytes the quota has not been charged for yet.
func (s *Service) openUploads(ctx context.Context, store MultipartStore, projectID, except string) (openHeld, error) {
	open, err := store.ListOpenMultipartUploads(ctx, projectID, UploadWindow{StartedAfter: s.now().Add(-MultipartTTL)}, MaxOpenUploads+1)
	if err != nil {
		return openHeld{}, err
	}
	held := openHeld{count: len(open)}
	for _, upload := range open {
		if upload.UploadID == except {
			continue
		}
		bytes, err := s.heldBy(ctx, store, upload, 0, true)
		if errors.Is(err, ErrNoSuchUpload) {
			continue
		}
		if err != nil {
			return openHeld{}, err
		}
		held.bytes += bytes
	}
	return held, nil
}

// checkQuotaRoom refuses when what the project has stored, plus what its open
// uploads hold, plus extra would pass its quota.
func (s *Service) checkQuotaRoom(ctx context.Context, tier, projectID string, openBytes, extra int64) error {
	limit := s.quotaForTier(tier)
	if limit <= 0 {
		return nil
	}
	used, err := s.store.GetQuotaBytes(ctx, projectID)
	if err != nil {
		return fmt.Errorf("read quota: %w", err)
	}
	if used+openBytes+extra > limit {
		return invalidf("project storage quota exceeded (%d / %d bytes)", used+openBytes, limit)
	}
	return nil
}

// uploadedBytes is what the upload holds besides part number skip.
func (s *Service) uploadedBytes(ctx context.Context, store MultipartStore, projectID, bucketID string, ref MultipartRef, skip int32) (int64, error) {
	return s.heldBy(ctx, store, OpenUpload{ProjectID: projectID, BucketID: bucketID, Key: stagingObjectKey(ref.StagingID), UploadID: ref.BackendID}, skip, false)
}

// heldBy is what the upload holds besides part skip: the parts the store lists and the parts whose links are
// still out. A listing may come from the short-lived record when allowed (other uploads' bytes, not the one
// being checked).
func (s *Service) heldBy(ctx context.Context, store MultipartStore, upload OpenUpload, skip int32, mayBeRecent bool) (int64, error) {
	if mayBeRecent {
		if stored, ok := s.storedParts.get(upload.UploadID, s.now()); ok {
			return s.parts.held(upload.UploadID, stored, skip, s.now()), nil
		}
	}
	stored := map[int32]int64{}
	var after int32
	for {
		parts, more, err := store.ListMultipartParts(ctx, upload.ProjectID, upload.BucketID, upload.Key, upload.UploadID, after, partsPage)
		if err != nil {
			return 0, err
		}
		for _, p := range parts {
			stored[p.Number] = p.Size
			after = p.Number
		}
		if !more || len(parts) == 0 {
			if mayBeRecent {
				s.storedParts.put(upload.UploadID, stored, s.now())
			}
			return s.parts.held(upload.UploadID, stored, skip, s.now()), nil
		}
	}
}

// forgetUpload drops everything remembered about an upload that has ended.
func (s *Service) forgetUpload(uploadID string) {
	s.parts.forget(uploadID)
	s.storedParts.forget(uploadID)
}

// S3PartLink checks a part against the bucket's cap and the 5 GiB one copy can
// move, counting what the upload already holds, and returns the staging link
// for it. A part number uploaded again replaces the earlier one.
func (s *Service) S3PartLink(ctx context.Context, projectID, bucketName, tier string, ref MultipartRef, number int32, size int64) (string, error) {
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
	// The ledger this check reads and then writes is per process, so the in-process lock is the whole
	// of its atomicity; no database connection is held across the store calls below.
	unlock, err := s.lockLocal(ctx, multipartLockPrefix+projectID)
	if err != nil {
		return "", err
	}
	defer unlock()
	held, err := s.uploadedBytes(ctx, store, projectID, bucket.ID, ref, number)
	if err != nil {
		return "", err
	}
	if held+size > effectiveLimit(bucket) {
		return "", ErrEntityTooLarge
	}
	open, err := s.openUploads(ctx, store, projectID, ref.BackendID)
	if err != nil {
		return "", err
	}
	if err := s.checkQuotaRoom(ctx, tier, projectID, open.bytes+held, size); err != nil {
		return "", err
	}
	link, err := store.InternalSignedPartURL(ctx, projectID, bucket.ID,
		PartLink{Key: stagingObjectKey(ref.StagingID), UploadID: ref.BackendID, Number: number, Size: size}, uploadURLTTL)
	if err != nil {
		return "", fmt.Errorf("sign part link: %w", err)
	}
	now := s.now()
	if err := s.parts.record(projectID, ref.BackendID, number, size, now.Add(uploadURLTTL+PartInFlightLimit), now); err != nil {
		return "", err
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
	err = store.CompleteMultipartUpload(ctx, projectID, bucket.ID, stagingObjectKey(ref.StagingID), ref.BackendID, listed)
	if errors.Is(err, ErrNoSuchUpload) {
		// A join the store already made whose confirm failed: the staged bytes are still there
		// and the confirm can be run again.
		if _, headErr := s.objects.HeadObject(ctx, projectID, bucket.ID, stagingObjectKey(ref.StagingID)); headErr == nil {
			err = nil
		}
	}
	if err != nil {
		return nil, err
	}
	s.forgetUpload(ref.BackendID)
	return s.s3Confirm(ctx, projectID, bucketName, tier, ownerID, ConfirmUploadRequest{Key: done.Key, UploadID: ref.StagingID, joined: true, userMetadata: done.Metadata})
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
	s.forgetUpload(ref.BackendID)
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

// abortBucketUploads ends every open multipart upload of the bucket (of the whole project when bucketID is
// empty), whatever its age, and forgets what was remembered about them.
func (s *Service) abortBucketUploads(ctx context.Context, projectID, bucketID string) error {
	store, err := s.multipartStore()
	if err != nil {
		return nil // a blob plane without multipart has none to end
	}
	// The cross-process lock, like an upload's start: an upload another replica is starting either shows in
	// the listing below or finds the bucket deleting.
	unlock, err := s.lockProject(ctx, multipartLockPrefix+projectID)
	if err != nil {
		return err
	}
	defer unlock()
	ended := map[string]bool{}
	for {
		open, err := store.ListOpenMultipartUploads(ctx, projectID, UploadWindow{}, reaperPageSize)
		if err != nil {
			return fmt.Errorf("list open multipart uploads: %w", err)
		}
		progressed, err := s.abortMatching(ctx, store, open, bucketID, ended)
		if err != nil || !progressed {
			return err
		}
	}
}

// abortMatching aborts the listed uploads of the bucket (any, when bucketID is empty) that are not already in
// ended, and reports whether it ended any.
func (s *Service) abortMatching(ctx context.Context, store MultipartStore, open []OpenUpload, bucketID string, ended map[string]bool) (bool, error) {
	progressed := false
	for _, upload := range open {
		if (bucketID != "" && upload.BucketID != bucketID) || ended[upload.UploadID] {
			continue
		}
		if err := store.AbortMultipartUpload(ctx, upload.ProjectID, upload.BucketID, upload.Key, upload.UploadID); err != nil && !errors.Is(err, ErrNoSuchUpload) {
			return progressed, fmt.Errorf("abort multipart upload: %w", err)
		}
		s.forgetUpload(upload.UploadID)
		ended[upload.UploadID] = true
		progressed = true
	}
	return progressed, nil
}
