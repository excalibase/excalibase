package storagesvc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

// loadBucketFormat is how a failed bucket read is worded in the errors of this file.
const loadBucketFormat = "load bucket: %w"

// downloadLinkTTL is how long a private download link reads.
const downloadLinkTTL = 5 * time.Minute

// MaxOwnHostPutBytes is the largest body one upload link takes. The edge in
// front of the platform bounds a single request (a hosted edge at 100 MB), so
// a bigger file goes up in parts through the resumable route, whose requests
// are small.
const MaxOwnHostPutBytes int64 = 64 * 1024 * 1024

// maxConcurrentUploads bounds the bodies streaming through one process at a
// time. Each holds one part (streamPartSize) in memory, so this is the ceiling:
// 32 x 8 MiB = 256 MiB per pod.
const maxConcurrentUploads = 32

var (
	// errLinksUnset is a wiring fault: no link signer was configured.
	errLinksUnset = errors.New("links are not configured")
	// ErrUploadBusy asks the client to try again: this process is streaming as
	// many uploads as it holds.
	ErrUploadBusy = errors.New("too many uploads in progress; retry shortly")
)

// SetLinkSigner installs the signer every customer link comes from.
func (s *Service) SetLinkSigner(l *LinkSigner) { s.links = l }

// TryAcquireUploadSlot takes one of the process's upload slots, which the
// single PUT and every part of a resumable upload share, or says the process is
// full. The returned function gives the slot back.
func (s *Service) TryAcquireUploadSlot() (func(), error) {
	select {
	case s.uploadSlots <- struct{}{}:
		return func() { <-s.uploadSlots }, nil
	default:
		return nil, ErrUploadBusy
	}
}

// Links is the signer, for the layers that must seal ids with the same key.
func (s *Service) Links() *LinkSigner { return s.links }

// ReadRequest is what a reader asks of an object.
type ReadRequest struct {
	Range    string // the Range header, "" for the whole object
	HeadOnly bool   // headers only
}

func (s *Service) streamer() (ObjectStreamer, error) {
	if s.objects == nil {
		return nil, errObjectStoreUnset
	}
	streamer, ok := s.objects.(ObjectStreamer)
	if !ok {
		return nil, errors.New("the object store cannot stream")
	}
	return streamer, nil
}

func (s *Service) openObject(ctx context.Context, projectID, bucketID, key string, rr ReadRequest) (*StreamedObject, error) {
	streamer, err := s.streamer()
	if err != nil {
		return nil, err
	}
	if rr.HeadOnly {
		stat, err := s.objects.HeadObject(ctx, projectID, bucketID, key)
		if err != nil {
			return nil, err
		}
		return &StreamedObject{ContentLength: stat.Size, ContentType: stat.ContentType, ETag: stat.ETag, LastModified: stat.LastModified}, nil
	}
	return streamer.GetStream(ctx, projectID, bucketID, key, rr.Range)
}

// SignedRead is the query of a download link as the route received it.
type SignedRead struct {
	Exp      string
	Sig      string
	Download bool
}

// OpenSigned reads an object for a private download link. The bucket name in
// the path is resolved to the id it holds now; a link minted for a bucket that
// no longer exists, or for another one, fails the signature. Every refusal is
// the one ErrObjectNotFound, so an answer does not say which part was wrong.
func (s *Service) OpenSigned(ctx context.Context, projectID, bucketName, key string, link SignedRead, rr ReadRequest) (*StreamedObject, error) {
	if s.links == nil {
		return nil, errLinksUnset
	}
	if !readableName(bucketName, key) {
		return nil, ErrObjectNotFound
	}
	bucket, err := s.store.GetBucket(ctx, projectID, bucketName)
	if err != nil {
		return nil, fmt.Errorf(loadBucketFormat, err)
	}
	if bucket == nil || bucket.Status == BucketStatusDeleting {
		return nil, ErrObjectNotFound
	}
	if s.links.VerifyDownload(projectID, bucket.ID, key, link.Exp, link.Download, link.Sig) != nil {
		return nil, ErrObjectNotFound
	}
	return s.openObject(ctx, projectID, bucket.ID, key, rr)
}

// readableName says whether the names in a link could name an object at all. One that could not is refused
// before anything is looked up, so the database never fails on it for one project and not another (EXC-1209).
func readableName(bucketName, key string) bool {
	return validateBucketName(bucketName) == nil && validateObjectKey(key) == nil
}

// OpenPublic reads an object of a public bucket by the bucket's name.
func (s *Service) OpenPublic(ctx context.Context, projectID, bucketName, key string, rr ReadRequest) (*StreamedObject, error) {
	if !readableName(bucketName, key) {
		return nil, ErrObjectNotFound
	}
	bucket, err := s.store.GetBucket(ctx, projectID, bucketName)
	if err != nil {
		return nil, fmt.Errorf(loadBucketFormat, err)
	}
	return s.openPublicObject(ctx, projectID, bucket, key, rr)
}

// OpenPublicOrigin reads a public object by the store key layout older public
// links carry (projects/<project>/buckets/<bucket id>/<key>), so links already
// handed out keep working. It answers only for an object of an active public
// bucket of that project; every other case is the same ErrObjectNotFound.
func (s *Service) OpenPublicOrigin(ctx context.Context, projectID, bucketID, key string, rr ReadRequest) (*StreamedObject, error) {
	if validateObjectKey(key) != nil {
		return nil, ErrObjectNotFound
	}
	buckets, err := s.store.ListBuckets(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("list buckets for the public origin: %w", err)
	}
	for i := range buckets {
		if buckets[i].ID == bucketID {
			return s.openPublicObject(ctx, projectID, &buckets[i], key, rr)
		}
	}
	return nil, ErrObjectNotFound
}

func (s *Service) openPublicObject(ctx context.Context, projectID string, bucket *Bucket, key string, rr ReadRequest) (*StreamedObject, error) {
	if bucket == nil || !bucket.Public || bucket.Status == BucketStatusDeleting {
		return nil, ErrObjectNotFound
	}
	obj, err := s.store.GetObject(ctx, bucket.ID, key)
	if err != nil {
		return nil, fmt.Errorf("load object for a public read: %w", err)
	}
	if obj == nil {
		return nil, ErrObjectNotFound
	}
	return s.openObject(ctx, projectID, bucket.ID, key, rr)
}

// UploadLinkBody is an upload link as the route received it: the values the
// signature covers, plus the body to store.
type UploadLinkBody struct {
	UploadID string
	MimeType string
	Size     int64
	Exp      string
	Sig      string
	Body     io.Reader
}

// ReceiveUpload checks an upload link and streams its body onto the upload's
// staging key. Nothing is recorded: the client confirms next, and the confirm
// reads the stored size and type back and applies the bucket's limits and the
// quota, exactly as for any upload. The link was minted after the declared
// size, type and quota were checked (SignUploadURL), and it pins them: a body
// of any other length is deleted and refused.
func (s *Service) ReceiveUpload(ctx context.Context, projectID, bucketName string, up UploadLinkBody) error {
	if s.links == nil {
		return errLinksUnset
	}
	if validateBucketName(bucketName) != nil {
		return ErrObjectNotFound
	}
	bucket, err := s.uploadTarget(ctx, projectID, bucketName)
	if errors.Is(err, ErrBucketNotFound) || errors.Is(err, ErrBucketDeleting) {
		return ErrObjectNotFound
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBucketUnread, err)
	}
	if up.Size <= 0 || up.Size > MaxOwnHostPutBytes ||
		s.links.VerifyUpload(projectID, bucket.ID, up.UploadID, up.MimeType, up.Size, up.Exp, up.Sig) != nil {
		return ErrObjectNotFound
	}
	streamer, err := s.streamer()
	if err != nil {
		return err
	}
	release, err := s.TryAcquireUploadSlot()
	if err != nil {
		return err
	}
	defer release()
	counted := &countingReader{r: io.LimitReader(up.Body, up.Size+1)}
	key := stagingObjectKey(up.UploadID)
	if err := streamer.PutStream(ctx, projectID, bucket.ID, key, up.MimeType, counted); err != nil {
		_ = s.objects.DeleteStagingObject(context.WithoutCancel(ctx), projectID, bucket.ID, up.UploadID)
		return fmt.Errorf("store upload: %w", err)
	}
	if counted.n != up.Size {
		_ = s.objects.DeleteStagingObject(context.WithoutCancel(ctx), projectID, bucket.ID, up.UploadID)
		return invalidf("the body is %d bytes but the link was made for %d", counted.n, up.Size)
	}
	return nil
}

// countingReader counts what passed through it.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
