package s3gateway_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

const partPath = "/mpart/"

type fakeUpload struct {
	project, bucket string
	parts           map[int32][]byte
}

func etagOf(b []byte) string { return fmt.Sprintf(`"%x"`, md5.Sum(b)) }

// stagePart is the store taking one part: exactly the signed length lands.
func (w *world) stagePart(rw http.ResponseWriter, r *http.Request) {
	segments := strings.Split(strings.TrimPrefix(r.URL.Path, partPath), "/")
	want, _ := strconv.ParseInt(r.Header.Get("Content-Length"), 10, 64)
	body, err := io.ReadAll(r.Body)
	number, nerr := strconv.Atoi(segments[len(segments)-1])
	w.mu.Lock()
	defer w.mu.Unlock()
	upload := w.uploadsByID[segments[0]]
	if err != nil || nerr != nil || upload == nil || int64(len(body)) != want {
		rw.WriteHeader(http.StatusBadRequest)
		return
	}
	upload.parts[int32(number)] = body
	rw.Header().Set("ETag", etagOf(body))
	rw.WriteHeader(http.StatusOK)
}

func (w *world) S3CreateMultipart(_ context.Context, project, bucket, _, _, _ string) (*storagesvc.MultipartRef, error) {
	w.record(project)
	if !w.hasBucket(project, bucket) {
		return nil, storagesvc.ErrBucketNotFound
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.uploads++
	id := fmt.Sprintf("upl_mp%d", w.uploads)
	w.uploadsByID[id] = &fakeUpload{project: project, bucket: bucket, parts: map[int32][]byte{}}
	return &storagesvc.MultipartRef{StagingID: id, BackendID: "backend-" + id}, nil
}

func (w *world) upload(project, bucket string, ref storagesvc.MultipartRef) (*fakeUpload, error) {
	upload := w.uploadsByID[ref.StagingID]
	if upload == nil || upload.project != project || upload.bucket != bucket {
		return nil, storagesvc.ErrNoSuchUpload
	}
	return upload, nil
}

func (w *world) S3PartLink(_ context.Context, project, bucket, _ string, ref storagesvc.MultipartRef, number int32, size int64) (string, error) {
	w.record(project)
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := w.upload(project, bucket, ref); err != nil {
		return "", err
	}
	if w.maxObject > 0 && size > w.maxObject {
		return "", storagesvc.ErrEntityTooLarge
	}
	return fmt.Sprintf("%s%s%s/%d", w.storeAt, partPath, ref.StagingID, number), nil
}

func (w *world) S3CompleteMultipart(_ context.Context, project, bucket, _, _ string, done storagesvc.S3Completion) (*storagesvc.S3Object, error) {
	name, ref, parts := done.Key, done.Ref, done.Parts
	w.record(project)
	w.mu.Lock()
	upload, err := w.upload(project, bucket, ref)
	if err != nil {
		w.mu.Unlock()
		return nil, err
	}
	var joined bytes.Buffer
	for _, part := range parts {
		body, ok := upload.parts[part.Number]
		if !ok || etagOf(body) != part.ETag {
			w.mu.Unlock()
			return nil, &storagesvc.ValidationError{Msg: "one or more of the specified parts could not be found"}
		}
		joined.Write(body)
	}
	delete(w.uploadsByID, ref.StagingID)
	w.mu.Unlock()
	w.putWithMetadata(project, bucket, name, joined.Bytes(), done.Metadata)
	return &storagesvc.S3Object{Key: name, Size: int64(joined.Len()), ETag: `"etag-` + name + `"`, LastModified: time.Unix(1700000300, 0)}, nil
}

func (w *world) S3AbortMultipart(_ context.Context, project, bucket string, ref storagesvc.MultipartRef) error {
	w.record(project)
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := w.upload(project, bucket, ref); err != nil {
		return err
	}
	delete(w.uploadsByID, ref.StagingID)
	return nil
}

func (w *world) S3ListParts(_ context.Context, project, bucket string, ref storagesvc.MultipartRef, after, limit int32) (*storagesvc.S3PartsPage, error) {
	w.record(project)
	w.mu.Lock()
	defer w.mu.Unlock()
	upload, err := w.upload(project, bucket, ref)
	if err != nil {
		return nil, err
	}
	numbers := make([]int, 0, len(upload.parts))
	for n := range upload.parts {
		if n > after {
			numbers = append(numbers, int(n))
		}
	}
	sort.Ints(numbers)
	page := &storagesvc.S3PartsPage{}
	for _, n := range numbers {
		if limit > 0 && len(page.Parts) >= int(limit) {
			page.Truncated = true
			break
		}
		body := upload.parts[int32(n)]
		page.Parts = append(page.Parts, storagesvc.S3PartInfo{Number: int32(n), ETag: etagOf(body), Size: int64(len(body)), LastModified: 1700000300})
		page.NextAfter = int32(n)
	}
	return page, nil
}

func (w *world) openUploads() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.uploadsByID)
}

func (w *world) partsOf(stagingID string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if upload := w.uploadsByID[stagingID]; upload != nil {
		return len(upload.parts)
	}
	return 0
}
