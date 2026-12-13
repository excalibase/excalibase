package storagesvc

import (
	"context"
	"fmt"
	"strings"
)

// projectPurgePageSize bounds one listing of a project's objects.
const projectPurgePageSize = 1000

// projectPrefix is the key namespace holding every object of one project,
// across all of its buckets:
//
//	projects/<projectId>/
//
// The trailing slash is what keeps one project from reaching another whose id
// merely starts with the same characters — "proj-x" must never match the keys
// of "proj-xtra". Ids that could climb out of the namespace are refused here
// rather than sanitised, because there is no safe interpretation of them.
func projectPrefix(projectID string) (string, error) {
	if strings.TrimSpace(projectID) == "" ||
		strings.ContainsAny(projectID, "/\\") ||
		strings.Contains(projectID, "..") {
		return "", invalidf("unsafe project id %q", projectID)
	}
	return fmt.Sprintf("projects/%s/", projectID), nil
}

// PurgeProjectObjects deletes every object stored under a project's prefix
// and reports how many went.
//
// A deleted project's catalogue rows go with its record, and after that
// nothing names these bytes: there is no bucket to list them through, no
// project to scope a request to, and no row to bill from. They would sit in
// the bucket forever. Everything under the prefix belongs to this project by
// construction, so the purge does not need — and does not have — a catalogue
// to work from: it clears the namespace itself, which also takes the uploads
// that were never confirmed.
//
// Idempotent: a project whose prefix is already clear purges nothing and
// succeeds, so a retried deletion resumes instead of failing forever. The
// prefix is listed once more at the end, because "the deletes returned no
// error" is not the same as "the prefix is empty".
func (s *Service) PurgeProjectObjects(ctx context.Context, projectID string) (int, error) {
	prefix, err := projectPrefix(projectID)
	if err != nil {
		return 0, err
	}
	if s.objects == nil {
		return 0, errObjectStoreUnset
	}

	// Open multipart uploads are not keys under the prefix; nothing else would end them.
	if err := s.abortBucketUploads(ctx, projectID, ""); err != nil {
		return 0, err
	}
	return s.deleteUnderPrefix(ctx, prefix)
}

// PurgePublicBucketObjects deletes every object of the project's public buckets, uploads in flight included, and
// reports how many went (EXC-944). A held database keeps its files, but a public bucket's objects are served by
// their store key from the public origin with no catalogue check, so they cannot be held: they go at removal and
// only the private buckets' files wait out the hold. Idempotent, so a retried removal resumes.
func (s *Service) PurgePublicBucketObjects(ctx context.Context, projectID string) (int, error) {
	if _, err := projectPrefix(projectID); err != nil {
		return 0, err
	}
	if s.objects == nil {
		return 0, errObjectStoreUnset
	}
	buckets, err := s.store.ListBuckets(ctx, projectID)
	if err != nil {
		return 0, err
	}
	deleted := 0
	for _, bucket := range buckets {
		if !bucket.Public {
			continue
		}
		prefix, err := bucketPrefix(projectID, bucket.ID)
		if err != nil {
			return deleted, err
		}
		if err := s.abortBucketUploads(ctx, projectID, bucket.ID); err != nil {
			return deleted, err
		}
		n, err := s.deleteUnderPrefix(ctx, prefix)
		deleted += n
		if err != nil {
			return deleted, err
		}
	}
	return deleted, nil
}

// deleteUnderPrefix lists and deletes page after page until the prefix is empty.
func (s *Service) deleteUnderPrefix(ctx context.Context, prefix string) (int, error) {
	deleted := 0
	previousHead := ""
	for {
		keys, err := s.objects.ListKeysWithPrefix(ctx, prefix, projectPurgePageSize)
		if err != nil {
			return deleted, fmt.Errorf("list project objects: %w", err)
		}
		if len(keys) == 0 {
			return deleted, nil
		}
		// A page that comes back identical after its keys were deleted means
		// the store accepted deletes that did nothing. Stop and say so rather
		// than spinning on it.
		if keys[0] == previousHead {
			return deleted, fmt.Errorf("purge did not converge: %q is still stored", keys[0])
		}
		previousHead = keys[0]
		for _, key := range keys {
			if err := s.objects.DeleteKey(ctx, prefix, key); err != nil {
				return deleted, fmt.Errorf("delete project object: %w", err)
			}
			deleted++
		}
	}
}
