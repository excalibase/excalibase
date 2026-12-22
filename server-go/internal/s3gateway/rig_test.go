package s3gateway_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awscreds "github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/s3gateway"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/go-chi/chi/v5"
)

const (
	readKeyID  = "EXS3READERKEY00000"
	readSecret = "plainly-fake-secret-for-reader"
	rwdKeyID   = "EXS3WRITERKEY00000"
	rwdSecret  = "plainly-fake-secret-for-writer"
	otherKeyID = "EXS3OTHERPROJECT000"
	otherSec   = "plainly-fake-secret-for-other"
	allKeyID   = "EXS3ALLPOWERS000000"
	allSecret  = "plainly-fake-secret-for-all"
)

type keyRecord struct {
	key    *s3keys.Key
	secret string
}

// world is the control plane's side of the rig: keys, buckets and objects of
// two projects, answered through the real S3 gateway handler.
type world struct {
	mu      sync.Mutex
	keys    map[string]*keyRecord
	buckets map[string][]storagesvc.Bucket // project -> buckets
	objects map[string][]storagesvc.Object // project/bucket -> rows, sorted
	bodies  map[string][]byte              // project/bucket/key -> bytes
	asked   []string                       // project of every storage call
	staged  map[string][]byte              // project/bucket/uploadID -> bytes put on a staging link
	// uploadsByID are the open multipart uploads.
	uploadsByID map[string]*fakeUpload
	uploads     int
	// maxObject refuses a larger object at the start of a put, like a bucket's size cap.
	maxObject int64
	// stageHits counts the staging links the store was given bytes on.
	stageHits int
	storeAt   string
	// linkSuffix rides on every read link, as a presigned link's query does.
	linkSuffix string
}

func key(id, secret, project string, buckets []string, perms s3keys.Permissions) *keyRecord {
	return &keyRecord{secret: secret, key: &s3keys.Key{ID: "s3k_" + id, ProjectID: project, AccessKeyID: id, Buckets: buckets, Permissions: perms}}
}

func newWorld() *world {
	w := &world{
		keys: map[string]*keyRecord{},
		buckets: map[string][]storagesvc.Bucket{
			"proj-1": {{Name: "photos", CreatedAt: time.Unix(1700000000, 0)}, {Name: "backups", CreatedAt: time.Unix(1700000100, 0)}},
			"proj-2": {{Name: "secrets-of-others", CreatedAt: time.Unix(1700000200, 0)}},
		},
		objects:     map[string][]storagesvc.Object{},
		bodies:      map[string][]byte{},
		staged:      map[string][]byte{},
		uploadsByID: map[string]*fakeUpload{},
	}
	w.keys[readKeyID] = key(readKeyID, readSecret, "proj-1", nil, s3keys.Permissions{Read: true})
	w.keys[rwdKeyID] = key(rwdKeyID, rwdSecret, "proj-1", []string{"photos"}, s3keys.Permissions{Read: true, Write: true})
	w.keys[otherKeyID] = key(otherKeyID, otherSec, "proj-2", nil, s3keys.Permissions{Read: true, Write: true, Delete: true})
	w.keys[allKeyID] = key(allKeyID, allSecret, "proj-1", nil, s3keys.Permissions{Read: true, Write: true, Delete: true})
	return w
}

func (w *world) put(project, bucket, name string, body []byte) {
	w.putWithMetadata(project, bucket, name, body, nil)
}

// putWithMetadata stores an object as a put does: a key already there is replaced, metadata and all.
func (w *world) putWithMetadata(project, bucket, name string, body []byte, metadata map[string]string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	id := project + "/" + bucket
	kept := w.objects[id][:0:0]
	for _, o := range w.objects[id] {
		if o.Key != name {
			kept = append(kept, o)
		}
	}
	w.objects[id] = append(kept, storagesvc.Object{
		Key: name, Size: int64(len(body)), ETag: `"etag-` + name + `"`, MimeType: "text/plain", UpdatedAt: time.Unix(1700000300, 0).UTC(),
		UserMetadata: metadata,
	})
	sort.Slice(w.objects[id], func(i, j int) bool { return w.objects[id][i].Key < w.objects[id][j].Key })
	w.bodies[id+"/"+name] = body
}

func (w *world) revoke(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.keys, id)
}

func (w *world) record(project string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asked = append(w.asked, project)
}

func (w *world) storageCalls() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.asked...)
}

func (w *world) find(id string) *keyRecord {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.keys[id]
}

// Authenticate and Access are the key service's two questions.
func (w *world) Authenticate(_ context.Context, check sigv4.Check) (*s3keys.Key, []byte, error) {
	rec := w.find(check.AccessKeyID)
	if rec == nil {
		return nil, nil, sigv4.ErrDenied
	}
	if _, ok := sigv4.VerifyWithSecret(rec.secret, check); !ok {
		return nil, nil, sigv4.ErrDenied
	}
	return rec.key, s3keys.GrantKey(rec.secret), nil
}

func (w *world) Access(_ context.Context, id, bucket string, op s3keys.Operation) (*s3keys.Key, []byte, error) {
	rec := w.find(id)
	if rec == nil {
		return nil, nil, s3keys.ErrUnknownKey
	}
	if !rec.key.Permits(bucket, op) {
		return nil, nil, s3keys.ErrNotPermitted
	}
	return rec.key, s3keys.GrantKey(rec.secret), nil
}

func (w *world) ListBuckets(_ context.Context, project string) ([]storagesvc.Bucket, error) {
	w.record(project)
	return w.buckets[project], nil
}

func (w *world) hasBucket(project, name string) bool {
	for _, b := range w.buckets[project] {
		if b.Name == name {
			return true
		}
	}
	return false
}

func (w *world) S3List(_ context.Context, project, bucket string, req storagesvc.S3ListRequest) (*storagesvc.S3ListResult, error) {
	w.record(project)
	if !w.hasBucket(project, bucket) {
		return nil, storagesvc.ErrBucketNotFound
	}
	result := &storagesvc.S3ListResult{}
	seen := map[string]bool{}
	for _, o := range w.objects[project+"/"+bucket] {
		if !strings.HasPrefix(o.Key, req.Prefix) || o.Key <= req.StartAfter || o.Key <= req.Token {
			continue
		}
		if i := strings.Index(strings.TrimPrefix(o.Key, req.Prefix), req.Delimiter); req.Delimiter != "" && i >= 0 {
			if p := req.Prefix + strings.TrimPrefix(o.Key, req.Prefix)[:i+len(req.Delimiter)]; !seen[p] {
				seen[p] = true
				result.CommonPrefixes = append(result.CommonPrefixes, p)
			}
			continue
		}
		if req.MaxKeys > 0 && len(result.Objects)+len(result.CommonPrefixes) >= req.MaxKeys {
			result.Truncated, result.NextToken = true, result.Objects[len(result.Objects)-1].Key
			break
		}
		result.Objects = append(result.Objects, storagesvc.NewS3Object(&o))
	}
	return result, nil
}

func (w *world) S3Stat(_ context.Context, project, bucket, name string) (*storagesvc.Object, error) {
	w.record(project)
	if !w.hasBucket(project, bucket) {
		return nil, storagesvc.ErrBucketNotFound
	}
	for _, o := range w.objects[project+"/"+bucket] {
		if o.Key == name {
			return &o, nil
		}
	}
	return nil, storagesvc.ErrObjectNotFound
}

func (w *world) S3ReadURL(ctx context.Context, project, bucket, name string) (string, *storagesvc.Object, error) {
	obj, err := w.S3Stat(ctx, project, bucket, name)
	if err != nil {
		return "", nil, err
	}
	return w.storeAt + "/" + project + "/" + bucket + "/" + name + w.linkSuffix, obj, nil
}

// rig is the gateway, the control plane and the store, each on a port.
type rig struct {
	world    *world
	gateway  *httptest.Server
	control  *httptest.Server
	store    *httptest.Server
	clock    *time.Time
	failures *s3gateway.Failures
}

type rigOption func(*s3gateway.Config)

func newRig(t *testing.T, options ...rigOption) *rig {
	t.Helper()
	w := newWorld()
	store := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, partPath) {
			w.stagePart(rw, r)
			return
		}
		if r.Method == http.MethodPut {
			w.stage(rw, r)
			return
		}
		body, ok := w.bodies[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			rw.WriteHeader(http.StatusNotFound)
			return
		}
		http.ServeContent(rw, r, "", time.Time{}, strings.NewReader(string(body)))
	}))
	w.storeAt = store.URL
	router := chi.NewRouter()
	handler.NewS3GatewayHandler(w, w).Routes(router)
	control := httptest.NewServer(router)
	client, err := s3gateway.NewHTTPControl(control.URL, func() (string, error) { return "token", nil })
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	clockPtr := &now
	failures := s3gateway.NewFailures(ratelimit.NewMemory(), 5, 8)
	cfg := s3gateway.Config{Control: client, Failures: failures, Store: store.Client(), PublicHost: "s3.example.test", Now: func() time.Time { return *clockPtr }}
	for _, option := range options {
		option(&cfg)
	}
	gateway := httptest.NewServer(s3gateway.New(cfg))
	t.Cleanup(func() { gateway.Close(); control.Close(); store.Close() })
	return &rig{world: w, gateway: gateway, control: control, store: store, clock: &now, failures: failures}
}

func trustLoopback() rigOption {
	return func(cfg *s3gateway.Config) {
		_, loopback, _ := net.ParseCIDR("127.0.0.0/8")
		cfg.Trusted = []*net.IPNet{loopback}
	}
}

func (g *rig) client(keyID, secret string) *s3.Client {
	return s3.New(s3.Options{
		Region: "us-east-1", BaseEndpoint: aws.String(g.gateway.URL), UsePathStyle: true,
		Credentials: awscreds.NewStaticCredentialsProvider(keyID, secret, ""), RetryMaxAttempts: 1,
	})
}

func awscredsFor(id, secret string) aws.CredentialsProvider {
	return awscreds.NewStaticCredentialsProvider(id, secret, "")
}
