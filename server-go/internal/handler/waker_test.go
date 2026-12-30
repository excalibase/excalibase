package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/wakerapi"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
)

type tokenNodes map[string]string

func (t tokenNodes) WakerNode(_ context.Context, token string) (string, error) {
	node, ok := t[token]
	if !ok {
		return "", k8s.ErrWakerTokenRefused
	}
	if token == "expired" {
		return node, fmt.Errorf("%w: expired", k8s.ErrWakerTokenRefused)
	}
	return node, nil
}

type wakerRoutes struct {
	ports     map[string][]int
	listening map[string]string
	marked    []int
}

func (w *wakerRoutes) WakerRoutesOn(_ context.Context, node string) ([]storage.WakerRoute, error) {
	var routes []storage.WakerRoute
	for _, port := range w.ports[node] {
		routes = append(routes, storage.WakerRoute{Node: node, Port: port})
	}
	return routes, nil
}

func (w *wakerRoutes) MarkWakerListening(_ context.Context, node, address string, ports []int) error {
	w.listening[node] = address
	w.marked = ports
	return nil
}

type wakeAnswers struct {
	address string
	err     error
	asked   []string
}

func (w *wakeAnswers) Wake(ctx context.Context, node string, port int) (string, error) {
	w.asked = append(w.asked, node)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return w.address, w.err
}

type wakerFixture struct {
	routes *wakerRoutes
	wake   *wakeAnswers
	router *chi.Mux
}

func newWakerFixture(t *testing.T) wakerFixture {
	t.Helper()
	f := wakerFixture{
		routes: &wakerRoutes{ports: map[string][]int{"node-1": {30001, 30002}, "node-2": {30009}}, listening: map[string]string{}},
		wake:   &wakeAnswers{address: "10.42.1.5:5432"},
		router: chi.NewRouter(),
	}
	h, err := NewWakerHandler(tokenNodes{"token-1": "node-1", "expired": "node-1"}, f.routes, f.wake)
	if err != nil {
		t.Fatal(err)
	}
	h.Mount(f.router)
	return f
}

func (f wakerFixture) call(path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.RemoteAddr = "10.42.0.17:41234"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, req)
	return recorder
}

func TestWakerRoutes_AnswersTheCallersServerAndRecordsWhereItListens(t *testing.T) {
	f := newWakerFixture(t)
	res := f.call(wakerapi.RoutesPath, "token-1", `{"listening":[30001]}`)
	if res.Code != http.StatusOK {
		t.Fatalf("code %d %s", res.Code, res.Body)
	}
	var body wakerapi.RoutesResponse
	_ = json.Unmarshal(res.Body.Bytes(), &body)
	if len(body.Ports) != 2 || body.Ports[0] != 30001 || body.Ports[1] != 30002 {
		t.Fatalf("ports %v", body.Ports)
	}
	if f.routes.listening["node-1"] != "10.42.0.17" || len(f.routes.marked) != 1 || f.routes.marked[0] != 30001 {
		t.Fatalf("listening %v %v", f.routes.listening, f.routes.marked)
	}
}

func TestWakerHandler_RefusesWithoutAWakerToken(t *testing.T) {
	f := newWakerFixture(t)
	for _, token := range []string{"", "someone-else", "expired"} {
		for _, path := range []string{wakerapi.RoutesPath, wakerapi.WakePath} {
			if res := f.call(path, token, `{"port":30001,"listening":[30001]}`); res.Code != http.StatusUnauthorized {
				t.Fatalf("%s with %q: %d", path, token, res.Code)
			}
		}
	}
	if len(f.wake.asked) != 0 || len(f.routes.listening) != 0 {
		t.Fatal("a refused call did something")
	}
}

func TestWakerWake_AnswersWhereTheDatabaseIs(t *testing.T) {
	f := newWakerFixture(t)
	res := f.call(wakerapi.WakePath, "token-1", `{"port":30001}`)
	var body wakerapi.WakeResponse
	_ = json.Unmarshal(res.Body.Bytes(), &body)
	if res.Code != http.StatusOK || body.Address != "10.42.1.5:5432" {
		t.Fatalf("code %d body %s", res.Code, res.Body)
	}
	if len(f.wake.asked) != 1 || f.wake.asked[0] != "node-1" {
		t.Fatalf("asked for %v", f.wake.asked)
	}
}

func TestWakerWake_SaysWaitGoneOrFailed(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
	}{
		{warmpool.ErrWakeWait, http.StatusServiceUnavailable},
		{storage.ErrNoWakerRoute, http.StatusNotFound},
		{errors.New("resize refused on node-1 at 10.0.0.3"), http.StatusBadGateway},
	} {
		f := newWakerFixture(t)
		f.wake.err = tc.err
		res := f.call(wakerapi.WakePath, "token-1", `{"port":30001}`)
		if res.Code != tc.code || strings.Contains(res.Body.String(), "10.0.0.3") {
			t.Fatalf("%v: code %d body %s", tc.err, res.Code, res.Body)
		}
	}
}

func TestWakerWake_RefusesABadPort(t *testing.T) {
	f := newWakerFixture(t)
	for _, body := range []string{`{"port":0}`, `{"port":70000}`, `not json`} {
		if res := f.call(wakerapi.WakePath, "token-1", body); res.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", body, res.Code)
		}
	}
	if len(f.wake.asked) != 0 {
		t.Fatal("woke on a bad request")
	}
}

func TestWakerRoutes_RefusesTooManyPorts(t *testing.T) {
	f := newWakerFixture(t)
	ports := make([]string, maxWakerPorts+1)
	for i := range ports {
		ports[i] = "30001"
	}
	if res := f.call(wakerapi.RoutesPath, "token-1", `{"listening":[`+strings.Join(ports, ",")+`]}`); res.Code != http.StatusBadRequest {
		t.Fatalf("code %d", res.Code)
	}
}

func TestWakerHandler_TakesOnlyABearerToken(t *testing.T) {
	f := newWakerFixture(t)
	req := httptest.NewRequest(http.MethodPost, wakerapi.WakePath, strings.NewReader(`{"port":30001}`))
	req.Header.Set("Authorization", "token-1")
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("code %d", recorder.Code)
	}
}

// A waker that hangs up does not cut the wake short half way.
func TestWakerWake_FinishesAWakeTheCallerGaveUpOn(t *testing.T) {
	f := newWakerFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, wakerapi.WakePath, strings.NewReader(`{"port":30001}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer token-1")
	req.RemoteAddr = "10.42.0.17:41234"
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("code %d %s", recorder.Code, recorder.Body)
	}
}
