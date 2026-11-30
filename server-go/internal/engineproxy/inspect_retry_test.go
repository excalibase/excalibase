package engineproxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	execOnTenant   = "/v1.47/containers/excalibase-p1-postgres/exec"
	execBody       = `{"Cmd":["pg_isready"]}`
	stallsForever  = 1 << 20
	inspectTimeout = 150 * time.Millisecond
)

// stallingEngine holds its first `stalls` GETs past the proxy's inspect deadline, as an engine busy
// with disk work does, answers a path in `broken` with a 500, and otherwise answers as the fake engine.
type stallingEngine struct {
	inner  http.Handler
	stalls int32
	seen   int32
	broken string
}

func (s *stallingEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && s.broken != "" && strings.Contains(r.URL.Path, s.broken) {
		http.Error(w, `{"message":"engine error"}`, http.StatusInternalServerError)
		return
	}
	if r.Method == http.MethodGet && atomic.AddInt32(&s.seen, 1) <= s.stalls {
		select {
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
		}
		return
	}
	s.inner.ServeHTTP(w, r)
}

// countingTransport counts the GETs the proxy sends to the engine, cancelled ones included.
type countingTransport struct{ gets int32 }

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodGet {
		atomic.AddInt32(&c.gets, 1)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func (c *countingTransport) count() int { return int(atomic.LoadInt32(&c.gets)) }

func proxyOver(t *testing.T, engine *stallingEngine, tune ...func(*Handler)) (*httptest.Server, *countingTransport) {
	t.Helper()
	engine.inner, _ = newHandlerWith(t, testPolicy())
	upstream := httptest.NewServer(engine)
	t.Cleanup(upstream.Close)
	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	counter := &countingTransport{}
	handler := NewHandler(testPolicy(), target, counter)
	handler.inspectTimeout = inspectTimeout
	for _, adjust := range tune {
		adjust(handler)
	}
	proxy := httptest.NewServer(handler)
	t.Cleanup(proxy.Close)
	return proxy, counter
}

func wantCall(t *testing.T, proxy *httptest.Server, path string, status int) {
	t.Helper()
	if resp := call(t, proxy.URL, http.MethodPost, path, execBody); resp.StatusCode != status {
		t.Fatalf("POST %s = %d, want %d", path, resp.StatusCode, status)
	}
}

// An engine that is slow for one inspect is not a refusal: a major upgrade's dump ran on the old
// database and was put back because one inspect before an exec timed out.
func TestAnInspectTheEngineAnswersLateIsRetried(t *testing.T) {
	proxy, counter := proxyOver(t, &stallingEngine{stalls: 1})
	wantCall(t, proxy, execOnTenant, http.StatusOK)
	if got := counter.count(); got != 2 {
		t.Fatalf("engine GETs = %d, want 2 (one slow, one answered)", got)
	}
}

// An engine that never answers is asked exactly inspectAttempts times, then the call ends in 502.
func TestAnInspectTheEngineNeverAnswersIsTriedThreeTimes(t *testing.T) {
	proxy, counter := proxyOver(t, &stallingEngine{stalls: stallsForever})
	wantCall(t, proxy, execOnTenant, http.StatusBadGateway)
	if got := counter.count(); got != 3 {
		t.Fatalf("engine GETs = %d, want 3", got)
	}
}

// An answer ends the asking: a 404 means the container is gone, and retrying it would only delay the refusal.
func TestAnInspectAnsweredNotFoundIsAskedOnce(t *testing.T) {
	proxy, counter := proxyOver(t, &stallingEngine{})
	wantCall(t, proxy, "/v1.47/containers/excalibase-gone/exec", http.StatusNotFound)
	if got := counter.count(); got != 1 {
		t.Fatalf("engine GETs after a 404 = %d, want 1", got)
	}
}

// An engine that answers with an error status has answered; it is not asked again.
func TestAnInspectAnsweredWithAnErrorIsAskedOnce(t *testing.T) {
	proxy, counter := proxyOver(t, &stallingEngine{broken: "/containers/"})
	wantCall(t, proxy, execOnTenant, http.StatusBadGateway)
	if got := counter.count(); got != 1 {
		t.Fatalf("engine GETs after a 500 = %d, want 1", got)
	}
}

// A caller that has gone away is not served by more tries.
func TestAnInspectIsNotRetriedForACallerThatLeft(t *testing.T) {
	proxy, counter := proxyOver(t, &stallingEngine{stalls: stallsForever})
	ctx, cancel := context.WithTimeout(context.Background(), inspectTimeout*4/3)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, proxy.URL+"/v1.47/exec/exec-managed/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
	}
	time.Sleep(inspectTimeout * 4)
	if got := counter.count(); got != 2 {
		t.Fatalf("engine GETs after the caller left = %d, want 2", got)
	}
}

// A create waiting on the engine's volume inspect must not hold a body-check slot: two of them would
// otherwise turn every other create away with 503, which rolls a major upgrade back by another route.
func TestCreatesWaitingOnTheEngineDoNotHoldBodyCheckSlots(t *testing.T) {
	proxy, _ := proxyOver(t, &stallingEngine{stalls: stallsForever}, func(handler *Handler) {
		handler.inspectTimeout = 2 * time.Second
		handler.bodyCheckWait = 300 * time.Millisecond
	})
	create := func(body string) *http.Response {
		resp, err := http.Post(proxy.URL+"/v1.47/containers/create?name=excalibase-p1-postgres", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	mounting := mountingCreate(t, map[string]any{"excalibase.project": "p1"}, "excalibase-proj-p1-mysql", false)
	for range maxConcurrentBodyChecks {
		go func() {
			if resp, err := http.Post(proxy.URL+"/v1.47/containers/create?name=excalibase-p1-postgres", "application/json", strings.NewReader(mounting)); err == nil {
				resp.Body.Close()
			}
		}()
	}
	time.Sleep(100 * time.Millisecond)
	if resp := create(string(createBody(t, nil))); resp.StatusCode == http.StatusServiceUnavailable {
		t.Fatal("a create was turned away with 503 while two others waited on the engine")
	}
}
