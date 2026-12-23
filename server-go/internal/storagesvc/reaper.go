package storagesvc

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// DefaultUnconfirmedGrace is how long an object with no catalogue row is left
// alone before it is treated as an abandoned upload. It has to exceed the
// signed URL's lifetime plus the round trip a client needs to confirm; an
// hour is generous on both counts.
const DefaultUnconfirmedGrace = time.Hour

// reaperPageSize bounds one listing of a bucket's objects.
const reaperPageSize = 1000

// confirmSafetyMargin is how much earlier than the reaper's grace a
// confirmation stops being accepted. The two windows must not touch: a
// confirm admitted at the same instant the reaper decided an object was
// abandoned would record a row for bytes about to be deleted. The margin is
// the signed URL's own lifetime, which bounds how long a PUT can still be in
// flight when the window closes.
const confirmSafetyMargin = uploadURLTTL

// confirmWindow is how old a stored object may be and still be confirmable.
func confirmWindow(grace time.Duration) time.Duration {
	if grace <= confirmSafetyMargin {
		return grace / 2
	}
	return grace - confirmSafetyMargin
}

// ReapReport says what one sweep did. Deleted holds "<bucket>/<key>" for each
// abandoned object removed; Failed names the buckets that could not be swept.
type ReapReport struct {
	Deleted []string
	Failed  []string
}

// ReapUnconfirmedUploads deletes objects that reached the blob plane but were
// never confirmed. Without it those bytes are invisible to quota accounting —
// nothing records them, so nothing charges for them — and a caller could take
// an upload URL, PUT to it and never confirm, over and over, without ever
// hitting a limit. Anything younger than grace is left alone: it may be an
// upload still in flight.
//
// A per-bucket failure is collected rather than fatal, so one unreachable
// bucket does not stop the sweep.
func (s *Service) ReapUnconfirmedUploads(ctx context.Context, grace time.Duration, now time.Time) (ReapReport, error) {
	var report ReapReport
	if s.objects == nil {
		return report, fmt.Errorf("object store not configured")
	}
	if grace <= 0 {
		grace = DefaultUnconfirmedGrace
	}
	buckets, err := s.store.ListAllBuckets(ctx)
	if err != nil {
		return report, fmt.Errorf("list buckets: %w", err)
	}
	cutoff := now.Add(-grace)
	reapedProjects := map[string]bool{}
	active := activeBucketIDs(buckets)
	for _, bucket := range buckets {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		// Stale uploads are the project's, whatever state this bucket is in: a project
		// whose buckets are all being deleted must still have them ended.
		if !reapedProjects[bucket.ProjectID] {
			reapedProjects[bucket.ProjectID] = true
			if err := s.reapStaleMultipart(ctx, bucket.ProjectID, cutoff, &report); err != nil {
				report.Failed = append(report.Failed, bucket.ProjectID+"/(multipart uploads)")
			} else if err := s.reapOrphanMultipart(ctx, bucket.ProjectID, active[bucket.ProjectID], &report); err != nil {
				report.Failed = append(report.Failed, bucket.ProjectID+"/(orphan multipart uploads)")
			}
		}
		// A bucket mid-delete belongs to the delete path, which purges every
		// object under its prefix regardless of age. Sweeping it here would
		// race that purge over the same keys for no gain.
		if bucket.Status == BucketStatusDeleting {
			continue
		}
		if err := s.reapBucket(ctx, bucket, cutoff, &report); err != nil {
			report.Failed = append(report.Failed, bucket.ProjectID+"/"+bucket.Name)
		}
	}
	return report, nil
}

// reapBucket removes the bucket's staged uploads that are older than cutoff.
//
// It looks in the staging namespace and nowhere else, and deletes by upload
// id rather than by key: there is no code path here that can name — let alone
// remove — an object on a live key. Bytes on a live key that no row names are
// a bucket or project purge's business, not this sweep's.
func (s *Service) reapBucket(ctx context.Context, bucket Bucket, cutoff time.Time, report *ReapReport) error {
	staged, err := s.objects.ListStagedUploads(ctx, bucket.ProjectID, bucket.ID, reaperPageSize)
	if err != nil {
		return err
	}
	resumable := resumableStaged(staged)
	for _, upload := range staged {
		limit := cutoffFor(upload.UploadID, cutoff)
		if resumable[upload.UploadID] {
			limit = cutoff.Add(-MultipartTTL)
		}
		if !upload.LastModified.Before(limit) {
			continue
		}
		if err := s.objects.DeleteStagingObject(ctx, bucket.ProjectID, bucket.ID, upload.UploadID); err != nil {
			return fmt.Errorf("delete abandoned upload %q: %w", upload.UploadID, err)
		}
		report.Deleted = append(report.Deleted, bucket.Name+"/"+stagingObjectKey(upload.UploadID))
	}
	return nil
}

// resumableStaged names what belongs to resumable uploads: the state tusd keeps
// (".info", written once when the upload starts, and ".part") and the joined
// object the state belongs to. They live as long as a multipart upload may.
func resumableStaged(staged []StagedUpload) map[string]bool {
	resumable := map[string]bool{}
	for _, upload := range staged {
		if id, found := strings.CutSuffix(upload.UploadID, ".info"); found {
			resumable[id], resumable[upload.UploadID], resumable[id+".part"] = true, true, true
		}
		if strings.HasSuffix(upload.UploadID, ".part") {
			resumable[upload.UploadID] = true
		}
	}
	return resumable
}

// resumableUploadLister is a store that can list the resumable uploads still
// holding parts; the gateway's own listing leaves them out.
type resumableUploadLister interface {
	ListOpenResumableUploads(ctx context.Context, projectID string, window UploadWindow, limit int) ([]OpenUpload, error)
}

// cutoffFor is the age a staged object must pass to be reaped. A multipart upload's joined object may be
// dated from the start of the upload, so it keeps for the time an upload may stay open on top of the grace.
func cutoffFor(uploadID string, cutoff time.Time) time.Time {
	if strings.HasPrefix(uploadID, multipartStagingPrefix+"_") {
		return cutoff.Add(-MultipartTTL)
	}
	return cutoff
}

// reapStaleMultipart aborts the project's gateway uploads that were started more than MultipartTTL plus the
// grace ago. Past MultipartTTL the client's upload id has expired, so nobody can abort them, yet they hold parts
// and count toward the project's open-upload limit and quota until something ends them.
func (s *Service) reapStaleMultipart(ctx context.Context, projectID string, cutoff time.Time, report *ReapReport) error {
	store, err := s.multipartStore()
	if err != nil {
		return nil // a blob plane without multipart has none to end
	}
	window := UploadWindow{StartedBefore: cutoff.Add(-MultipartTTL)}
	stale, err := store.ListOpenMultipartUploads(ctx, projectID, window, reaperPageSize)
	if err != nil {
		return err
	}
	if lister, ok := store.(resumableUploadLister); ok {
		resumable, err := lister.ListOpenResumableUploads(ctx, projectID, window, reaperPageSize)
		if err != nil {
			return err
		}
		stale = append(stale, resumable...)
	}
	for _, upload := range stale {
		err := store.AbortMultipartUpload(ctx, upload.ProjectID, upload.BucketID, upload.Key, upload.UploadID)
		if err != nil && !errors.Is(err, ErrNoSuchUpload) {
			return fmt.Errorf("abort abandoned multipart upload: %w", err)
		}
		s.forgetUpload(upload.UploadID)
		report.Deleted = append(report.Deleted, upload.BucketID+"/"+upload.Key+" (multipart)")
	}
	return nil
}

// activeBucketIDs maps each project to the buckets that still take uploads.
func activeBucketIDs(buckets []Bucket) map[string]map[string]bool {
	active := map[string]map[string]bool{}
	for _, bucket := range buckets {
		if active[bucket.ProjectID] == nil {
			active[bucket.ProjectID] = map[string]bool{}
		}
		if bucket.Status != BucketStatusDeleting {
			active[bucket.ProjectID][bucket.ID] = true
		}
	}
	return active
}

// reapOrphanMultipart ends the project's open multipart uploads whose bucket is deleting or gone, whatever
// their age. A delete on one replica can miss an upload another replica started at that moment; nothing
// else would end it before the store's own expiry.
func (s *Service) reapOrphanMultipart(ctx context.Context, projectID string, active map[string]bool, report *ReapReport) error {
	store, err := s.multipartStore()
	if err != nil {
		return nil // a blob plane without multipart has none to end
	}
	open, err := store.ListOpenMultipartUploads(ctx, projectID, UploadWindow{}, reaperPageSize)
	if err != nil {
		return err
	}
	var candidates []OpenUpload
	for _, upload := range open {
		if !active[upload.BucketID] {
			candidates = append(candidates, upload)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	// The bucket list is as old as the sweep. A bucket made since then, with an upload in it, is live, so
	// the buckets are read again before anything is ended.
	fresh, err := s.store.ListAllBuckets(ctx)
	if err != nil {
		return fmt.Errorf("list buckets: %w", err)
	}
	current := activeBucketIDs(fresh)[projectID]
	for _, upload := range candidates {
		if current[upload.BucketID] {
			continue
		}
		err := store.AbortMultipartUpload(ctx, upload.ProjectID, upload.BucketID, upload.Key, upload.UploadID)
		if err != nil && !errors.Is(err, ErrNoSuchUpload) {
			return fmt.Errorf("abort orphaned multipart upload: %w", err)
		}
		s.forgetUpload(upload.UploadID)
		report.Deleted = append(report.Deleted, upload.BucketID+"/"+upload.Key+" (multipart)")
	}
	return nil
}
