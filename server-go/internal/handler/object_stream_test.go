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
	chimw "github.com/go-chi/chi/v5/middleware"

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
	// storeAsked closes when the store gets the GET.
	storeAsked chan struct{}
	// storeDone closes when the store's GET handler returns, which it does once the platform gives the read up.
	storeDone chan struct{}
	// answered gets the status of the first download the platform has finished serving.
	answered chan int
}

func newStallRig(t *testing.T, stall time.Duration, get func(w http.ResponseWriter, r *http.Request)) *stallRig {
	t.Helper()
	rig := &stallRig{storeAsked: make(chan struct{}), storeDone: make(chan struct{}), answered: make(chan int, 1)}
	objects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(rig.storeDone)
		close(rig.storeAsked)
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
	rig.server = behindTheRouterMiddleware(t, reportingStatus(r, rig.answered))
	return rig
}

// reportingStatus sends the status next answered with, once it has returned.
func reportingStatus(next http.Handler, answered chan<- int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wrapped := chimw.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(wrapped, r)
		select {
		case answered <- wrapped.Status():
		default:
		}
	})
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
	for silence, store := range map[string]silentStore{
		"mid body": {answersFirst: true, get: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "10")
			_, _ = w.Write([]byte("1"))
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
		}},
		"before the answer": {get: func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }},
	} {
		t.Run(silence, func(t *testing.T) {
			forEachDownloadRoute(t, func(t *testing.T, name string) {
				// A busy machine can spend the whole stall time before the store is asked or has answered. That
				// attempt cuts no store gone silent, so it is made again with more time.
				for stall := 200 * time.Millisecond; stall < 5*time.Second; stall *= 2 {
					if cutsSilentStore(t, name, stall, store) {
						return
					}
					t.Logf("stall %s ran out before the store had done its part", stall)
				}
				t.Fatal("setup: the store never got to go silent")
			})
		})
	}
}

type silentStore struct {
	get func(http.ResponseWriter, *http.Request)
	// answersFirst is set when the store answers before it goes silent: the platform must have got that answer.
	answersFirst bool
}

// cutsSilentStore downloads once through a store that goes silent and fails the test unless the platform gives the
// store up. It answers false when the stall time ran out before the store had done its part.
func cutsSilentStore(t *testing.T, name string, stall time.Duration, store silentStore) bool {
	t.Helper()
	rig := newStallRig(t, stall, store.get)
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
	var status int
	select {
	case status = <-rig.answered:
	case <-time.After(stall + 10*time.Second):
		t.Fatal("a silent store holds the download open")
	}
	select {
	case <-rig.storeAsked:
	default:
		return false
	}
	// No status or 200 is a download that began, so the store's answer arrived; otherwise the open was cut.
	if store.answersFirst && status != 0 && status != http.StatusOK {
		return false
	}
	awaitStoreGivenUp(t, rig, "a silent store holds the download open")
	return true
}
