package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// streamHandler answers with contentType and status, fires the shutdown
// signal, and reports whether its request context ended within wait.
func contextEndedAfterShutdown(request *http.Request, status int, contentType string, wait time.Duration) bool {
	done := make(chan struct{})
	ended := make(chan bool, 1)
	handler := EndStreamsOnShutdown(done)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		close(done)
		select {
		case <-r.Context().Done():
			ended <- true
		case <-time.After(wait):
			ended <- false
		}
	}))
	handler.ServeHTTP(httptest.NewRecorder(), request)
	return <-ended
}

func mcpPost() *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	// Streamable HTTP clients ask for both on every POST.
	req.Header.Set("Accept", "application/json, text/event-stream")
	return req
}

func TestEndStreamsOnShutdown_EndsAnEventStreamResponse(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Accept", "text/event-stream")
	if !contextEndedAfterShutdown(req, http.StatusOK, "text/event-stream; charset=utf-8", time.Second) {
		t.Fatal("an event stream outlived the shutdown signal")
	}
}

func TestEndStreamsOnShutdown_EndsASwitchedProtocolResponse(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	if !contextEndedAfterShutdown(req, http.StatusSwitchingProtocols, "", time.Second) {
		t.Fatal("an upgraded connection outlived the shutdown signal")
	}
}

func TestEndStreamsOnShutdown_AnMCPPostKeepsItsGracePeriod(t *testing.T) {
	if contextEndedAfterShutdown(mcpPost(), http.StatusOK, "application/json", 100*time.Millisecond) {
		t.Fatal("an in-flight MCP tool call was cut at the start of the drain")
	}
}

func TestEndStreamsOnShutdown_APostAnsweredAsAStreamKeepsItsGracePeriod(t *testing.T) {
	if contextEndedAfterShutdown(mcpPost(), http.StatusOK, "text/event-stream", 100*time.Millisecond) {
		t.Fatal("a POST is a call in flight, even when its answer streams")
	}
}

func TestEndStreamsOnShutdown_AcceptingStreamsIsNotAnsweringOne(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Accept", "text/event-stream")
	if contextEndedAfterShutdown(req, http.StatusOK, "application/json", 100*time.Millisecond) {
		t.Fatal("a request that only accepts event streams, and got JSON, was cut")
	}
}

func TestEndStreamsOnShutdown_LeavesOrdinaryRequestsToFinish(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/provision/p1/backup/trigger", nil)
	if contextEndedAfterShutdown(req, http.StatusOK, "", 100*time.Millisecond) {
		t.Fatal("an ordinary request was cut at the start of the drain; it gets the grace period")
	}
}

func TestEndStreamsOnShutdown_NoSignalChangesNothing(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	handler := EndStreamsOnShutdown(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		select {
		case <-r.Context().Done():
			t.Error("no signal was given, yet the request ended")
		case <-time.After(50 * time.Millisecond):
		}
	}))
	handler.ServeHTTP(httptest.NewRecorder(), req)
}

func TestEndStreamsOnShutdown_TheWrapperStillFlushes(t *testing.T) {
	done := make(chan struct{})
	rec := httptest.NewRecorder()
	handler := EndStreamsOnShutdown(done)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: 1\n\n"))
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("the wrapper hides http.Flusher from a stream")
			return
		}
		flusher.Flush()
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("the wrapper hides Flush from a ResponseController: %v", err)
		}
	}))
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if !rec.Flushed || rec.Body.String() != "data: 1\n\n" {
		t.Fatalf("flushed=%v body=%q", rec.Flushed, rec.Body.String())
	}
}
