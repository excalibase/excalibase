package shadow

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	var mu sync.Mutex
	log.SetOutput(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return out.Write(p)
	}))
	t.Cleanup(func() { log.SetOutput(testWriter{}) })
	return &out
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

type testWriter struct{}

func (testWriter) Write(p []byte) (int, error) { return len(p), nil }

func TestMismatchesAreLoggedAtMostATwentyAMinute(t *testing.T) {
	clock := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	limiter := &lineLimiter{now: func() time.Time { return clock }}
	allowed := 0
	for i := 0; i < 100; i++ {
		if limiter.allow() {
			allowed++
		}
	}
	if allowed != mismatchLogBudget {
		t.Fatalf("%d lines in one minute, want %d", allowed, mismatchLogBudget)
	}
	clock = clock.Add(61 * time.Second)
	if !limiter.allow() {
		t.Fatal("the budget did not come back after a minute")
	}
}

// A mismatch line names the route pattern and the two answers, and nothing the
// caller sent: no id from the path, no query, no header, no body.
func TestAMismatchLineCarriesNoSecretIdOrBody(t *testing.T) {
	out := captureLog(t)
	got := &recorded{}
	shadow := shadowOver(true, &directory{}, got, nil)
	defer shadow.Close()
	refusing := served(shadow, aMember(), func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"a body that must not be logged: BODYSECRET"}`, http.StatusForbidden)
	})
	request := httptest.NewRequest(http.MethodGet, "/api/orgs/org-SECRETID/?token=QUERYSECRET", nil)
	request.Header.Set("Authorization", "Bearer HEADERSECRET")
	request.Header.Set("Cookie", "session=COOKIESECRET")
	refusing.ServeHTTP(httptest.NewRecorder(), request)
	shadow.Idle()
	line := out.String()
	if !strings.Contains(line, "iam shadow mismatch") || !strings.Contains(line, aPattern) {
		t.Fatalf("no mismatch line with the route pattern: %q", line)
	}
	for _, secret := range []string{"SECRETID", "QUERYSECRET", "HEADERSECRET", "COOKIESECRET", "BODYSECRET", "usr-1"} {
		if strings.Contains(line, secret) {
			t.Errorf("the log line carries %q: %q", secret, line)
		}
	}
}

// The metric's labels come from the route table and fixed words only, so a
// request cannot grow the number of series by what it names.
func TestMetricLabelsDoNotGrowWithTheIdsRequested(t *testing.T) {
	got := &recorded{}
	shadow := shadowOver(true, &directory{}, got, nil)
	defer shadow.Close()
	handler := served(shadow, aMember(), behaviours["a plain answer"])
	series := func() int { return testutil.CollectAndCount(decisions) }
	before := series()
	for _, id := range []string{"org-a", "org-b", "org-c", "org-d", "org-e", "org-f"} {
		request := httptest.NewRequest(http.MethodGet, "/api/orgs/"+id+"/", nil)
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}
	shadow.Idle()
	if grown := series() - before; grown > 1 {
		t.Fatalf("6 org ids made %d new series", grown)
	}
}
