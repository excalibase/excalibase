package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/overbreak"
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

// A refusal given before anything ran keeps its own words and Retry-After, for a write too. It says
// nothing about any other answer.
func TestARefusalBeforeAnythingRanKeepsItsRetryAfter(t *testing.T) {
	for name, c := range map[string]struct {
		code  int
		after string
		kept  bool
	}{
		"503 with Retry-After":    {http.StatusServiceUnavailable, "7", true},
		"503 without Retry-After": {http.StatusServiceUnavailable, "", false},
		"500":                     {http.StatusInternalServerError, "7", false},
		"404":                     {http.StatusNotFound, "", false},
	} {
		broken := uint64(0)
		handler := TryAgainWhenDatabaseBreaks(func() uint64 { return broken })(
			http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				broken++
				overbreak.NothingRan(w)
				if c.after != "" {
					w.Header().Set("Retry-After", c.after)
				}
				w.WriteHeader(c.code)
				_, _ = w.Write([]byte("own words"))
			}))
		got := httptest.NewRecorder()
		handler.ServeHTTP(got, httptest.NewRequest(http.MethodPost, "/x", nil))
		kept := got.Code == c.code && got.Body.String() == "own words" && got.Header().Get("Retry-After") == c.after
		if kept != c.kept {
			t.Errorf("%s: %d %q %s", name, got.Code, got.Header().Get("Retry-After"), got.Body)
		}
	}
}

// Every gate that refuses over a read it could not make says that nothing ran.
func TestEveryGateThatCouldNotReadKeepsItsTryAgain(t *testing.T) {
	refusals := map[string]func(http.ResponseWriter){
		"project access":  writeUnavailable,
		"project unread":  writeProjectUnavailable,
		"unservable":      refuseUnread,
		"service account": writeAccountUnavailable,
		"server busy":     refuseBusy,
	}
	for name, refuse := range refusals {
		var count atomic.Uint64
		direct, got := httptest.NewRecorder(), httptest.NewRecorder()
		refuse(direct)
		TryAgainWhenDatabaseBreaks(count.Load)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			count.Add(1)
			refuse(w)
		})).ServeHTTP(got, httptest.NewRequest(http.MethodPost, "/x", nil))
		if got.Code != direct.Code || got.Body.String() != direct.Body.String() || got.Header().Get("Retry-After") == "" {
			t.Errorf("%s: %d %q %s", name, got.Code, got.Header().Get("Retry-After"), got.Body)
		}
	}
}

// A read is told to try again as before, whatever it was marked with.
func TestAMarkedReadIsStillToldToTryAgain(t *testing.T) {
	got := answered(true, func(w http.ResponseWriter, _ *http.Request) { refuseUnread(w) })
	if !strings.Contains(got.Body.String(), "try again") || got.Header().Get("Retry-After") != brokenRetryAfterSeconds {
		t.Errorf("%d %q %s", got.Code, got.Header().Get("Retry-After"), got.Body)
	}
}
