// Package strictstoretest is an S3 stand-in that is as strict about multipart
// uploads as the production object store: every part but the last has the same
// size and at least 5 MiB. A store that accepts uneven parts hid a lost upload
// (EXC-1076), so resumable uploads are tested against this one.
package strictstoretest

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// MinPartSize is the smallest part that may be followed by another.
const MinPartSize = 5 << 20

const contentType = "Content-Type"

type object struct {
	data     []byte
	mime     string
	modified time.Time
}

type upload struct {
	key       string
	mime      string
	initiated time.Time
	parts     map[int]part
}

// part keeps its tag, so that a listing does not hash every byte again.
type part struct {
	data []byte
	tag  string
}

// Store holds one bucket in memory.
type Store struct {
	URL string

	mu      sync.Mutex
	objects map[string]object
	uploads map[string]*upload
	next    int
	now     func() time.Time
	fail    map[string]int
}

// Start serves a new empty store until the test ends.
func Start(t testing.TB) *Store {
	t.Helper()
	s := &Store{objects: map[string]object{}, uploads: map[string]*upload{}, now: time.Now, fail: map[string]int{}}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	s.URL = server.URL
	return s
}

// The operations Fail can break.
const (
	Complete   = "complete"
	UploadPart = "upload-part"
	PutObject  = "put-object"
	CopyObject = "copy-object"
	ListParts  = "list-parts"
)

// Fail makes the next n calls of an operation answer 400, which no client retries.
func (s *Store) Fail(operation string, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[operation] = n
}

// SetClock sets the time new objects and uploads are dated with.
func (s *Store) SetClock(now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
}

// Object is the bytes held at a key.
func (s *Store) Object(key string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[key]
	return o.data, ok
}

// Keys lists the keys of all objects.
func (s *Store) Keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return sortedKeys(s.objects)
}

// OpenUploads is the number of multipart uploads still holding parts.
func (s *Store) OpenUploads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.uploads)
}

// PutRawPart stores a part of the upload for key, as an earlier release would have.
func (s *Store) PutRawPart(key string, number int, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.uploads {
		if u.key == key {
			u.parts[number] = part{data: data, tag: etag(data)}
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func etag(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

func refuse(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set(contentType, "application/xml")
	w.WriteHeader(status)
	fmt.Fprintf(w, "<Error><Code>%s</Code><Message>%s</Message></Error>", code, message)
}

func answer(w http.ResponseWriter, body any) {
	w.Header().Set(contentType, "application/xml")
	_ = xml.NewEncoder(w).Encode(body)
}

// body reads a request body, undoing the SDK's aws-chunked framing.
func body(r *http.Request) ([]byte, error) {
	if !strings.Contains(r.Header.Get("Content-Encoding"), "aws-chunked") &&
		!strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
		return io.ReadAll(r.Body)
	}
	br := bufio.NewReader(r.Body)
	var out bytes.Buffer
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		head, _, _ := strings.Cut(strings.TrimSpace(line), ";")
		n, err := strconv.ParseInt(head, 16, 64)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return out.Bytes(), nil
		}
		if _, err := io.CopyN(&out, br, n); err != nil {
			return nil, err
		}
		if _, err := br.Discard(2); err != nil {
			return nil, err
		}
	}
}

func (s *Store) broken(w http.ResponseWriter, operation string) bool {
	if s.fail[operation] <= 0 {
		return false
	}
	s.fail[operation]--
	refuse(w, http.StatusBadRequest, "InjectedFailure", operation+" failed")
	return true
}

func (s *Store) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var data []byte
	if r.Method == http.MethodPut || r.Method == http.MethodPost {
		var err error
		if data, err = body(r); err != nil {
			refuse(w, http.StatusBadRequest, "IncompleteBody", err.Error())
			return
		}
	}
	_, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	q := r.URL.Query()
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case q.Has("uploadId"):
		s.serveUpload(w, r, q, data)
	case q.Has("uploads") && r.Method == http.MethodPost:
		s.create(w, r, key)
	case q.Has("uploads"):
		s.listUploads(w, q.Get("prefix"))
	case q.Has("delete"):
		s.deleteMany(w, data)
	case key == "" && r.Method == http.MethodGet:
		s.listObjects(w, q.Get("prefix"))
	case r.Method == http.MethodPut:
		s.put(w, r, key, data)
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		s.get(w, r, key)
	case r.Method == http.MethodDelete:
		delete(s.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		refuse(w, http.StatusNotImplemented, "NotImplemented", r.Method)
	}
}

func (s *Store) put(w http.ResponseWriter, r *http.Request, key string, data []byte) {
	if source := r.Header.Get("X-Amz-Copy-Source"); source != "" {
		if s.broken(w, CopyObject) {
			return
		}
		decoded, err := url.PathUnescape(source)
		if err != nil {
			decoded = source
		}
		_, from, _ := strings.Cut(strings.TrimPrefix(decoded, "/"), "/")
		o, ok := s.objects[from]
		if !ok {
			refuse(w, http.StatusNotFound, "NoSuchKey", "no such key")
			return
		}
		o.modified = s.now()
		s.objects[key] = o
		answer(w, struct {
			XMLName xml.Name `xml:"CopyObjectResult"`
			ETag    string
		}{ETag: etag(o.data)})
		return
	}
	if s.broken(w, PutObject) {
		return
	}
	s.objects[key] = object{data: data, mime: r.Header.Get(contentType), modified: s.now()}
	w.Header().Set("ETag", etag(data))
}

func (s *Store) get(w http.ResponseWriter, r *http.Request, key string) {
	o, ok := s.objects[key]
	if !ok {
		refuse(w, http.StatusNotFound, "NoSuchKey", "no such key")
		return
	}
	w.Header().Set(contentType, o.mime)
	w.Header().Set("Content-Length", strconv.Itoa(len(o.data)))
	w.Header().Set("Last-Modified", o.modified.UTC().Format(http.TimeFormat))
	w.Header().Set("ETag", etag(o.data))
	if r.Method == http.MethodGet {
		_, _ = w.Write(o.data)
	}
}

func (s *Store) create(w http.ResponseWriter, r *http.Request, key string) {
	s.next++
	id := "mp" + strconv.Itoa(s.next)
	s.uploads[id] = &upload{key: key, mime: r.Header.Get(contentType), initiated: s.now(), parts: map[int]part{}}
	answer(w, struct {
		XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
		UploadId string
	}{UploadId: id})
}

func (s *Store) serveUpload(w http.ResponseWriter, r *http.Request, q url.Values, data []byte) {
	id := q.Get("uploadId")
	u, ok := s.uploads[id]
	if !ok {
		refuse(w, http.StatusNotFound, "NoSuchUpload", "no such upload")
		return
	}
	switch r.Method {
	case http.MethodPut:
		if s.broken(w, UploadPart) {
			return
		}
		number, _ := strconv.Atoi(q.Get("partNumber"))
		u.parts[number] = part{data: data, tag: etag(data)}
		w.Header().Set("ETag", u.parts[number].tag)
	case http.MethodGet:
		s.listParts(w, u, q.Get("part-number-marker"))
	case http.MethodDelete:
		delete(s.uploads, id)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodPost:
		s.complete(w, id, u, data)
	}
}

func numbers(parts map[int]part) []int {
	out := make([]int, 0, len(parts))
	for n := range parts {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

type listedPart struct {
	PartNumber int
	ETag       string
	Size       int
}

func (s *Store) listParts(w http.ResponseWriter, u *upload, marker string) {
	if s.broken(w, ListParts) {
		return
	}
	after, _ := strconv.Atoi(marker)
	var parts []listedPart
	for _, n := range numbers(u.parts) {
		if n > after {
			parts = append(parts, listedPart{PartNumber: n, ETag: u.parts[n].tag, Size: len(u.parts[n].data)})
		}
	}
	answer(w, struct {
		XMLName     xml.Name `xml:"ListPartsResult"`
		IsTruncated bool
		Part        []listedPart
	}{Part: parts})
}

func (s *Store) complete(w http.ResponseWriter, id string, u *upload, data []byte) {
	if s.broken(w, Complete) {
		return
	}
	var request struct {
		Part []struct {
			PartNumber int
			ETag       string
		}
	}
	if err := xml.Unmarshal(data, &request); err != nil || len(request.Part) == 0 {
		refuse(w, http.StatusBadRequest, "MalformedXML", "no parts")
		return
	}
	var joined []byte
	for i, p := range request.Part {
		held, ok := u.parts[p.PartNumber]
		if !ok || held.tag != p.ETag {
			refuse(w, http.StatusBadRequest, "InvalidPart", "One or more of the specified parts could not be found.")
			return
		}
		last := i == len(request.Part)-1
		if !last && len(held.data) < MinPartSize {
			refuse(w, http.StatusBadRequest, "EntityTooSmall", "Your proposed upload is smaller than the minimum allowed object size.")
			return
		}
		first := len(u.parts[request.Part[0].PartNumber].data)
		if (!last && len(held.data) != first) || (last && len(held.data) > first) {
			refuse(w, http.StatusBadRequest, "InvalidPart", "All non-trailing parts must have the same length.")
			return
		}
		joined = append(joined, held.data...)
	}
	// A joined object is dated from the start of its upload, as S3 dates it.
	s.objects[u.key] = object{data: joined, mime: u.mime, modified: u.initiated}
	delete(s.uploads, id)
	answer(w, struct {
		XMLName xml.Name `xml:"CompleteMultipartUploadResult"`
		ETag    string
	}{ETag: etag(joined)})
}

func (s *Store) listUploads(w http.ResponseWriter, prefix string) {
	type listed struct {
		Key       string
		UploadId  string
		Initiated string
	}
	var out []listed
	for _, id := range sortedKeys(s.uploads) {
		if u := s.uploads[id]; strings.HasPrefix(u.key, prefix) {
			out = append(out, listed{Key: u.key, UploadId: id, Initiated: u.initiated.UTC().Format(time.RFC3339)})
		}
	}
	answer(w, struct {
		XMLName xml.Name `xml:"ListMultipartUploadsResult"`
		Upload  []listed
	}{Upload: out})
}

func (s *Store) listObjects(w http.ResponseWriter, prefix string) {
	type listed struct {
		Key          string
		Size         int
		LastModified string
	}
	var out []listed
	for _, key := range sortedKeys(s.objects) {
		if strings.HasPrefix(key, prefix) {
			o := s.objects[key]
			out = append(out, listed{Key: key, Size: len(o.data), LastModified: o.modified.UTC().Format(time.RFC3339)})
		}
	}
	answer(w, struct {
		XMLName  xml.Name `xml:"ListBucketResult"`
		Contents []listed
	}{Contents: out})
}

func (s *Store) deleteMany(w http.ResponseWriter, data []byte) {
	var request struct {
		Object []struct{ Key string }
	}
	if err := xml.Unmarshal(data, &request); err != nil {
		refuse(w, http.StatusBadRequest, "MalformedXML", err.Error())
		return
	}
	for _, o := range request.Object {
		delete(s.objects, o.Key)
	}
	answer(w, struct {
		XMLName xml.Name `xml:"DeleteResult"`
	}{})
}

// Remove drops an object, as a collector would.
func (s *Store) Remove(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.objects, key)
}
