package s3gateway_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/s3gateway"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

const stagingPath = "/staging/"

// stage is the store taking bytes on a staging link: only a body of exactly
// the signed length lands, as the real store insists.
func (w *world) stage(rw http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, stagingPath)
	want, _ := strconv.ParseInt(r.Header.Get("Content-Length"), 10, 64)
	body, err := io.ReadAll(r.Body)
	// The store insists on the signed length as a length: a body sent chunked
	// has none, whatever it holds, and is refused.
	chunked := r.ContentLength != want || len(r.TransferEncoding) > 0
	if err != nil || chunked || int64(len(body)) != want || !strings.HasPrefix(r.URL.Path, stagingPath) {
		rw.WriteHeader(http.StatusBadRequest)
		return
	}
	w.mu.Lock()
	w.staged[id] = body
	w.stageHits++
	w.mu.Unlock()
	rw.WriteHeader(http.StatusOK)
}

func (w *world) stagedCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.staged)
}

func (w *world) body(project, bucket, name string) ([]byte, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	body, ok := w.bodies[project+"/"+bucket+"/"+name]
	return body, ok
}

func (w *world) S3BeginPut(_ context.Context, project, bucket, _ string, req storagesvc.S3PutRequest) (*storagesvc.S3PutTicket, error) {
	w.record(project)
	if !w.hasBucket(project, bucket) {
		return nil, storagesvc.ErrBucketNotFound
	}
	if req.Size < 0 {
		return nil, &storagesvc.ValidationError{Msg: "size must not be negative"}
	}
	if w.maxObject > 0 && req.Size > w.maxObject {
		return nil, storagesvc.ErrEntityTooLarge
	}
	w.mu.Lock()
	w.uploads++
	id := fmt.Sprintf("upl_%d", w.uploads)
	w.mu.Unlock()
	return &storagesvc.S3PutTicket{
		UploadID: id, URL: w.storeAt + stagingPath + project + "/" + bucket + "/" + id,
		Headers: map[string]string{"Content-Type": req.MimeType, "Content-Length": strconv.FormatInt(req.Size, 10)},
	}, nil
}

func (w *world) S3ConfirmPut(_ context.Context, project, bucket, _, _ string, done storagesvc.S3PutDone) (*storagesvc.S3Object, error) {
	name, uploadID, metadata := done.Key, done.UploadID, done.Metadata
	w.record(project)
	w.mu.Lock()
	id := project + "/" + bucket + "/" + uploadID
	body, ok := w.staged[id]
	delete(w.staged, id)
	w.mu.Unlock()
	if !ok {
		return nil, storagesvc.ErrObjectNotFound
	}
	w.putWithMetadata(project, bucket, name, body, metadata)
	return &storagesvc.S3Object{Key: name, Size: int64(len(body)), ETag: `"etag-` + name + `"`, LastModified: time.Unix(1700000300, 0)}, nil
}

func (w *world) S3DiscardPut(_ context.Context, project, bucket, uploadID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.staged, project+"/"+bucket+"/"+uploadID)
	return nil
}

func (w *world) S3Delete(_ context.Context, project, bucket, name string) error {
	w.record(project)
	if !w.hasBucket(project, bucket) {
		return storagesvc.ErrBucketNotFound
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	id := project + "/" + bucket
	rows := w.objects[id][:0:0]
	for _, o := range w.objects[id] {
		if o.Key != name {
			rows = append(rows, o)
		}
	}
	w.objects[id] = rows
	delete(w.bodies, id+"/"+name)
	return nil
}

// authorizeGrant asks the control plane for a grant the way the gateway does,
// for a request the key's owner signed.
func (g *rig) authorizeGrant(t *testing.T, keyID, secret, method, path string) string {
	t.Helper()
	return g.authorizeGrantWith(t, keyID, secret, method, path, "")
}

func (g *rig) authorizeGrantWith(t *testing.T, keyID, secret, method, path, query string) string {
	t.Helper()
	check := sigv4.Check{
		AccessKeyID: keyID, ScopeDate: g.clock.UTC().Format("20060102"), Region: "us-east-1", AmzDate: g.clock.UTC().Format("20060102T150405Z"),
		CanonicalRequest: method + "\n" + path + "\n" + query + "\nhost:x\n\nhost\n" + emptyHash,
	}
	check.Signature = check.SignWith(secret)
	client, err := s3gateway.NewHTTPControl(g.control.URL, func() (string, error) { return "token", nil })
	if err != nil {
		t.Fatal(err)
	}
	grant, err := client.Authenticate(context.Background(), check)
	if err != nil {
		t.Fatal(err)
	}
	return grant.Principal.(string)
}

// controlCall posts a call to the control plane with the gateway's token.
func (g *rig) controlCall(t *testing.T, name, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, g.control.URL+wire.Path+name, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func (g *rig) controlStatus(t *testing.T, name, body string) int {
	t.Helper()
	status, _ := g.controlCall(t, name, body)
	return status
}

// wholeBodies is a store transport that reads every put body to the length the
// request declares and counts the bodies that arrived complete, the way a real
// store does before it finishes an upload, then passes the put on. Go's HTTP client alone cannot show
// this: on a body that ends in an error it drops the connection with the bytes
// still in its buffer, so the store never sees the request either way.
type wholeBodies struct {
	mu       sync.Mutex
	complete int
	next     http.RoundTripper
}

func (w *wholeBodies) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPut && req.Body != nil {
		whole := make([]byte, req.ContentLength)
		if _, err := io.ReadFull(req.Body, whole); err != nil {
			return nil, err
		}
		w.mu.Lock()
		w.complete++
		w.mu.Unlock()
		req.Body = io.NopCloser(bytes.NewReader(whole))
	}
	return w.next.RoundTrip(req)
}

func (w *wholeBodies) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.complete
}

func countingWholeBodies(into **wholeBodies) rigOption {
	return func(cfg *s3gateway.Config) {
		recorder := &wholeBodies{next: cfg.Store.Transport}
		*into = recorder
		cfg.Store = &http.Client{Transport: recorder}
	}
}
