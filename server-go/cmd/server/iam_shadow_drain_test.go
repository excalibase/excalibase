package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam/shadow"
	"github.com/excalibase/provisioning-poc/internal/readiness"
	"github.com/go-chi/chi/v5"
)

func TestDrainStopsTheShadowCheckAndFailsReadiness(t *testing.T) {
	var results []shadow.Result
	source := &matrixIAM{}
	check := shadow.New(shadow.Options{Flags: features.NewStatic(features.IAMShadow), Directory: source, Grants: source, Observe: func(r shadow.Result) { results = append(results, r) }})
	router := chi.NewRouter()
	router.Use(check.Middleware)
	router.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {})
	ready := readiness.New(nil, nil, readiness.Options{})

	shutdownDrain(ready, check)()

	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
	check.Idle()
	if len(results) != 0 {
		t.Fatalf("a drained shadow still checked: %+v", results)
	}
	recorder := httptest.NewRecorder()
	ready.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("readiness answered %d after the drain", recorder.Code)
	}
}

func TestDrainWithNoShadowStillFailsReadiness(t *testing.T) {
	ready := readiness.New(nil, nil, readiness.Options{})
	shutdownDrain(ready, nil)()
	recorder := httptest.NewRecorder()
	ready.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("readiness answered %d", recorder.Code)
	}
}

type noConnections struct{}

func (noConnections) Connect(context.Context) (driver.Conn, error) { return nil, errors.New("none") }
func (noConnections) Driver() driver.Driver                        { return nil }

type storeWithPool struct{ db *sql.DB }

func (s storeWithPool) DB() *sql.DB { return s.db }

func TestTheShadowReadsThePlatformPoolItSharesNotASecondOne(t *testing.T) {
	db := sql.OpenDB(noConnections{})
	defer db.Close()
	db.SetMaxOpenConns(7)
	stats := poolStatsOf(storeWithPool{db})
	if stats == nil || stats().MaxOpenConnections != 7 {
		t.Fatal("the shadow does not read the platform pool's own stats")
	}
	if poolStatsOf(struct{}{}) != nil {
		t.Fatal("a store without a pool got stats")
	}
}
