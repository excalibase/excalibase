package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/docbrowser"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

const (
	snapshotPath = "/api/provision/proj-a/snapshot/export"
	snapshotPod  = "org1-proj-a/proj-a-postgres-1"
	snapshotBody = "-- dump of proj-a"
)

func snapshotRouter(t *testing.T, client k8s.KubeClient) chi.Router {
	t.Helper()
	return snapshotRouterFor(t, client, func(*service.SnapshotService) {})
}

// snapshotRouterFor lets a test configure the service before it is mounted.
func snapshotRouterFor(t *testing.T, client k8s.KubeClient, configure func(*service.SnapshotService)) chi.Router {
	t.Helper()
	store, _ := storage.NewFileSystemStore(t.TempDir())
	if err := store.Create(&domain.DatabaseInstance{
		ProjectID: "proj-a", OrgID: "org1", DBType: domain.PostgreSQL, Tier: domain.Free,
		Namespace: "org1-proj-a", Status: "ACTIVE", DatabaseName: "app",
	}); err != nil {
		t.Fatal(err)
	}
	svc := service.NewSnapshotService(store, client)
	configure(svc)
	h := NewSnapshotHandler(svc)
	router := chi.NewRouter()
	router.Route("/api/provision/{projectId}/snapshot", func(r chi.Router) { h.Routes(r) })
	return router
}

func dumpingClient() *k8s.MockClient {
	mock := k8s.NewMockClient()
	mock.ExecOutput[snapshotPod] = snapshotBody
	return mock
}

func TestSnapshotExportStreamsTheDumpAsAFileDownload(t *testing.T) {
	router := snapshotRouter(t, dumpingClient())
	w := doRequest(router, "POST", snapshotPath, `{"format":"plain"}`)
	if w.Code != 200 || w.Body.String() != snapshotBody {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
	disposition := w.Header().Get("Content-Disposition")
	if !strings.HasPrefix(disposition, "attachment; filename=proj-a-") || !strings.HasSuffix(disposition, ".sql") {
		t.Errorf("Content-Disposition = %q", disposition)
	}
	if w.Header().Get("Content-Type") != "application/octet-stream" {
		t.Errorf("Content-Type = %q", w.Header().Get("Content-Type"))
	}
}

func TestSnapshotExportAnswersAGetSoABrowserLinkCanDownloadIt(t *testing.T) {
	router := snapshotRouter(t, dumpingClient())
	w := doRequest(router, "GET", snapshotPath+"?format=plain&schemaOnly=true&tables=orders&excludeTables=audit", "")
	if w.Code != 200 || w.Body.String() != snapshotBody {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
	mock := dumpingClient()
	router = snapshotRouter(t, mock)
	doRequest(router, "GET", snapshotPath+"?format=plain&schemaOnly=true&tables=orders&excludeTables=audit", "")
	last := mock.ExecCommands[len(mock.ExecCommands)-1]
	for _, want := range []string{"--format=plain", "--schema-only", "-t orders", "-T audit"} {
		if !strings.Contains(last, want) {
			t.Errorf("pg_dump = %q, missing %q", last, want)
		}
	}
}

func TestSnapshotExportRefusesAnImpossibleRequestWith400(t *testing.T) {
	router := snapshotRouter(t, dumpingClient())
	for _, c := range []struct{ method, target, body string }{
		{"POST", snapshotPath, `{"format":"directory"}`},
		{"POST", snapshotPath, `{"schemaOnly":true,"dataOnly":true}`},
		{"POST", snapshotPath, `{"format":`},
		{"GET", snapshotPath + "?format=directory", ""},
		{"GET", snapshotPath + "?schemaOnly=true&dataOnly=true", ""},
		{"GET", snapshotPath + "?schemaOnly=maybe", ""},
	} {
		w := doRequest(router, c.method, c.target, c.body)
		if w.Code != 400 {
			t.Errorf("%s %s %s: got %d, want 400 (%s)", c.method, c.target, c.body, w.Code, w.Body.String())
		}
	}
}

func TestSnapshotExportOfAnUnknownProjectIs500WithoutDetail(t *testing.T) {
	router := snapshotRouter(t, dumpingClient())
	w := doRequest(router, "POST", "/api/provision/nonexistent/snapshot/export", `{}`)
	if w.Code != 500 {
		t.Errorf("got %d", w.Code)
	}
}

// A pg_dump that fails before it prints anything is a clean 500, and the
// body does not name the pod.
func TestSnapshotExportThatFailsBeforeAnyByteIsAnOpaque500(t *testing.T) {
	mock := dumpingClient()
	mock.ExecError[snapshotPod] = errors.New("pod proj-a-postgres-1 unreachable")
	w := doRequest(snapshotRouter(t, mock), "POST", snapshotPath, `{}`)
	if w.Code != 500 || w.Header().Get("Content-Disposition") != "" {
		t.Fatalf("got %d, disposition %q", w.Code, w.Header().Get("Content-Disposition"))
	}
}

type halfDumpClient struct{ *k8s.MockClient }

func (halfDumpClient) StreamExecInPod(_ context.Context, _, _, _ string, _ []string, _ io.Reader, out io.Writer) error {
	_, _ = io.WriteString(out, "PGDMP-partial")
	return errors.New("connection lost")
}

// Once bytes went out the status is spent; the only honest signal is to cut
// the connection, so the client cannot take a truncated dump for a whole one.
func TestSnapshotExportThatFailsMidStreamAbortsTheResponse(t *testing.T) {
	router := snapshotRouter(t, halfDumpClient{k8s.NewMockClient()})
	defer func() {
		if recovered := recover(); recovered != http.ErrAbortHandler {
			t.Fatalf("recovered %v, want http.ErrAbortHandler", recovered)
		}
	}()
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", snapshotPath, strings.NewReader(`{}`)))
	t.Fatal("a truncated dump must abort the response")
}

// The snapshot store is gone: nothing lists, downloads or deletes a stored
// snapshot, and an old id gets no answer from this route.
func TestTheStoredSnapshotRoutesAreGone(t *testing.T) {
	router := snapshotRouter(t, dumpingClient())
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/provision/proj-a/snapshot/"},
		{"GET", "/api/provision/proj-a/snapshot/proj-a-20260101-000000/download"},
		{"DELETE", "/api/provision/proj-a/snapshot/proj-a-20260101-000000"},
	} {
		if w := doRequest(router, c.method, c.path, ""); w.Code != 404 && w.Code != 405 {
			t.Errorf("%s %s: got %d, want 404 or 405", c.method, c.path, w.Code)
		}
	}
}

func TestSnapshotExportBodyIsLimited(t *testing.T) {
	router := snapshotRouter(t, dumpingClient())
	w := doRequest(router, "POST", snapshotPath, `{"tables":["`+strings.Repeat("a", 70<<10)+`"]}`)
	if w.Code != 400 {
		t.Errorf("got %d, want 400", w.Code)
	}
}

type heldDumpClient struct {
	*k8s.MockClient
	started chan struct{}
	release chan struct{}
}

func (c heldDumpClient) StreamExecInPod(_ context.Context, _, _, _ string, _ []string, _ io.Reader, out io.Writer) error {
	c.started <- struct{}{}
	select {
	case <-c.release:
	case <-time.After(5 * time.Second):
		return errors.New("the held dump was never released")
	}
	_, err := io.WriteString(out, snapshotBody)
	return err
}

func TestASecondExportOfTheProjectIs429WithAClearMessage(t *testing.T) {
	client := heldDumpClient{MockClient: k8s.NewMockClient(), started: make(chan struct{}, 1), release: make(chan struct{})}
	router := snapshotRouter(t, client)
	first := make(chan int, 1)
	go func() { first <- doRequest(router, "POST", snapshotPath, `{}`).Code }()
	<-client.started

	w := doRequest(router, "GET", snapshotPath, "")
	if w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), "already being exported") {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
	close(client.release)
	if code := <-first; code != 200 {
		t.Errorf("first export = %d", code)
	}
}

type documentsOfSize struct{ size int }

func (d documentsOfSize) DumpDocuments(_ context.Context, _ string, sink docbrowser.FileWriter) error {
	return sink.WriteFile("shop/orders.bson", func(w io.Writer) error {
		_, err := w.Write(make([]byte, d.size))
		return err
	})
}

func TestAnExportThatOverfillsTheSpoolIs507WithAClearMessage(t *testing.T) {
	store, _ := storage.NewFileSystemStore(t.TempDir())
	_ = store.Create(&domain.DatabaseInstance{
		ProjectID: "proj-a", OrgID: "org1", DBType: domain.PostgreSQL, Namespace: "org1-proj-a",
		Status: "ACTIVE", DatabaseName: "app", DocumentDB: true,
	})
	mock := dumpingClient()
	svc := service.NewSnapshotService(store, mock)
	svc.SetDocumentDumper(documentsOfSize{size: 1 << 10})
	svc.SetSpool(t.TempDir(), 8)
	router := chi.NewRouter()
	router.Route("/api/provision/{projectId}/snapshot", func(r chi.Router) { NewSnapshotHandler(svc).Routes(r) })

	w := doRequest(router, "POST", snapshotPath, `{}`)
	if w.Code != http.StatusInsufficientStorage || !strings.Contains(w.Body.String(), "spool is full") {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
}

func TestAnExportOverTheConcurrencyCapIs429(t *testing.T) {
	router := snapshotRouterFor(t, dumpingClient(), func(svc *service.SnapshotService) { svc.SetMaxConcurrentExports(0) })
	w := doRequest(router, "POST", snapshotPath, `{}`)
	if w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), "too many snapshot exports") {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
}

// Studio's download is a form post: the browser sends Origin on it, which a
// link's GET may lack, and the response is a file download.
func TestSnapshotExportTakesAFormPostSoStudioCanDownloadWithIt(t *testing.T) {
	mock := dumpingClient()
	router := snapshotRouter(t, mock)
	form := "format=plain&schemaOnly=true&tables=orders&tables=users&excludeTables=audit"
	req := httptest.NewRequest("POST", snapshotPath, strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != 200 || w.Body.String() != snapshotBody {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
	last := mock.ExecCommands[len(mock.ExecCommands)-1]
	for _, want := range []string{"--format=plain", "--schema-only", "-t orders", "-t users", "-T audit"} {
		if !strings.Contains(last, want) {
			t.Errorf("pg_dump = %q, missing %q", last, want)
		}
	}
}

func TestSnapshotExportRefusesABadFormPost(t *testing.T) {
	router := snapshotRouter(t, dumpingClient())
	req := httptest.NewRequest("POST", snapshotPath, strings.NewReader("schemaOnly=maybe"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != 400 {
		t.Errorf("got %d, want 400", w.Code)
	}
}

// EXC-1201: an install that cannot export documents says so; it is not a server error.
func TestSnapshotExportOfADocumentDBProjectWithoutADocumentExportSaysWhy(t *testing.T) {
	store, _ := storage.NewFileSystemStore(t.TempDir())
	if err := store.Create(&domain.DatabaseInstance{
		ProjectID: "proj-a", OrgID: "org1", DBType: domain.PostgreSQL, DocumentDB: true, Tier: domain.Free,
		Namespace: "org1-proj-a", Status: "ACTIVE", DatabaseName: "app",
	}); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	h := NewSnapshotHandler(service.NewSnapshotService(store, dumpingClient()))
	router.Route("/api/provision/{projectId}/snapshot", func(r chi.Router) { h.Routes(r) })

	for _, method := range []string{"GET", "POST"} {
		w := doRequest(router, method, snapshotPath, "")
		if w.Code != 409 || !strings.Contains(w.Body.String(), "not available for DocumentDB") {
			t.Errorf("%s: %d %s", method, w.Code, w.Body.String())
		}
	}
}
