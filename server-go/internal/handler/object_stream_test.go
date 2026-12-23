package handler

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

const (
	stalledKey     = "big.bin"
	stalledProject = "proj-s"
)

// stallRig is the download routes of a public bucket over a store whose GET the test writes, served on a real
// connection behind the router's middleware.
type stallRig struct {
	server *httptest.Server
	// routes are the three download routes of the one object: signed, public and public origin.
	routes map[string]string
	// storeDone closes when the store's GET handler returns, which it does once the platform gives the read up.
	storeDone chan struct{}
}

func newStallRig(t *testing.T, stall time.Duration, get func(w http.ResponseWriter, r *http.Request)) *stallRig {
	t.Helper()
	rig := &stallRig{storeDone: make(chan struct{})}
	objects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(rig.storeDone)
		get(w, r)
	}))
	t.Cleanup(objects.Close)
	client, err := storagesvc.NewR2Client(storagesvc.R2Config{AccessKeyID: "k", SecretAccessKey: "s", Endpoint: objects.URL, Bucket: testPlatformBucket})
	if err != nil {
		t.Fatal(err)
	}
	store := newInMemoryBucketStoreForTest()
	svc := storagesvc.NewService(store, client, nil)
	signer, err := storagesvc.NewLinkSigner(testLinkOrigin, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	svc.SetLinkSigner(signer)
	h := NewStorageHandler(svc, nil)
	h.downloadStall = stall
	r := chi.NewRouter()
	r.Group(func(r chi.Router) { h.PublicRoutes(r) })
	ctx := context.Background()
	bucket, err := svc.CreateBucket(ctx, stalledProject, storagesvc.CreateBucketRequest{Name: "files", Public: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateObject(ctx, &storagesvc.Object{BucketID: bucket.ID, Key: stalledKey, MimeType: "application/octet-stream", Size: 1}); err != nil {
		t.Fatal(err)
	}
	signed, err := svc.SignDownloadURL(ctx, stalledProject, "files", stalledKey)
	if err != nil {
		t.Fatal(err)
	}
	link, err := url.Parse(signed.URL)
	if err != nil {
		t.Fatal(err)
	}
	rig.routes = map[string]string{
		"signed":        link.RequestURI(),
		"public":        "/storage/v1/object/public/" + stalledProject + "/files/" + stalledKey,
		"public origin": "/storage/v1/public-origin/projects/" + stalledProject + "/buckets/" + bucket.ID + "/" + stalledKey,
	}
	rig.server = behindTheRouterMiddleware(t, r)
	return rig
}

// storeSends answers a GET with size bytes, for as long as they are taken.
func storeSends(size int) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(size))
		piece := make([]byte, 32<<10)
		for sent := 0; sent < size; sent += len(piece) {
			if _, err := w.Write(piece[:min(len(piece), size-sent)]); err != nil {
				return
			}
		}
	}
}

func awaitStoreGivenUp(t *testing.T, rig *stallRig, what string) {
	t.Helper()
	select {
	case <-rig.storeDone:
	case <-time.After(10 * time.Second):
		t.Fatal(what)
	}
}

func forEachDownloadRoute(t *testing.T, run func(t *testing.T, name string)) {
	t.Helper()
	for _, name := range []string{"signed", "public", "public origin"} {
		t.Run(name, func(t *testing.T) { run(t, name) })
	}
}

func TestAFileDownloadCutsAClientThatStopsReading(t *testing.T) {
	forEachDownloadRoute(t, func(t *testing.T, name string) {
		rig := newStallRig(t, 200*time.Millisecond, storeSends(1<<30))
		conn, err := net.Dial("tcp", rig.server.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: x\r\n\r\n", rig.routes[name]); err != nil {
			t.Fatal(err)
		}
		awaitStoreGivenUp(t, rig, "a client that reads nothing keeps the store read open")
	})
}

// No limit on the whole transfer: a client that keeps reading takes many stall times and gets every byte.
func TestAFileDownloadLetsASlowClientFinish(t *testing.T) {
	const size = 24 << 20
	forEachDownloadRoute(t, func(t *testing.T, name string) {
		rig := newStallRig(t, 500*time.Millisecond, storeSends(size))
		started := time.Now()
		resp, err := http.Get(rig.server.URL + rig.routes[name])
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		piece, got := make([]byte, 256<<10), 0
		for {
			n, err := io.ReadFull(resp.Body, piece)
			got += n
			if err != nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if got != size {
			t.Fatalf("got %d of %d bytes", got, size)
		}
		if took := time.Since(started); took < time.Second {
			t.Fatalf("control: the download took only %s, under two stall times", took)
		}
	})
}

func TestAFileDownloadCutsAStoreThatGoesSilent(t *testing.T) {
	for silence, get := range map[string]func(http.ResponseWriter, *http.Request){
		"mid body": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "10")
			_, _ = w.Write([]byte("1"))
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
		},
		"before the answer": func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
	} {
		t.Run(silence, func(t *testing.T) {
			forEachDownloadRoute(t, func(t *testing.T, name string) {
				rig := newStallRig(t, 200*time.Millisecond, get)
				// The client waits for as long as the test runs, so only the platform can give the store up.
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, rig.server.URL+rig.routes[name], nil)
				if err != nil {
					t.Fatal(err)
				}
				go func() {
					resp, err := http.DefaultClient.Do(req)
					if err == nil {
						_, _ = io.Copy(io.Discard, resp.Body)
						_ = resp.Body.Close()
					}
				}()
				awaitStoreGivenUp(t, rig, "a silent store holds the download open")
			})
		})
	}
}
