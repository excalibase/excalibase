package middleware

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// EXC-1457: what BoundBody does on a real connection when things go wrong.

// boundServer serves a handler behind BoundBody and counts how often the handler ran and what it was given.
func boundServer(t *testing.T, signedIn bool, wrap ...func(http.Handler) http.Handler) (*httptest.Server, *atomic.Int64, *atomic.Int64) {
	t.Helper()
	var ran, got atomic.Int64
	var handler http.Handler = BoundBody(func(*http.Request) bool { return signedIn })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ran.Add(1)
		n, err := io.Copy(io.Discard, r.Body)
		got.Store(n)
		if err != nil {
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	for _, outer := range wrap {
		handler = outer(handler)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server, &ran, &got
}

// rawCall writes a request by hand, so its declared length and what follows need not agree.
func rawCall(t *testing.T, server *httptest.Server, path, headers, body string, hangUp bool) int {
	t.Helper()
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, "POST "+path+" HTTP/1.1\r\nHost: x\r\n"+headers+"\r\n\r\n"+body); err != nil {
		t.Fatal(err)
	}
	if hangUp {
		_ = conn.(*net.TCPConn).CloseWrite()
	}
	answer, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no answer: %v", err)
	}
	defer answer.Body.Close()
	return answer.StatusCode
}

func TestACallerThatLeavesHalfwayDoesNotReachTheHandler(t *testing.T) {
	server, ran, _ := boundServer(t, true)
	if status := rawCall(t, server, "/api/x", "Content-Length: 1000", `{"a":`, true); status != http.StatusBadRequest || ran.Load() != 0 {
		t.Errorf("got %d, handler ran %d times; want 400 and not run", status, ran.Load())
	}
}

func TestABodyThatStopsArrivingIsEnded(t *testing.T) {
	server, ran, _ := boundServer(t, true, BodyDeadline(200*time.Millisecond))
	started := time.Now()
	if status := rawCall(t, server, "/api/x", "Content-Length: 1000", `{"a":`, false); status != http.StatusBadRequest || ran.Load() != 0 {
		t.Errorf("got %d, handler ran %d times; want 400 and not run", status, ran.Load())
	}
	if waited := time.Since(started); waited > 5*time.Second {
		t.Errorf("answered after %v", waited)
	}
}

// Their answers may take long, but their bodies are read before the handler: a caller who stops sending is not
// waited for, on these routes either.
func TestABodyThatStopsArrivingIsEndedOnALongRouteToo(t *testing.T) {
	for _, path := range []string{"/api/provision/", "/api/provision/p/pause", "/api/provision/p/migrations", "/api/projects/p/apps/a/deploy", "/mcp"} {
		server, ran, _ := boundServer(t, true, BodyDeadline(200*time.Millisecond))
		started := time.Now()
		if status := rawCall(t, server, path, "Content-Length: 1000", `{"a":`, false); status != http.StatusBadRequest || ran.Load() != 0 {
			t.Errorf("%s: got %d, handler ran %d times; want 400 and not run", path, status, ran.Load())
		}
		if waited := time.Since(started); waited > 5*time.Second {
			t.Errorf("%s: answered after %v", path, waited)
		}
	}
}

func TestADeclaredLengthThatLiesIsNotBelieved(t *testing.T) {
	server, ran, got := boundServer(t, true)
	// Says too large and sends nothing: refused at once.
	over := "Content-Length: " + strconv.FormatInt(SchemaBodyLimit+1, 10)
	if status := rawCall(t, server, "/api/x", over, "", false); status != http.StatusRequestEntityTooLarge || ran.Load() != 0 {
		t.Errorf("declared too large: got %d, ran %d", status, ran.Load())
	}
	// Says 2 and sends more: the server takes what was declared and no more.
	if status := rawCall(t, server, "/api/x", "Content-Length: 2", "{}"+strings.Repeat("a", 100), false); status != http.StatusOK || got.Load() != 2 {
		t.Errorf("declared too small: got %d, handler read %d", status, got.Load())
	}
}

func postChunked(server *httptest.Server, client *http.Client, path string, size int64) (int, string, error) {
	// A reader with no known length, so the body goes out chunked.
	answer, err := client.Post(server.URL+path, "application/json", io.MultiReader(bytes.NewReader(make([]byte, size))))
	if err != nil {
		return 0, "", err
	}
	defer answer.Body.Close()
	text, err := io.ReadAll(answer.Body)
	return answer.StatusCode, string(text), err
}

func TestTwentyTooLargeBodiesAtOnceEachGetAWholeRefusal(t *testing.T) {
	server, ran, _ := boundServer(t, true)
	var group sync.WaitGroup
	for range 20 {
		group.Add(1)
		go func() {
			defer group.Done()
			status, text, err := postChunked(server, server.Client(), "/api/x", SchemaBodyLimit+1)
			if err != nil || status != http.StatusRequestEntityTooLarge || !strings.Contains(text, "the limit is 4194304 bytes") {
				t.Errorf("got %d %q %v", status, text, err)
			}
		}()
	}
	group.Wait()
	if ran.Load() != 0 {
		t.Errorf("the handler ran %d times", ran.Load())
	}
}

func TestARefusalLeavesTheNextRequestWorking(t *testing.T) {
	server, _, got := boundServer(t, true)
	for i := range 2 {
		status, _, err := postChunked(server, server.Client(), "/api/x", SchemaBodyLimit+1)
		if err != nil || status != http.StatusRequestEntityTooLarge {
			t.Fatalf("large %d: %d %v", i, status, err)
		}
		status, _, err = postChunked(server, server.Client(), "/api/x", 7)
		if err != nil || status != http.StatusOK || got.Load() != 7 {
			t.Fatalf("small %d: %d, read %d, %v", i, status, got.Load(), err)
		}
	}
}

func TestACallerWithoutASignInIsStillCapped(t *testing.T) {
	server, _, got := boundServer(t, false)
	status, _, err := postChunked(server, server.Client(), "/internal/x", SchemaBodyLimit+1)
	if err != nil || status != http.StatusTeapot || got.Load() > SchemaBodyLimit {
		t.Errorf("got %d, handler read %d, %v; want the read to fail at the limit", status, got.Load(), err)
	}
}

func TestEndUserRoutesKeepTheirOwnAnswers(t *testing.T) {
	server, ran, got := boundServer(t, false)
	over := "Content-Length: " + strconv.FormatInt(SchemaBodyLimit+1, 10)
	rawCall(t, server, "/functions/v1/p/f", over, "", true)
	if ran.Load() != 1 || got.Load() != 0 {
		t.Errorf("handler ran %d times, read %d; the handler answers these itself", ran.Load(), got.Load())
	}
}

func TestNoBodyIsServed(t *testing.T) {
	server, ran, _ := boundServer(t, true)
	if status := rawCall(t, server, "/api/x", "Content-Length: 0", "", false); status != http.StatusOK || ran.Load() != 1 {
		t.Errorf("got %d, ran %d", status, ran.Load())
	}
}

func TestLargeRoutesAreMatchedByMethodAndWholePath(t *testing.T) {
	for _, c := range []struct {
		method, path string
		limit        int64
	}{
		{"POST", "/api/schema/p/import", importBodyLimit},
		{"POST", "/api/schema/p/import/preview", importBodyLimit},
		{"POST", "/api/schema/p/imports", 0},
		{"PUT", "/api/schema/p/import", 0},
		{"PATCH", "/api/projects/p/storage/tus/abc", TusPartBodyLimit},
		{"POST", "/api/projects/p/storage/tusx", 0},
		{"POST", "/api/provision/p/migrations/", MigrationBodyLimit},
		{"POST", "/api/provision/p/migrations", MigrationBodyLimit},
		{"POST", "/api/provision/p/migrations/pending", MigrationBodyLimit},
		{"POST", "/api/provision/p/migrationsx", 0},
		{"POST", "/api/provision/p/migrations/pending/x", 0},
		{"DELETE", "/api/provision/p", 0},
	} {
		if listed, ok := largeBodyFor(c.method, c.path); listed.limit != c.limit || ok != (c.limit != 0) {
			t.Errorf("%s %s: got %d %v, want %d", c.method, c.path, listed.limit, ok, c.limit)
		}
	}
}
