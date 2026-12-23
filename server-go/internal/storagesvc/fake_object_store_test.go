package storagesvc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
)

// fakeObjectStore is an in-memory blob plane. It records the keys it holds so
// a test can assert what survived a delete, and can be told to fail a
// specific operation — the failure modes (a store that rejects deletes, a
// store that cannot be listed) are exactly what EXC-404 is about and a live
// endpoint cannot produce them on demand.
type fakeObjectStore struct {
	mu      sync.Mutex
	objects map[string]fakeStoredObject // "<project>/<bucketID>/<key>"

	deleteErr error
	listErr   error
	headErr   error
	putErr    error
	getErr    error
	copyErr   error
	// copyHook runs before each copy lands, so a test can hold two confirms
	// at the same point and see whether the service lets them overlap.
	copyHook func()
	// ignoreDeletes models a store that accepts a delete and keeps the
	// object anyway — a fault a purge must notice rather than spin on.
	ignoreDeletes bool
}

// fakeStoredObject is what the fake plane holds for one key: enough for the
// confirm path to read a size and a type back.
type fakeStoredObject struct {
	size         int64
	mimeType     string
	lastModified time.Time
	data         []byte
}

func newFakeObjectStore() *fakeObjectStore {
	return &fakeObjectStore{objects: map[string]fakeStoredObject{}}
}

// fakeStoreKey mirrors the real key layout, so a prefix a test asserts on is
// the prefix production code would build — including the project-wide one a
// teardown works from.
func fakeStoreKey(projectID, bucketID, key string) string {
	return "projects/" + projectID + "/buckets/" + bucketID + "/" + key
}

// put makes the plane hold key with the given size and type, written now.
func (f *fakeObjectStore) put(projectID, bucketID, key string, size int64, mimeType string) {
	f.putAt(projectID, bucketID, key, size, mimeType, time.Now().UTC())
}

// putAt is put with an explicit write time, for ageing an object past the
// reaper's grace period.
func (f *fakeObjectStore) putAt(projectID, bucketID, key string, size int64, mimeType string, written time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[fakeStoreKey(projectID, bucketID, key)] = fakeStoredObject{
		size: size, mimeType: mimeType, lastModified: written,
	}
}

// putBytes makes the plane hold real bytes under a key.
func (f *fakeObjectStore) putBytes(projectID, bucketID, key, mimeType string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[fakeStoreKey(projectID, bucketID, key)] = fakeStoredObject{
		size: int64(len(data)), mimeType: mimeType, lastModified: time.Now().UTC(), data: data,
	}
}

func (f *fakeObjectStore) has(projectID, bucketID, key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.objects[fakeStoreKey(projectID, bucketID, key)]
	return ok
}

func (f *fakeObjectStore) HeadObject(_ context.Context, projectID, bucketID, key string) (ObjectStat, error) {
	if f.headErr != nil {
		return ObjectStat{}, f.headErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	obj, ok := f.objects[fakeStoreKey(projectID, bucketID, key)]
	if !ok {
		return ObjectStat{}, fmt.Errorf("head %q: %w", key, ErrObjectNotFound)
	}
	return ObjectStat{
		Size: obj.size, ContentType: obj.mimeType,
		ETag: "fake-etag", LastModified: obj.lastModified,
	}, nil
}

// PutStream keeps the bytes it is handed, so a read can return them.
func (f *fakeObjectStore) PutStream(_ context.Context, projectID, bucketID, key, mimeType string, body io.Reader) error {
	if f.putErr != nil {
		return f.putErr
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[fakeStoreKey(projectID, bucketID, key)] = fakeStoredObject{
		size: int64(len(data)), mimeType: mimeType, lastModified: time.Now().UTC(), data: data,
	}
	return nil
}

// GetStream returns the stored bytes, honouring a "bytes=a-b" range.
func (f *fakeObjectStore) GetStream(_ context.Context, projectID, bucketID, key, rangeHeader string) (*StreamedObject, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	f.mu.Lock()
	obj, ok := f.objects[fakeStoreKey(projectID, bucketID, key)]
	f.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("get %q: %w", key, ErrObjectNotFound)
	}
	out := &StreamedObject{ContentType: obj.mimeType, ETag: "fake-etag", LastModified: obj.lastModified, ContentLength: obj.size}
	data := obj.data
	if rangeHeader != "" {
		var from, to int64
		if _, err := fmt.Sscanf(rangeHeader, "bytes=%d-%d", &from, &to); err != nil || from >= int64(len(data)) {
			return nil, ErrRangeNotSatisfiable
		}
		if to >= int64(len(data)) {
			to = int64(len(data)) - 1
		}
		data = data[from : to+1]
		out.Partial, out.ContentLength = true, int64(len(data))
		out.ContentRange = fmt.Sprintf("bytes %d-%d/%d", from, to, obj.size)
	}
	out.Body = io.NopCloser(bytes.NewReader(data))
	return out, nil
}

// ListKeysWithPrefix is the one listing the fake implements; the bucket- and
// staging-scoped views below build their prefixes and call through it.
func (f *fakeObjectStore) ListKeysWithPrefix(_ context.Context, prefix string, limit int32) ([]string, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for k := range f.objects {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
			if limit > 0 && int32(len(out)) >= limit {
				break
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// DeleteKey refuses a key outside the namespace the caller named, the way the
// real client does.
func (f *fakeObjectStore) DeleteKey(_ context.Context, prefix, key string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	if prefix == "" || !strings.HasPrefix(key, prefix) {
		return errors.New("key outside the caller's prefix")
	}
	if f.ignoreDeletes {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, key)
	return nil
}

func (f *fakeObjectStore) DeleteObject(_ context.Context, projectID, bucketID, key string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, fakeStoreKey(projectID, bucketID, key))
	return nil
}

func (f *fakeObjectStore) CopyObject(_ context.Context, projectID, bucketID, sourceKey, destinationKey string) error {
	if f.copyErr != nil {
		return f.copyErr
	}
	if f.copyHook != nil {
		f.copyHook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	source, ok := f.objects[fakeStoreKey(projectID, bucketID, sourceKey)]
	if !ok {
		return fmt.Errorf("copy %q: %w", sourceKey, ErrObjectNotFound)
	}
	f.objects[fakeStoreKey(projectID, bucketID, destinationKey)] = source
	return nil
}

// ListStagedUploads sees the staging namespace and nothing else, the way the
// real client's fixed prefix does.
func (f *fakeObjectStore) ListStagedUploads(_ context.Context, projectID, bucketID string, limit int32) ([]StagedUpload, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	prefix := fakeStoreKey(projectID, bucketID, stagingPrefix)
	out := []StagedUpload{}
	for k, obj := range f.objects {
		if strings.HasPrefix(k, prefix) {
			out = append(out, StagedUpload{
				UploadID:     strings.TrimPrefix(k, prefix),
				LastModified: obj.lastModified,
			})
			if limit > 0 && int32(len(out)) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (f *fakeObjectStore) DeleteStagingObject(ctx context.Context, projectID, bucketID, uploadID string) error {
	return f.DeleteObject(ctx, projectID, bucketID, stagingObjectKey(uploadID))
}

// ListObjects reproduces the prefix semantics the real client must have:
// only keys whose "<project>/<bucketID>/" prefix matches exactly, so id
// "bkt_1" never sees "bkt_12".
func (f *fakeObjectStore) ListObjects(_ context.Context, projectID, bucketID string, limit int32) ([]StoredObject, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	prefix := fakeStoreKey(projectID, bucketID, "")
	out := []StoredObject{}
	for k, obj := range f.objects {
		if len(k) > len(prefix) && k[:len(prefix)] == prefix {
			out = append(out, StoredObject{
				Key:          strings.TrimPrefix(k, prefix),
				Size:         obj.size,
				LastModified: obj.lastModified,
			})
			if limit > 0 && int32(len(out)) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (f *fakeObjectStore) size(projectID, bucketID, key string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.objects[fakeStoreKey(projectID, bucketID, key)].size
}
