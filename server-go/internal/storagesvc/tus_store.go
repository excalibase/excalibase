package storagesvc

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	tusd "github.com/tus/tusd/v2/pkg/handler"
	"github.com/tus/tusd/v2/pkg/s3store"
)

// resumablePartSize is the size of every part but the last of a resumable
// upload, whatever sizes the client sends. It is Studio's and the SDK's chunk
// size, so an upload of theirs holds nothing over between requests.
const resumablePartSize int64 = 8 << 20

// s3MinPartBytes is the smallest part the store lets another part follow.
const s3MinPartBytes int64 = 5 << 20

// recordedKey marks, in the upload's stored state, an upload whose object is
// recorded. Only such an upload, or one still taking bytes, may read as it is.
const recordedKey = "excalibaseRecorded"

// ResumableStore is tusd's S3 store made to cut parts of one size. The object
// store refuses to join an upload whose parts differ (all but the last), and
// tusd's store makes a part of whatever one request brought (EXC-1076). Here
// tusd's store is handed exactly what fills the next part, one part at a time:
// what does not fill a part is kept by tusd in the upload's ".part" object,
// where any replica finds it.
type ResumableStore struct {
	base s3store.S3Store
}

// resumableUpload is one upload of the store. It holds no state: every answer
// is read from the object store, so replicas cannot disagree.
type resumableUpload struct {
	store *ResumableStore
	id    string
}

// uploadState is what the object store holds of an upload.
type uploadState struct {
	info  tusd.FileInfo
	parts []int64
}

func (s *ResumableStore) NewUpload(ctx context.Context, info tusd.FileInfo) (tusd.Upload, error) {
	inner, err := s.base.NewUpload(ctx, info)
	if err != nil {
		return nil, err
	}
	created, err := inner.GetInfo(ctx)
	if err != nil {
		return nil, err
	}
	return &resumableUpload{store: s, id: created.ID}, nil
}

func (s *ResumableStore) GetUpload(_ context.Context, id string) (tusd.Upload, error) {
	return &resumableUpload{store: s, id: id}, nil
}

func (s *ResumableStore) AsTerminatableUpload(upload tusd.Upload) tusd.TerminatableUpload {
	return upload.(*resumableUpload)
}

func (s *ResumableStore) AsLengthDeclarableUpload(upload tusd.Upload) tusd.LengthDeclarableUpload {
	return upload.(*resumableUpload)
}

func (s *ResumableStore) AsServableUpload(upload tusd.Upload) tusd.ServableUpload {
	return upload.(*resumableUpload)
}

// open is tusd's store cutting parts of partSize, and its view of the upload.
func (s *ResumableStore) open(ctx context.Context, id string, partSize int64) (s3store.S3Store, tusd.Upload, error) {
	store := s.base
	store.MinPartSize, store.PreferredPartSize = partSize, partSize
	inner, err := store.GetUpload(ctx, id)
	return store, inner, err
}

// parts is the sizes of the parts the store holds, in order; none once joined.
func (s *ResumableStore) parts(ctx context.Context, id string) ([]int64, error) {
	at := strings.LastIndex(id, "+")
	if at < 0 {
		return nil, tusd.ErrNotFound
	}
	input := &s3.ListPartsInput{Bucket: aws.String(s.base.Bucket), Key: aws.String(id[:at]), UploadId: aws.String(id[at+1:])}
	var sizes []int64
	for {
		out, err := s.base.Service.ListParts(ctx, input)
		if err != nil {
			if errors.Is(multipartFault("list parts", err), ErrNoSuchUpload) {
				return nil, nil
			}
			return nil, fmt.Errorf("list parts: %w", err)
		}
		for _, p := range out.Parts {
			sizes = append(sizes, aws.ToInt64(p.Size))
		}
		if !aws.ToBool(out.IsTruncated) {
			return sizes, nil
		}
		input.PartNumberMarker = out.NextPartNumberMarker
	}
}

func (u *resumableUpload) state(ctx context.Context) (uploadState, error) {
	_, inner, err := u.store.open(ctx, u.id, resumablePartSize)
	if err != nil {
		return uploadState{}, err
	}
	info, err := inner.GetInfo(ctx)
	if err != nil {
		return uploadState{}, err
	}
	parts, err := u.store.parts(ctx, u.id)
	if err != nil {
		return uploadState{}, err
	}
	return uploadState{info: info, parts: parts}, nil
}

// partSize is the size this upload's parts have. An upload begun before parts
// had one size goes on with the size of its first.
func (s uploadState) partSize() int64 {
	if len(s.parts) > 0 && s.parts[0] >= s3MinPartBytes {
		return s.parts[0]
	}
	return resumablePartSize
}

// joinable says whether the store will join these parts and what follows them.
func (s uploadState) joinable() bool {
	var held int64
	for i, size := range s.parts {
		held += size
		if size == s.parts[0] && size >= s3MinPartBytes {
			continue
		}
		// Only the upload's true last part may differ, and only by being shorter.
		last := i == len(s.parts)-1 && held == s.info.Size
		if !last || (i > 0 && size > s.parts[0]) {
			return false
		}
	}
	return true
}

func (s uploadState) tail() int64 {
	tail := s.info.Offset
	for _, size := range s.parts {
		tail -= size
	}
	return tail
}

func (u *resumableUpload) GetInfo(ctx context.Context) (tusd.FileInfo, error) {
	_, inner, err := u.store.open(ctx, u.id, resumablePartSize)
	if err != nil {
		return tusd.FileInfo{}, err
	}
	return inner.GetInfo(ctx)
}

// WriteChunk fills one part at a time, in order, so a failure stops at the
// first part that did not land: the offset never counts bytes past a gap.
func (u *resumableUpload) WriteChunk(ctx context.Context, _ int64, src io.Reader) (int64, error) {
	body := bufio.NewReader(src)
	var written int64
	for {
		if _, err := body.Peek(1); err != nil {
			if errors.Is(err, io.EOF) {
				return written, nil
			}
			return written, err
		}
		state, err := u.state(ctx)
		if err != nil {
			return written, err
		}
		size := state.partSize()
		_, inner, err := u.store.open(ctx, u.id, size)
		if err != nil {
			return written, err
		}
		n, err := inner.WriteChunk(ctx, state.info.Offset, io.LimitReader(body, size-state.tail()))
		written += n
		if err != nil || n == 0 {
			return written, err
		}
	}
}

// FinishUpload joins the parts.
func (u *resumableUpload) FinishUpload(ctx context.Context) error {
	state, err := u.state(ctx)
	if err != nil {
		return err
	}
	_, inner, err := u.store.open(ctx, u.id, state.partSize())
	if err != nil {
		return err
	}
	return inner.FinishUpload(ctx)
}

func (u *resumableUpload) Terminate(ctx context.Context) error {
	store, inner, err := u.store.open(ctx, u.id, resumablePartSize)
	if err != nil {
		return err
	}
	return store.AsTerminatableUpload(inner).Terminate(ctx)
}

func (u *resumableUpload) DeclareLength(ctx context.Context, length int64) error {
	store, inner, err := u.store.open(ctx, u.id, resumablePartSize)
	if err != nil {
		return err
	}
	return store.AsLengthDeclarableUpload(inner).DeclareLength(ctx, length)
}

func (u *resumableUpload) GetReader(ctx context.Context) (io.ReadCloser, error) {
	_, inner, err := u.store.open(ctx, u.id, resumablePartSize)
	if err != nil {
		return nil, err
	}
	return inner.GetReader(ctx)
}

func (u *resumableUpload) ServeContent(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	store, inner, err := u.store.open(ctx, u.id, resumablePartSize)
	if err != nil {
		return err
	}
	return store.AsServableUpload(inner).ServeContent(ctx, w, r)
}

// UploadProgress is what a resumable upload still needs.
type UploadProgress int

const (
	// UploadOpen takes more bytes.
	UploadOpen UploadProgress = iota
	// UploadHeld has every byte and no recorded object yet.
	UploadHeld
	// UploadRecorded is done.
	UploadRecorded
	// UploadUnjoinable holds parts the store will never join: it began before
	// parts had one size and was cut off.
	UploadUnjoinable
)

// ResumableProgress reads how far an upload of the composer's store is.
func ResumableProgress(ctx context.Context, upload tusd.Upload) (UploadProgress, tusd.FileInfo, error) {
	u, ok := upload.(*resumableUpload)
	if !ok {
		info, err := upload.GetInfo(ctx)
		return UploadOpen, info, err
	}
	state, err := u.state(ctx)
	switch {
	case err != nil:
		return UploadOpen, tusd.FileInfo{}, err
	case state.info.MetaData[recordedKey] != "":
		return UploadRecorded, state.info, nil
	case !state.joinable():
		return UploadUnjoinable, state.info, nil
	case state.info.Offset == state.info.Size:
		return UploadHeld, state.info, nil
	}
	return UploadOpen, state.info, nil
}

// MarkResumableRecorded notes in the upload's state that its object is recorded.
func MarkResumableRecorded(ctx context.Context, upload tusd.Upload) error {
	u, ok := upload.(*resumableUpload)
	if !ok {
		return nil
	}
	store, inner, err := u.store.open(ctx, u.id, resumablePartSize)
	if err != nil {
		return err
	}
	info, err := inner.GetInfo(ctx)
	if err != nil {
		return err
	}
	if info.MetaData == nil {
		return fmt.Errorf("upload state has no metadata")
	}
	// The map is the one tusd's store writes back: declaring the length it
	// already has is its one way to store the state again.
	info.MetaData[recordedKey] = "1"
	return store.AsLengthDeclarableUpload(inner).DeclareLength(ctx, info.Size)
}

// ForgetRecordedMark drops a mark a client put in its own metadata.
func ForgetRecordedMark(metadata tusd.MetaData) {
	delete(metadata, recordedKey)
}
