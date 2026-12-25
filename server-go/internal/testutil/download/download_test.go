package download

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAManifestIsTriedAgainAfterABrokenConnectionAndABusyServer(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch requests.Add(1) {
		case 1:
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			_ = conn.Close()
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			_, _ = w.Write([]byte("kind: Namespace\n"))
		}
	}))
	defer server.Close()
	var waits []time.Duration

	body, err := manifest(server.URL, func(d time.Duration) { waits = append(waits, d) })

	if err != nil || body != "kind: Namespace\n" {
		t.Fatalf("body %q, err %v", body, err)
	}
	if want := []time.Duration{2 * time.Second, 5 * time.Second}; !slices.Equal(waits, want) {
		t.Fatalf("waited %v, want %v", waits, want)
	}
}

func TestAManifestAnswer(t *testing.T) {
	cases := map[string]struct {
		status   int
		requests int32
	}{
		"not found fails at once":           {status: http.StatusNotFound, requests: 1},
		"refused fails at once":             {status: http.StatusForbidden, requests: 1},
		"a server that stays busy, 3 times": {status: http.StatusBadGateway, requests: 3},
		"rate limited, 3 times":             {status: http.StatusTooManyRequests, requests: 3},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(tc.status)
			}))
			defer server.Close()

			_, err := manifest(server.URL, func(time.Duration) {})

			if err == nil || requests.Load() != tc.requests {
				t.Fatalf("err %v after %d requests, want an error after %d", err, requests.Load(), tc.requests)
			}
		})
	}
}

type copied struct {
	path string
	body string
}

func (c *copied) CopyToContainer(_ context.Context, content []byte, path string, _ int64) error {
	c.path, c.body = path, string(content)
	return nil
}

func TestAManifestGoesIntoTheContainerUnderItsFileName(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("kind: Namespace\n"))
	}))
	defer server.Close()
	container := &copied{}

	path := ManifestInto(context.Background(), t, container, server.URL+"/releases/operator-1.2.yaml")

	if path != "/tmp/operator-1.2.yaml" || container.path != path || container.body != "kind: Namespace\n" {
		t.Fatalf("path %q, copied %q to %q", path, container.body, container.path)
	}
}

// A release manifest handed to kubectl or http.Get as a URL is downloaded once.
func TestNoTestDownloadsAReleaseManifestItself(t *testing.T) {
	direct := regexp.MustCompile(`("-f", |http\.Get\(|kubectlApply\(t, )(\w*Manifest\b|\w*CertManager\b|operatorURLs\[|"https://)`)
	root := filepath.Join("..", "..", "..")
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() || !strings.HasSuffix(path, "_test.go") || entry.Name() == "download_test.go" {
			return walkErr
		}
		source, err := os.ReadFile(path)
		if found := direct.Find(source); found != nil {
			t.Errorf("%s: %s downloads once; use download.Manifest or download.ManifestInto", path, found)
		}
		return err
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
}
