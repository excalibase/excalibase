package middleware

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// readsBody answers 200 with the body it read, or 408 when the read failed.
var readsBody = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	if _, err := io.ReadAll(r.Body); err != nil {
		http.Error(w, "slow body", http.StatusRequestTimeout)
		return
	}
	w.WriteHeader(http.StatusOK)
})

func stalledPost(t *testing.T, address, path string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\n{\"a\"", path); err != nil {
		t.Fatal(err)
	}
	return conn, bufio.NewReader(conn)
}

func TestBodyDeadlineCutsOffAStalledBody(t *testing.T) {
	server := httptest.NewServer(BodyDeadline(200 * time.Millisecond)(readsBody))
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	conn, reader := stalledPost(t, strings.TrimPrefix(server.URL, "http://"), "/api/schema/p/tables")
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	resp, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatalf("the handler was never released: %v", err)
	}
	if resp.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("stalled body = %d, want the handler's read to fail", resp.StatusCode)
	}
}

// The routes that stream or take uploads keep the connection's own lifetime.
func TestBodyDeadlineSkipsLongRoutes(t *testing.T) {
	for _, path := range []string{"/storage/v1/upload", "/api/schema/p1/import", "/api/schema/p1/import/preview"} {
		t.Run(path, func(t *testing.T) {
			server := httptest.NewServer(BodyDeadline(100 * time.Millisecond)(readsBody))
			t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
			conn, reader := stalledPost(t, strings.TrimPrefix(server.URL, "http://"), path)
			time.Sleep(400 * time.Millisecond)
			if _, err := conn.Write([]byte(strings.Repeat("x", 996))); err != nil {
				t.Fatal(err)
			}
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			resp, err := http.ReadResponse(reader, nil)
			if err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("slow upload on a long route = %v %v, want 200", resp, err)
			}
		})
	}
}

// A snapshot export streams its answer for as long as the dump takes, but
// its request body is a few small choices: it keeps the body deadline.
func TestBodyDeadlineStillCutsOffAStalledSnapshotExportBody(t *testing.T) {
	server := httptest.NewServer(BodyDeadline(200 * time.Millisecond)(readsBody))
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	conn, reader := stalledPost(t, strings.TrimPrefix(server.URL, "http://"), "/api/provision/p1/snapshot/export")
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	resp, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatalf("the handler was never released: %v", err)
	}
	if resp.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("stalled export body = %d, want the handler's read to fail", resp.StatusCode)
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (d *deadlineRecorder) SetReadDeadline(t time.Time) error {
	d.deadlines = append(d.deadlines, t)
	return nil
}

func TestBodyDeadlineIsLiftedWhenTheBodyEnds(t *testing.T) {
	recorder := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	request := httptest.NewRequest(http.MethodPost, "/api/schema/p/tables", strings.NewReader(`{"a":1}`))
	BodyDeadline(time.Minute)(readsBody).ServeHTTP(recorder, request)
	if len(recorder.deadlines) != 2 || recorder.deadlines[0].IsZero() || !recorder.deadlines[1].IsZero() {
		t.Fatalf("deadlines = %v, want one for the body, then none", recorder.deadlines)
	}
}

func TestBodyDeadlineLeavesARequestWithoutABodyAlone(t *testing.T) {
	recorder := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	BodyDeadline(time.Minute)(readsBody).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/projects", nil))
	if len(recorder.deadlines) != 0 {
		t.Fatalf("a GET got deadlines %v", recorder.deadlines)
	}
}
