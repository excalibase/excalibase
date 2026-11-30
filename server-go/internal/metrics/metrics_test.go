package metrics

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// scrape renders the default registry through promhttp and returns the body.
func scrape(t *testing.T) string {
	t.Helper()
	r := chi.NewRouter()
	r.Handle("/metrics", promhttp.Handler())
	req := httptest.NewRequest("GET", "/metrics", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("/metrics status: got %d, want 200", w.Code)
	}
	return w.Body.String()
}

func TestMiddlewareCountsRequests(t *testing.T) {
	r := chi.NewRouter()
	r.Use(Middleware)
	r.Get("/ping", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("pong"))
	})

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/ping", nil))

	body := scrape(t)
	if !strings.Contains(body, "excalibase_http_requests_total") {
		t.Fatal("expected excalibase_http_requests_total in /metrics output")
	}
	if !strings.Contains(body, `route="/ping"`) || !strings.Contains(body, `method="GET"`) {
		t.Errorf("expected route/method labels in output:\n%s", body)
	}
}

func TestObserveProvisionErrorIncrements(t *testing.T) {
	before := testutil.ToFloat64(provisionErrors)
	ObserveProvision(time.Now().Add(-2*time.Second), errors.New("boom"))
	after := testutil.ToFloat64(provisionErrors)
	if after != before+1 {
		t.Errorf("provision errors: got %v, want %v", after, before+1)
	}

	body := scrape(t)
	if !strings.Contains(body, "excalibase_provision_duration_seconds") {
		t.Error("expected excalibase_provision_duration_seconds in /metrics output")
	}
	if !strings.Contains(body, "excalibase_provision_errors_total") {
		t.Error("expected excalibase_provision_errors_total in /metrics output")
	}
}

func TestObserveProvisionSuccessDoesNotCountError(t *testing.T) {
	before := testutil.ToFloat64(provisionErrors)
	ObserveProvision(time.Now(), nil)
	if after := testutil.ToFloat64(provisionErrors); after != before {
		t.Errorf("success path bumped error counter: got %v, want %v", after, before)
	}
}

func TestMiddlewareBoundsSeriesForClientControlledInput(t *testing.T) {
	r := chi.NewRouter()
	r.Use(Middleware)
	r.Get("/known/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	httpRequests.Reset()
	for i := 0; i < 500; i++ {
		method := "ZZQ" + strconv.Itoa(i)
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, "/nope/"+strconv.Itoa(i), nil))
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/known/"+strconv.Itoa(i), nil))
	}

	if got := testutil.CollectAndCount(httpRequests); got > 4 {
		t.Fatalf("series grew with client input: got %d, want at most 4", got)
	}
	body := scrape(t)
	for _, leaked := range []string{"ZZQ", "/nope/", "/known/1\""} {
		if strings.Contains(body, leaked) {
			t.Errorf("client-controlled value %q leaked into labels", leaked)
		}
	}
	if !strings.Contains(body, `method="OTHER"`) || !strings.Contains(body, `route="/known/{id}"`) {
		t.Errorf("expected OTHER method and route pattern labels:\n%s", body)
	}
}

func TestMethodLabelKeepsStandardMethods(t *testing.T) {
	for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
		if got := methodLabel(method); got != method {
			t.Errorf("methodLabel(%q) = %q", method, got)
		}
	}
	for _, method := range []string{"get", "CONNECT", "TRACE", "PROPFIND", "ZZQ1", ""} {
		if got := methodLabel(method); got != "OTHER" {
			t.Errorf("methodLabel(%q) = %q, want OTHER", method, got)
		}
	}
}

func TestStatusLabelIsAClass(t *testing.T) {
	cases := map[int]string{100: "1xx", 200: "2xx", 204: "2xx", 302: "3xx", 404: "4xx", 499: "4xx", 500: "5xx", 599: "5xx", 600: "other", 999: "other", 99: "other", 0: "other"}
	for status, want := range cases {
		if got := statusLabel(status); got != want {
			t.Errorf("statusLabel(%d) = %q, want %q", status, got, want)
		}
	}
}

func TestMiddlewareBoundsSeriesForCustomStatusCodes(t *testing.T) {
	r := chi.NewRouter()
	r.Use(Middleware)
	r.Get("/fn", func(w http.ResponseWriter, req *http.Request) {
		code, _ := strconv.Atoi(req.URL.Query().Get("code"))
		w.WriteHeader(code)
	})

	httpRequests.Reset()
	for code := 100; code <= 999; code++ {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/fn?code="+strconv.Itoa(code), nil))
	}

	if got := testutil.CollectAndCount(httpRequests); got > 6 {
		t.Fatalf("series grew with function status codes: got %d, want at most 6", got)
	}
}
