package engineproxy

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

// stallingEngine holds its first `stalls` GETs past the proxy's inspect deadline, as an engine busy
// with disk work does, then answers as the fake engine does.
type stallingEngine struct {
	inner  http.Handler
	stalls int32
	seen   int32
}

func (s *stallingEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && atomic.AddInt32(&s.seen, 1) <= s.stalls {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
		return
	}
	s.inner.ServeHTTP(w, r)
}

func proxyOverStalls(t *testing.T, stalls int32) *httptest.Server {
	t.Helper()
	inner, _ := newHandlerWith(t, testPolicy())
	upstream := httptest.NewServer(&stallingEngine{inner: inner, stalls: stalls})
	t.Cleanup(upstream.Close)
	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(testPolicy(), target, http.DefaultTransport)
	handler.inspectTimeout = 150 * time.Millisecond
	proxy := httptest.NewServer(handler)
	t.Cleanup(proxy.Close)
	return proxy
}

// An engine that is slow for one inspect is not a refusal: a major upgrade's dump ran on the old
// database and was put back because one inspect before an exec timed out.
func TestAnInspectTheEngineAnswersLateIsRetried(t *testing.T) {
	proxy := proxyOverStalls(t, 1)
	resp := call(t, proxy.URL, http.MethodPost, "/v1.47/containers/excalibase-p1-postgres/exec", `{"Cmd":["pg_isready"]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("exec create after one slow inspect = %d, want 200", resp.StatusCode)
	}
}

// An engine that never answers still ends the call, and says so.
func TestAnInspectTheEngineNeverAnswersEndsTheCall(t *testing.T) {
	proxy := proxyOverStalls(t, 1000)
	resp := call(t, proxy.URL, http.MethodPost, "/v1.47/containers/excalibase-p1-postgres/exec", `{"Cmd":["pg_isready"]}`)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("exec create on a dead engine = %d, want 502", resp.StatusCode)
	}
}
