package handler

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// shortDumpClient streams a dump whose tail the exec stream lost, reported as StreamExecInPod reports it.
type shortDumpClient struct {
	*k8s.MockClient
	sent int
}

func (c shortDumpClient) StreamExecInPod(_ context.Context, _, _, _ string, _ []string, _ io.Reader, out io.Writer) error {
	_, _ = out.Write(bytes.Repeat([]byte("x"), c.sent))
	return fmt.Errorf("exec: %w: %d of %d bytes", k8s.ErrStreamIncomplete, c.sent, c.sent+1)
}

// A cut dump must reach the client as a failed download (curl exit 18, a browser's "failed"), never as a
// complete file: the status and headers went out with the first byte, so the server drops the connection.
func TestAShortDumpFailsTheDownloadOverARealConnection(t *testing.T) {
	for _, sent := range []int{10, 1 << 20} {
		server := httptest.NewServer(snapshotRouter(t, shortDumpClient{k8s.NewMockClient(), sent}))
		res, err := http.Post(server.URL+snapshotPath, "application/json", strings.NewReader(`{}`))
		if err == nil {
			var body []byte
			body, err = io.ReadAll(res.Body)
			_ = res.Body.Close()
			if err == nil {
				t.Errorf("sent %d: the client got a finished %d answer of %d bytes", sent, res.StatusCode, len(body))
			}
		}
		server.Close()
	}
}

// The DocumentDB export is a tar of the pg_dump and the collections: with the dump short, nothing is sent at all.
func TestAShortDumpInsideTheDocumentBundleSendsNoArchive(t *testing.T) {
	client := shortDumpClient{k8s.NewMockClient(), 1 << 20}
	store, _ := storage.NewFileSystemStore(t.TempDir())
	if err := store.Create(&domain.DatabaseInstance{ProjectID: "proj-a", OrgID: "org1", DBType: domain.PostgreSQL,
		DocumentDB: true, Namespace: "org1-proj-a", Status: "ACTIVE", DatabaseName: "app"}); err != nil {
		t.Fatal(err)
	}
	svc := service.NewSnapshotService(store, client)
	svc.SetDocumentDumper(documentsOfSize{size: 1 << 10})
	router := chi.NewRouter()
	router.Route("/api/provision/{projectId}/snapshot", func(r chi.Router) { NewSnapshotHandler(svc).Routes(r) })
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest("POST", snapshotPath, strings.NewReader(`{}`)))
	if response.Code != http.StatusInternalServerError || response.Header().Get("Content-Disposition") != "" {
		t.Fatalf("got %d, disposition %q, %d bytes", response.Code, response.Header().Get("Content-Disposition"), response.Body.Len())
	}
	if _, err := tar.NewReader(response.Body).Next(); err == nil {
		t.Fatal("the answer reads as an archive")
	}
}
