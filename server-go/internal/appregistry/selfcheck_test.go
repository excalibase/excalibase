package appregistry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// checkRegistry keeps what is pushed under any repository and answers reads and deletes, with switches for misbehaving.
type checkRegistry struct {
	mu          sync.Mutex
	blobs       map[string][]byte
	manifests   map[string][]byte
	deleted     []string
	refusePush  bool
	failReads   bool
	loseContent bool
	keepTag     bool
}

// uploadLocation is where the fake sends every upload: fixed, never taken from the request.
var uploadLocation = "/v2/" + SelfCheckRepository + "/blobs/uploads/u1?state=x"

func (c *checkRegistry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.Header.Get("Authorization") == "" || !strings.HasPrefix(r.URL.Path, "/v2/"+SelfCheckRepository+"/") {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/v2/"+SelfCheckRepository+"/")
	switch {
	case r.Method == http.MethodPost && path == "blobs/uploads/":
		if c.refusePush {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Location", uploadLocation)
		w.WriteHeader(http.StatusAccepted)
	case r.Method == http.MethodPut && strings.HasPrefix(path, "blobs/uploads/"):
		c.blobs[r.URL.Query().Get("digest")], _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusCreated)
	case r.Method == http.MethodPut && strings.HasPrefix(path, "manifests/"):
		c.manifests[strings.TrimPrefix(path, "manifests/")], _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusCreated)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "manifests/"):
		c.serveManifest(w, strings.TrimPrefix(path, "manifests/"))
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "manifests/"):
		c.deleted = append(c.deleted, strings.TrimPrefix(path, "manifests/"))
		if c.keepTag {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// serveManifest answers a tag or the digest of a manifest pushed under a tag.
func (c *checkRegistry) serveManifest(w http.ResponseWriter, reference string) {
	if c.failReads {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	for tag, body := range c.manifests {
		if reference != tag && reference != "sha256:"+sha256Hex(body) {
			continue
		}
		if c.loseContent {
			body = []byte(`{"schemaVersion":2}`)
		}
		_, _ = w.Write(body)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func checkFixture(t *testing.T) (*Client, *checkRegistry) {
	t.Helper()
	registry := &checkRegistry{blobs: map[string][]byte{}, manifests: map[string][]byte{}}
	server := httptest.NewServer(registry)
	t.Cleanup(server.Close)
	issuer, _ := testIssuer(t)
	client, err := NewClient(server.URL, issuer)
	if err != nil {
		t.Fatal(err)
	}
	return client, registry
}

// EXC-677: an operator asks the platform itself whether its registry takes a push and gives it back.
func TestSelfCheck_PushesAnImageReadsItBackAndRemovesItsTag(t *testing.T) {
	client, registry := checkFixture(t)
	at := time.Unix(1_800_000_000, 0)
	digest, err := client.SelfCheck(context.Background(), t.TempDir(), at)
	if err != nil {
		t.Fatal(err)
	}
	if !digestPattern.MatchString(digest) {
		t.Fatalf("digest %q", digest)
	}
	tag, _ := PushTag(digest, at)
	manifest, pushed := registry.manifests[tag]
	if !pushed || len(registry.blobs) != 2 {
		t.Fatalf("pushed manifests %v and %d blobs, want the tag %s and a config and a layer", registry.manifests, len(registry.blobs), tag)
	}
	if "sha256:"+sha256Hex(manifest) != digest {
		t.Error("the digest answered is not the pushed manifest's")
	}
	if len(registry.deleted) != 1 || registry.deleted[0] != tag {
		t.Errorf("deleted %v, want only the probe's own tag", registry.deleted)
	}
}

func TestSelfCheck_SaysWhichStepTheRegistryRefused(t *testing.T) {
	cases := map[string]struct {
		break_ func(*checkRegistry)
		want   string
	}{
		"push":       {func(r *checkRegistry) { r.refusePush = true }, "push"},
		"read back":  {func(r *checkRegistry) { r.loseContent = true }, "read it back"},
		"unreadable": {func(r *checkRegistry) { r.failReads = true }, "read it back"},
		"untag":      {func(r *checkRegistry) { r.keepTag = true }, "remove"},
	}
	for name, tc := range cases {
		client, registry := checkFixture(t)
		tc.break_(registry)
		_, err := client.SelfCheck(context.Background(), t.TempDir(), time.Unix(1_800_000_000, 0))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to name %q", name, err, tc.want)
		}
	}
}

// Two checks a second apart push the same bytes: each must still find its own image.
func TestSelfCheck_ImagesDifferPerRun(t *testing.T) {
	client, _ := checkFixture(t)
	first, err := client.SelfCheck(context.Background(), t.TempDir(), time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	second, err := client.SelfCheck(context.Background(), t.TempDir(), time.Unix(1_800_000_001, 0))
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Error("two runs pushed the same image")
	}
}

func TestSelfCheck_SaysWhenItHasNowhereToLayTheImageOut(t *testing.T) {
	client, registry := checkFixture(t)
	notADirectory := filepath.Join(t.TempDir(), "afile")
	if err := os.WriteFile(notADirectory, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := client.SelfCheck(context.Background(), notADirectory, time.Unix(1_800_000_000, 0))
	if err == nil || !strings.Contains(err.Error(), "lay out the probe image") || len(registry.manifests) != 0 {
		t.Fatalf("err = %v, manifests pushed %d", err, len(registry.manifests))
	}
}
