package handler

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

// storageBackendStub is an S3 stand-in for the storage handler tests. Confirm
// now reads the object back before recording it, so the tests need a blob
// plane that can be told what it holds — an unreachable endpoint can only
// ever answer "failed".
type storageBackendStub struct {
	mu      sync.Mutex
	objects map[string]stubStoredObject
	deleted []string
}

type stubStoredObject struct {
	size     int64
	mimeType string
	written  time.Time
	data     []byte
}

func newStorageBackendStub() *storageBackendStub {
	return &storageBackendStub{objects: map[string]stubStoredObject{}}
}

// put makes the stub hold key with the given size and content type.
func (b *storageBackendStub) put(key string, size int64, mimeType string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.objects[key] = stubStoredObject{size: size, mimeType: mimeType}
}

func (b *storageBackendStub) lookup(path string) (stubStoredObject, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for key, obj := range b.objects {
		if strings.HasSuffix(path, "/"+key) {
			return obj, true
		}
	}
	return stubStoredObject{}, false
}

// copy mirrors the store's server-side copy. The stub holds bucket-relative
// keys, so the destination is whatever follows "/buckets/<bucketId>/".
func (b *storageBackendStub) copy(source, destinationPath string) {
	decoded, err := url.PathUnescape(source)
	if err != nil {
		decoded = source
	}
	obj, ok := b.lookup(decoded)
	if !ok {
		return
	}
	_, after, found := strings.Cut(destinationPath, "/buckets/")
	if !found {
		return
	}
	_, key, found := strings.Cut(after, "/")
	if !found || key == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.objects[key] = obj
}

// writeListing answers ListObjectsV2 over the bucket-relative keys the stub
// holds, matching only the part of the prefix that reaches inside the bucket.
func (b *storageBackendStub) writeListing(w http.ResponseWriter, prefix string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	relative := ""
	if _, after, found := strings.Cut(prefix, "/buckets/"); found {
		_, relative, _ = strings.Cut(after, "/")
	}
	base := strings.TrimSuffix(prefix, relative)
	var body strings.Builder
	body.WriteString(`<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	for key, obj := range b.objects {
		if !strings.HasPrefix(key, relative) {
			continue
		}
		fmt.Fprintf(&body, "<Contents><Key>%s</Key><Size>%d</Size><LastModified>%s</LastModified></Contents>",
			base+key, obj.size, obj.written.UTC().Format(time.RFC3339))
	}
	body.WriteString(`</ListBucketResult>`)
	w.Header().Set("Content-Type", "application/xml")
	_, _ = w.Write([]byte(body.String()))
}

// putBytes makes the stub hold real bytes under a bucket-relative key.
func (b *storageBackendStub) putBytes(key, mimeType string, data []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.objects[key] = stubStoredObject{size: int64(len(data)), mimeType: mimeType, data: data, written: time.Now()}
}

// relativeKey is the bucket-relative key of a request path.
func relativeKey(path string) string {
	_, after, found := strings.Cut(path, "/buckets/")
	if !found {
		return ""
	}
	_, key, _ := strings.Cut(after, "/")
	decoded, err := url.PathUnescape(key)
	if err != nil {
		return key
	}
	return decoded
}

func (b *storageBackendStub) serveGet(w http.ResponseWriter, r *http.Request) {
	if _, listing := r.URL.Query()["uploads"]; listing {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<ListMultipartUploadsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></ListMultipartUploadsResult>`))
		return
	}
	obj, ok := b.lookup(r.URL.Path)
	if !ok {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`<Error><Code>NoSuchKey</Code><Message>missing</Message></Error>`))
		return
	}
	data := obj.data
	w.Header().Set("Content-Type", obj.mimeType)
	w.Header().Set("ETag", `"stub-etag"`)
	w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
	if rng := r.Header.Get("Range"); rng != "" {
		var from, to int
		if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &from, &to); err != nil || from >= len(data) {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			_, _ = w.Write([]byte(`<Error><Code>InvalidRange</Code><Message>bad range</Message></Error>`))
			return
		}
		if to >= len(data) {
			to = len(data) - 1
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, to, len(data)))
		w.Header().Set("Content-Length", strconv.Itoa(to-from+1))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(data[from : to+1])
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

func (b *storageBackendStub) servePut(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	// The SDK may send the body as aws-chunked when it adds a trailing checksum.
	if strings.Contains(r.Header.Get("Content-Encoding"), "aws-chunked") || r.Header.Get("X-Amz-Content-Sha256") == "STREAMING-UNSIGNED-PAYLOAD-TRAILER" {
		body = decodeAWSChunked(body)
	}
	if key := relativeKey(r.URL.Path); key != "" {
		b.putBytes(key, r.Header.Get("Content-Type"), body)
	}
	w.Header().Set("ETag", `"stub-etag"`)
	w.WriteHeader(http.StatusOK)
}

// decodeAWSChunked strips the chunk framing of an aws-chunked body.
func decodeAWSChunked(in []byte) []byte {
	var out []byte
	for len(in) > 0 {
		line, rest, found := bytes.Cut(in, []byte("\r\n"))
		if !found {
			break
		}
		sizeHex, _, _ := bytes.Cut(line, []byte(";"))
		n, err := strconv.ParseInt(string(sizeHex), 16, 64)
		if err != nil || n == 0 || int64(len(rest)) < n {
			break
		}
		out = append(out, rest[:n]...)
		in = rest[n:]
		in = bytes.TrimPrefix(in, []byte("\r\n"))
	}
	return out
}

func (b *storageBackendStub) deletedKeys() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.deleted...)
}

func (b *storageBackendStub) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if source := r.Header.Get("X-Amz-Copy-Source"); source != "" {
			b.copy(source, r.URL.Path)
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<CopyObjectResult><ETag>"stub-etag"</ETag></CopyObjectResult>`))
			return
		}
		if r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2" {
			b.writeListing(w, r.URL.Query().Get("prefix"))
			return
		}
		if _, starting := r.URL.Query()["uploads"]; starting && r.Method == http.MethodPost {
			// The stub keeps no multipart state: a resumable upload that reaches the store fails,
			// the way a store fault does, with an error that names the store's own address.
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`<Error><Code>InternalError</Code><Message>https://acct123.r2.cloudflarestorage.com/` + testPlatformBucket + `/projects/p/buckets/bkt_x</Message></Error>`))
			return
		}
		switch r.Method {
		case http.MethodGet:
			b.serveGet(w, r)
		case http.MethodPut:
			b.servePut(w, r)
		case http.MethodHead:
			obj, ok := b.lookup(r.URL.Path)
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.FormatInt(obj.size, 10))
			w.Header().Set("Content-Type", obj.mimeType)
			w.Header().Set("ETag", `"stub-etag"`)
			if !obj.written.IsZero() {
				w.Header().Set("Last-Modified", obj.written.Format(http.TimeFormat))
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			b.mu.Lock()
			b.deleted = append(b.deleted, r.URL.Path)
			for key := range b.objects {
				if strings.HasSuffix(r.URL.Path, "/"+key) {
					delete(b.objects, key)
					break
				}
			}
			b.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}
}

// newStubbedStorageService wires a storage service onto the stub backend.
func newStubbedStorageService(t *testing.T, store storagesvc.BucketStore, backend *storageBackendStub, quota map[string]int64) *storagesvc.Service {
	t.Helper()
	srv := httptest.NewServer(backend.handler())
	t.Cleanup(srv.Close)
	r2, err := storagesvc.NewR2Client(storagesvc.R2Config{
		AccessKeyID: "k", SecretAccessKey: "s",
		Endpoint: srv.URL, Bucket: testPlatformBucket,
	})
	if err != nil {
		t.Fatalf("r2 client: %v", err)
	}
	svc := storagesvc.NewService(store, r2, quota)
	signer, err := storagesvc.NewLinkSigner(testLinkOrigin, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("link signer: %v", err)
	}
	svc.SetLinkSigner(signer)
	return svc
}

// testLinkOrigin is the platform's own address in the handler tests.
const testLinkOrigin = "https://api.example.test"
