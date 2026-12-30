package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// answered serves one request whose handler may break the database before it answers.
func answered(breaks bool, handler http.HandlerFunc) *httptest.ResponseRecorder {
	var count atomic.Uint64
	wrapped := TryAgainWhenDatabaseBreaks(count.Load)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if breaks {
			count.Add(1)
		}
		handler(w, r)
	}))
	recorder := httptest.NewRecorder()
	wrapped.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/x", nil))
	return recorder
}

func saying(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "999")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
}

func TestAnErrorAnsweredOverABrokenDatabaseSaysTryAgain(t *testing.T) {
	for _, code := range []int{400, 404, 500, 503} {
		got := answered(true, saying(code, "dial tcp 10.0.0.1:5432"))
		if got.Code != 503 || got.Header().Get("Retry-After") != "5" || got.Header().Get("Content-Length") != "" ||
			!strings.Contains(got.Body.String(), "try again") || strings.Contains(got.Body.String(), "dial") {
			t.Errorf("%d: %d %v %s", code, got.Code, got.Header(), got.Body)
		}
	}
}

func TestOtherAnswersAreLeftAlone(t *testing.T) {
	huge := strings.Repeat("x", 1<<20)
	for name, c := range map[string]struct {
		breaks bool
		code   int
		body   string
	}{
		"missing, database fine": {false, 404, "not found"}, "500, database fine": {false, 500, "ours"},
		"success over a break": {true, 200, huge}, "no content": {true, 204, ""}, "rate limit": {true, 429, "slow down"},
		"a conflict": {true, 409, "already there"},
	} {
		if got := answered(c.breaks, saying(c.code, c.body)); got.Code != c.code || got.Body.String() != c.body {
			t.Errorf("%s: %d, %d bytes", name, got.Code, got.Body.Len())
		}
	}
	// A body without a status is 200, and a stream that has started keeps going.
	stream := answered(true, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		_, _ = io.WriteString(w, "a")
		w.(http.Flusher).Flush()
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "b")
	})
	if stream.Body.String() != "ab" || !stream.Flushed {
		t.Errorf("stream: %d %q flushed=%v", stream.Code, stream.Body, stream.Flushed)
	}
}

func TestAStreamingHandlerStillReachesTheConnection(t *testing.T) {
	server := httptest.NewServer(TryAgainWhenDatabaseBreaks(func() uint64 { return 0 })(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n")
		_ = conn.Close()
	})))
	defer server.Close()
	answer, err := http.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = answer.Body.Close()
	if answer.StatusCode != http.StatusNoContent {
		t.Error(answer.Status)
	}
}

func TestManyRequestsOverOneBreakAllSayTryAgain(t *testing.T) {
	var count atomic.Uint64
	var arrived sync.WaitGroup
	release := make(chan struct{})
	wrapped := TryAgainWhenDatabaseBreaks(count.Load)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		arrived.Done()
		<-release
		w.WriteHeader(http.StatusInternalServerError)
	}))
	var done sync.WaitGroup
	recorders := make([]*httptest.ResponseRecorder, 20)
	for i := range recorders {
		recorders[i] = httptest.NewRecorder()
		arrived.Add(1)
		done.Add(1)
		go func(w http.ResponseWriter) {
			defer done.Done()
			wrapped.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
		}(recorders[i])
	}
	arrived.Wait()
	count.Add(1)
	close(release)
	done.Wait()
	for _, got := range recorders {
		if got.Code != http.StatusServiceUnavailable {
			t.Fatal(got.Code)
		}
	}
}

// EXC-1447: only a read is invited to be sent again. A write may have been saved before the break.
func TestOnlyAReadIsToldToTryAgain(t *testing.T) {
	const lost = "the connection to the database was lost; if you were changing something, check whether the change was applied before repeating it"
	for method, read := range map[string]bool{
		http.MethodGet: true, http.MethodHead: true, http.MethodPost: false, http.MethodPut: false,
		http.MethodPatch: false, http.MethodDelete: false, http.MethodOptions: false, "PURGE": false,
	} {
		var count atomic.Uint64
		wrapped := TryAgainWhenDatabaseBreaks(count.Load)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			count.Add(1)
			// A handler's own invitation must not stay on a write.
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusInternalServerError)
		}))
		got := httptest.NewRecorder()
		wrapped.ServeHTTP(got, httptest.NewRequest(method, "/x", nil))
		after, body := got.Header().Get("Retry-After"), got.Body.String()
		if got.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: %d", method, got.Code)
		}
		if read && (after != "5" || !strings.Contains(body, "try again")) {
			t.Errorf("%s: Retry-After %q, %s", method, after, body)
		}
		if !read && (after != "" || !strings.Contains(body, lost) || strings.Contains(body, "try again")) {
			t.Errorf("%s: Retry-After %q, %s", method, after, body)
		}
	}
}
