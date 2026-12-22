package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

const (
	heldData     = "0123456789abcdefghij"
	heldPath     = "/storage/v1/object/held-backup/o1/hb-1?exp=9&sig=s"
	heldNotFound = `{"error":"not found","status":404}`
)

// heldTarget serves heldData, honouring the one range form the route passes on.
func heldTarget(org string, open func(ctx context.Context, rangeHeader string) (*storagesvc.StreamedObject, error)) *service.HeldDownloadTarget {
	stat := &storagesvc.StreamedObject{ContentLength: int64(len(heldData)), ETag: "etag-1", LastModified: time.Unix(1_700_000_000, 0)}
	if open == nil {
		open = openHeldData
	}
	return &service.HeldDownloadTarget{OrgID: org, BackupID: "hb-1", Filename: "shop-hb-1.dump", Stat: stat, Open: open}
}

func openHeldData(_ context.Context, rangeHeader string) (*storagesvc.StreamedObject, error) {
	from, to := 0, len(heldData)-1
	obj := &storagesvc.StreamedObject{ETag: "etag-1"}
	if rangeHeader != "" {
		if _, err := fmt.Sscanf(rangeHeader, "bytes=%d-%d", &from, &to); err != nil || from >= len(heldData) {
			return nil, storagesvc.ErrRangeNotSatisfiable
		}
		obj.Partial, obj.ContentRange = true, fmt.Sprintf("bytes %d-%d/%d", from, to, len(heldData))
	}
	obj.ContentLength, obj.Body = int64(to-from+1), io.NopCloser(strings.NewReader(heldData[from:to+1]))
	return obj, nil
}

func servingHandler(authorize func(service.HeldServeRequest) (*service.HeldDownloadTarget, error)) (*RetainedBackupsHandler, *fakeHeldActions, http.Handler) {
	actions := &fakeHeldActions{authorize: authorize}
	h := NewRetainedBackupsHandler(&fakeHeldBackups{}, roleMember{"o1", "u1", "admin"})
	h.SetActions(actions)
	r := chi.NewRouter()
	h.LinkRoutes(r)
	return h, actions, r
}

func oneTarget(open func(context.Context, string) (*storagesvc.StreamedObject, error)) func(service.HeldServeRequest) (*service.HeldDownloadTarget, error) {
	return func(req service.HeldServeRequest) (*service.HeldDownloadTarget, error) {
		return heldTarget(req.OrgID, open), nil
	}
}

func serveHeld(h http.Handler, method string, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, heldPath, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestAHeldBackupDownloadsAsAFileThroughOurHost(t *testing.T) {
	_, actions, r := servingHandler(oneTarget(nil))
	w := serveHeld(r, http.MethodGet, nil)
	if w.Code != http.StatusOK || w.Body.String() != heldData {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
	for name, want := range map[string]string{
		"Content-Disposition": `attachment; filename="shop-hb-1.dump"`, "Content-Type": "application/octet-stream",
		"Cache-Control": "private, no-store", "X-Content-Type-Options": "nosniff", "Accept-Ranges": "bytes",
		"Content-Length": "20", "ETag": `"etag-1"`,
	} {
		if got := w.Header().Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	req := actions.served[0]
	if req.OrgID != "o1" || req.BackupID != "hb-1" || req.Exp != "9" || req.Sig != "s" || req.ClientIP == "" {
		t.Errorf("authorized %+v", req)
	}
	if got := actions.recorded(); len(got) != 1 || got[0] != "hb-1 " {
		t.Errorf("recorded %q", got)
	}
}

func TestAHeldDownloadResumesByRange(t *testing.T) {
	_, actions, r := servingHandler(oneTarget(nil))
	w := serveHeld(r, http.MethodGet, map[string]string{"Range": "bytes=5-9"})
	if w.Code != http.StatusPartialContent || w.Body.String() != heldData[5:10] || w.Header().Get("Content-Range") != "bytes 5-9/20" {
		t.Fatalf("%d %q %q", w.Code, w.Body, w.Header().Get("Content-Range"))
	}
	past := serveHeld(r, http.MethodGet, map[string]string{"Range": "bytes=50-60"})
	if past.Code != http.StatusRequestedRangeNotSatisfiable || past.Header().Get("Content-Range") != "bytes */20" {
		t.Fatalf("%d %q", past.Code, past.Header().Get("Content-Range"))
	}
	same := serveHeld(r, http.MethodGet, map[string]string{"Range": "bytes=5-9", "If-Range": `"etag-1"`})
	if same.Code != http.StatusPartialContent {
		t.Fatalf("If-Range of the same object: %d", same.Code)
	}
	changed := serveHeld(r, http.MethodGet, map[string]string{"Range": "bytes=5-9", "If-Range": `"other"`})
	if changed.Code != http.StatusOK || changed.Body.String() != heldData {
		t.Fatalf("If-Range of another object answers the whole file: %d %q", changed.Code, changed.Body)
	}
	if got := actions.recorded(); got[0] != "hb-1 bytes=5-9" {
		t.Errorf("recorded %q", got)
	}
}

func TestAHeadOfAHeldBackupOpensNothing(t *testing.T) {
	_, actions, r := servingHandler(oneTarget(func(context.Context, string) (*storagesvc.StreamedObject, error) {
		return nil, errors.New("HEAD must not open the object")
	}))
	w := serveHeld(r, http.MethodHead, nil)
	if w.Code != http.StatusOK || w.Body.Len() != 0 || w.Header().Get("Content-Length") != "20" || w.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("%d %q %v", w.Code, w.Body, w.Header())
	}
	if len(actions.recorded()) != 0 {
		t.Error("a HEAD starts no download")
	}
}

// Every refusal reads the same, and a failure never shows what the store or the database said.
func TestAHeldDownloadThatCannotBeServedNamesNothing(t *testing.T) {
	leak := errors.New(`Get "https://acct123.r2.cloudflarestorage.com/platform-backups/database/prj-1/db/bkt_x.dump": refused`)
	refused := func(err error) func(service.HeldServeRequest) (*service.HeldDownloadTarget, error) {
		return func(service.HeldServeRequest) (*service.HeldDownloadTarget, error) { return nil, err }
	}
	openFails := func(err error) func(service.HeldServeRequest) (*service.HeldDownloadTarget, error) {
		return oneTarget(func(context.Context, string) (*storagesvc.StreamedObject, error) { return nil, err })
	}
	for name, tc := range map[string]struct {
		authorize func(service.HeldServeRequest) (*service.HeldDownloadTarget, error)
		status    int
		body      string
	}{
		"refused link":         {refused(service.ErrHeldLinkNotFound), http.StatusNotFound, heldNotFound},
		"gone before the read": {openFails(storagesvc.ErrObjectNotFound), http.StatusNotFound, heldNotFound},
		"record read failed":   {refused(leak), http.StatusServiceUnavailable, ""},
		"store failed":         {openFails(leak), http.StatusServiceUnavailable, ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, r := servingHandler(tc.authorize)
			w := serveHeld(r, http.MethodGet, nil)
			if w.Code != tc.status || (tc.body != "" && strings.TrimSpace(w.Body.String()) != tc.body) {
				t.Fatalf("%d %q", w.Code, w.Body)
			}
			assertNamesNoStore(t, w)
		})
	}
}

func assertNamesNoStore(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	dump := w.Body.String() + fmt.Sprint(w.Header())
	for _, bad := range []string{"cloudflarestorage", "acct123", "platform-backups", "bkt_", "database/", "prj-1"} {
		if strings.Contains(dump, bad) {
			t.Errorf("the answer shows %q: %s", bad, dump)
		}
	}
	if w.Header().Get("Content-Disposition") != "" {
		t.Error("a refusal is not a file")
	}
}

func TestAHandlerWithoutActionsServesNoLink(t *testing.T) {
	r := chi.NewRouter()
	NewRetainedBackupsHandler(&fakeHeldBackups{}, roleMember{}).LinkRoutes(r)
	if w := serveHeld(r, http.MethodGet, nil); w.Code != http.StatusNotFound {
		t.Fatalf("%d", w.Code)
	}
}

// blockedDownload is an open object whose body waits until released or cancelled.
type blockedDownload struct {
	cancelled <-chan struct{}
	release   <-chan struct{}
}

func (b blockedDownload) Read([]byte) (int, error) {
	select {
	case <-b.release:
		return 0, io.EOF
	case <-b.cancelled:
		return 0, context.Canceled
	}
}

func (blockedDownload) Close() error { return nil }

func TestDownloadsAreCappedPerPodAndPerOrg(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 8)
	_, _, r := servingHandler(oneTarget(func(ctx context.Context, _ string) (*storagesvc.StreamedObject, error) {
		started <- struct{}{}
		return &storagesvc.StreamedObject{ContentLength: 1, Body: blockedDownload{ctx.Done(), release}}, nil
	}))
	get := func(org string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/storage/v1/object/held-backup/"+org+"/hb-1", nil))
		return w
	}
	var running sync.WaitGroup
	for _, org := range []string{"o1", "o2", "o3", "o4"} {
		running.Add(1)
		go func() { defer running.Done(); get(org) }()
		<-started
	}
	for name, org := range map[string]string{"a fifth in the pod": "o5", "a second of one org": "o1"} {
		if w := get(org); w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "5" {
			t.Errorf("%s: %d %q", name, w.Code, w.Header().Get("Retry-After"))
		}
	}
	close(release)
	running.Wait()
	if w := get("o1"); w.Code == http.StatusServiceUnavailable {
		t.Fatalf("a finished download gives its slot back: %d", w.Code)
	}
}

// A second download of one org is refused while the pod still has room.
func TestOneDownloadPerOrg(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	_, _, r := servingHandler(oneTarget(func(ctx context.Context, _ string) (*storagesvc.StreamedObject, error) {
		started <- struct{}{}
		return &storagesvc.StreamedObject{ContentLength: 1, Body: blockedDownload{ctx.Done(), release}}, nil
	}))
	done := make(chan struct{})
	go func() { defer close(done); serveHeld(r, http.MethodGet, nil) }()
	<-started
	if w := serveHeld(r, http.MethodGet, nil); w.Code != http.StatusServiceUnavailable {
		t.Errorf("second of one org: %d", w.Code)
	}
	close(release)
	<-done
}

// behindTheRouterMiddleware wraps the routes in what wraps a response writer in the real router, so a write
// deadline that cannot reach the connection through those wrappers shows up here.
func behindTheRouterMiddleware(t *testing.T, next http.Handler) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(chimw.Logger(metrics.Middleware(next)))
	t.Cleanup(server.Close)
	return server
}

type endlessBody struct{ closed chan struct{} }

func (e endlessBody) Read(p []byte) (int, error) { return len(p), nil }

func (e endlessBody) Close() error { close(e.closed); return nil }

func TestAClientThatStopsReadingIsCutAndItsSlotFreed(t *testing.T) {
	closed := make(chan struct{})
	h, _, r := servingHandler(oneTarget(func(context.Context, string) (*storagesvc.StreamedObject, error) {
		return &storagesvc.StreamedObject{ContentLength: 1 << 40, Body: endlessBody{closed}}, nil
	}))
	h.downloadStall = 200 * time.Millisecond
	server := behindTheRouterMiddleware(t, r)
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: x\r\n\r\n", heldPath); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(20 * time.Second):
		t.Fatal("a client that reads nothing keeps its slot")
	}
}

func TestAStoreThatStopsSendingIsCancelled(t *testing.T) {
	returned := make(chan struct{})
	h, _, r := servingHandler(oneTarget(func(ctx context.Context, _ string) (*storagesvc.StreamedObject, error) {
		return &storagesvc.StreamedObject{ContentLength: 10, Body: blockedDownload{ctx.Done(), nil}}, nil
	}))
	h.downloadStall = 100 * time.Millisecond
	go func() { defer close(returned); serveHeld(r, http.MethodGet, nil) }()
	select {
	case <-returned:
	case <-time.After(10 * time.Second):
		t.Fatal("a silent store holds the download open")
	}
}
