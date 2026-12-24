package helmchart

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"helm.sh/helm/v3/pkg/cli"
)

func TestADroppedConnectionIsTriedAgainAfterTwoAndFiveSeconds(t *testing.T) {
	var index atomic.Int32
	repo := chartRepo(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/index.yaml" && index.Add(1) <= 2 {
			drop(t, w)
			return true
		}
		return false
	})

	path, waits, err := fetchFrom(t, repo, "1.0.0")

	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the chart was not written: %v", err)
	}
	if want := []time.Duration{2 * time.Second, 5 * time.Second}; !slices.Equal(waits, want) {
		t.Fatalf("waited %v, want %v", waits, want)
	}
}

func TestAServerErrorOnTheArchiveIsTriedAgain(t *testing.T) {
	var archive atomic.Int32
	repo := chartRepo(t, func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, ".tgz") && archive.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		return false
	})

	_, waits, err := fetchFrom(t, repo, "1.0.0")

	if err != nil || len(waits) != 1 {
		t.Fatalf("err %v after waits %v, want success after one wait", err, waits)
	}
}

func TestABrokenOffArchiveIsTriedAgain(t *testing.T) {
	var archive atomic.Int32
	repo := chartRepo(t, func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, ".tgz") && archive.Add(1) == 1 {
			w.Header().Set("Content-Length", "4096")
			_, _ = w.Write([]byte("half"))
			return true
		}
		return false
	})

	_, waits, err := fetchFrom(t, repo, "1.0.0")

	if err != nil || len(waits) != 1 {
		t.Fatalf("err %v after waits %v, want success after one wait", err, waits)
	}
}

func TestItGivesUpAfterThreeTries(t *testing.T) {
	var index atomic.Int32
	repo := chartRepo(t, func(w http.ResponseWriter, _ *http.Request) bool {
		index.Add(1)
		drop(t, w)
		return true
	})

	_, waits, err := fetchFrom(t, repo, "1.0.0")

	if err == nil || index.Load() != 3 || len(waits) != 2 {
		t.Fatalf("err %v, %d requests, waits %v, want an error after 3 tries", err, index.Load(), waits)
	}
}

func TestAWrongAnswerFailsAtOnce(t *testing.T) {
	cases := map[string]struct {
		missing string
		version string
	}{
		"no index":        {missing: "/index.yaml", version: "1.0.0"},
		"no archive":      {missing: "/demo-1.0.0.tgz", version: "1.0.0"},
		"no such version": {version: "9.9.9"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			repo := chartRepo(t, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == tc.missing {
					http.NotFound(w, r)
					return true
				}
				return false
			})

			_, waits, err := fetchFrom(t, repo, tc.version)

			if err == nil || len(waits) != 0 {
				t.Fatalf("err %v, waits %v, want an error without a second try", err, waits)
			}
		})
	}
}

// A test that calls helm's LocateChart itself downloads once, and one broken connection turns the run red.
func TestEveryTestFetchesChartsThroughThisPackage(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() || !strings.HasSuffix(path, "_test.go") || entry.Name() == "helmchart_test.go" {
			return walkErr
		}
		source, err := os.ReadFile(path)
		if err == nil && bytes.Contains(source, []byte(".LocateChart(")) {
			t.Errorf("%s downloads a chart itself; use helmchart.Fetch", path)
		}
		return err
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
}

func fetchFrom(t *testing.T, repo, version string) (string, []time.Duration, error) {
	t.Helper()
	settings := cli.New()
	settings.RepositoryCache = t.TempDir()
	// The machine's own helm repositories must not decide what this test sees.
	settings.RepositoryConfig = filepath.Join(settings.RepositoryCache, "repositories.yaml")
	var waits []time.Duration
	path, err := fetch(settings, repo, "demo", version, func(d time.Duration) { waits = append(waits, d) })
	return path, waits, err
}

// chartRepo serves one chart, demo 1.0.0; fault answers a request itself by returning true.
func chartRepo(t *testing.T, fault func(http.ResponseWriter, *http.Request) bool) string {
	t.Helper()
	archive := chartArchive(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fault(w, r) {
			return
		}
		switch r.URL.Path {
		case "/index.yaml":
			_, _ = w.Write([]byte("apiVersion: v1\nentries:\n  demo:\n  - name: demo\n    version: 1.0.0\n    urls: [demo-1.0.0.tgz]\n"))
		case "/demo-1.0.0.tgz":
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func drop(t *testing.T, w http.ResponseWriter) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Errorf("hijack: %v", err)
		return
	}
	_ = conn.Close()
}

func chartArchive(t *testing.T) []byte {
	t.Helper()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	manifest := []byte("apiVersion: v2\nname: demo\nversion: 1.0.0\n")
	if err := tw.WriteHeader(&tar.Header{Name: "demo/Chart.yaml", Mode: 0o644, Size: int64(len(manifest))}); err != nil {
		t.Fatalf("tar header: %v", err)
	}
	if _, err := tw.Write(manifest); err != nil {
		t.Fatalf("tar write: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return out.Bytes()
}
