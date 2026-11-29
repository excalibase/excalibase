package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func contextEndedWithin(t *testing.T, request *http.Request, done chan struct{}, wait time.Duration) bool {
	t.Helper()
	ended := make(chan bool, 1)
	handler := EndStreamsOnShutdown(done)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(done)
		select {
		case <-r.Context().Done():
			ended <- true
		case <-time.After(wait):
			ended <- false
		}
	}))
	handler.ServeHTTP(httptest.NewRecorder(), request.WithContext(context.Background()))
	return <-ended
}

func TestEndStreamsOnShutdown_EndsAnEventStream(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Accept", "text/event-stream")
	if !contextEndedWithin(t, req, make(chan struct{}), time.Second) {
		t.Fatal("an event stream outlived the shutdown signal")
	}
}

func TestEndStreamsOnShutdown_EndsAnUpgradedRequest(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Upgrade", "websocket")
	if !contextEndedWithin(t, req, make(chan struct{}), time.Second) {
		t.Fatal("an upgrade request outlived the shutdown signal")
	}
}

func TestEndStreamsOnShutdown_LeavesOrdinaryRequestsToFinish(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/provision/p1/backup/trigger", nil)
	if contextEndedWithin(t, req, make(chan struct{}), 100*time.Millisecond) {
		t.Fatal("an ordinary request was cut at the start of the drain; it gets the grace period")
	}
}

func TestEndStreamsOnShutdown_NoSignalChangesNothing(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Accept", "text/event-stream")
	handler := EndStreamsOnShutdown(nil)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			t.Error("no signal was given, yet the request ended")
		case <-time.After(50 * time.Millisecond):
		}
	}))
	handler.ServeHTTP(httptest.NewRecorder(), req)
}
