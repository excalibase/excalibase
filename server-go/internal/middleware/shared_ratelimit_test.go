package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

func call(h http.Handler) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/x", nil))
	return rec
}

func TestSharedRateLimitRefusesPastTheBudget(t *testing.T) {
	limiter := ratelimit.NewLimiter(ratelimit.NewMemory(), "s", 2, time.Minute)
	h := SharedRateLimit(constKey("k"), limiter)(okHandler())
	for i := 0; i < 2; i++ {
		if rec := call(h); rec.Code != http.StatusOK {
			t.Fatalf("call %d: %d", i, rec.Code)
		}
	}
	rec := call(h)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("over budget: %d %v", rec.Code, rec.Header())
	}
}

func TestSharedRateLimitTwoHandlersOnOneCounterShareTheBudget(t *testing.T) {
	counter := ratelimit.NewMemory()
	podA := SharedRateLimit(constKey("k"), ratelimit.NewLimiter(counter, "s", 3, time.Minute))(okHandler())
	podB := SharedRateLimit(constKey("k"), ratelimit.NewLimiter(counter, "s", 3, time.Minute))(okHandler())
	ok := 0
	for i := 0; i < 6; i++ {
		pod := podA
		if i%2 == 1 {
			pod = podB
		}
		if call(pod).Code == http.StatusOK {
			ok++
		}
	}
	if ok != 3 {
		t.Fatalf("3 allowed across both, got %d", ok)
	}
}

func TestSharedRateLimitEmptyKeyPassesThrough(t *testing.T) {
	limiter := ratelimit.NewLimiter(ratelimit.NewMemory(), "s", 1, time.Minute)
	h := SharedRateLimit(constKey(""), limiter)(okHandler())
	for i := 0; i < 3; i++ {
		if call(h).Code != http.StatusOK {
			t.Fatal("no key, no limit")
		}
	}
}

type downCounter struct{}

func (downCounter) Take(context.Context, string, int, time.Duration) (ratelimit.Result, error) {
	return ratelimit.Result{Allowed: true, Hits: 1}, context.DeadlineExceeded
}
func (downCounter) Refund(context.Context, string, time.Time) error { return nil }
func (downCounter) Clear(context.Context, ...string) error          { return nil }

// An abuse limit that cannot count must refuse, and must not run the handler.
func TestSharedRateLimitFailsClosedWhenTheCounterIsDown(t *testing.T) {
	reached := false
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true })
	h := SharedRateLimit(constKey("k"), ratelimit.NewLimiter(downCounter{}, "s", 5, time.Minute))(next)
	rec := call(h)
	if reached || rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("reached=%v code=%d", reached, rec.Code)
	}
}
