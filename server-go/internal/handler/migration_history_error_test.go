package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/go-chi/chi/v5"
)

type brokenHistoryTable struct{}

var errHistoryDown = errors.New("connection refused to 10.0.0.7:5432")

func (brokenHistoryTable) Insert(context.Context, domain.MigrationRecord) (bool, error) {
	return false, errHistoryDown
}
func (brokenHistoryTable) List(context.Context, string) ([]domain.MigrationRecord, error) {
	return nil, errHistoryDown
}
func (brokenHistoryTable) ImportAll(context.Context, []domain.MigrationRecord) (int, error) {
	return 0, errHistoryDown
}
func (brokenHistoryTable) ReplaceAll(context.Context, string, []domain.MigrationRecord) error {
	return errHistoryDown
}

func (brokenHistoryTable) Get(context.Context, string, string) (*domain.MigrationRecord, error) {
	return nil, errHistoryDown
}
func (brokenHistoryTable) Settle(context.Context, domain.MigrationRecord) (bool, error) {
	return false, errHistoryDown
}
func (brokenHistoryTable) Resolve(context.Context, domain.MigrationRecord) (bool, error) {
	return false, errHistoryDown
}
func (brokenHistoryTable) SettleRead(context.Context, domain.MigrationRecord, string) (bool, error) {
	return false, errHistoryDown
}
func (brokenHistoryTable) SaveTransaction(context.Context, string, string, string, string) (bool, error) {
	return false, errHistoryDown
}
func (brokenHistoryTable) Heartbeat(context.Context, string, string, time.Time) (bool, error) {
	return false, errHistoryDown
}
func (brokenHistoryTable) ListRunning(context.Context) ([]domain.MigrationRecord, error) {
	return nil, errHistoryDown
}

// A history that cannot be read is an error, never an empty list: an empty one tells the caller nothing ran.
func TestMigrationListAnswers500WhenTheHistoryCannotBeRead(t *testing.T) {
	svc := service.NewMigrationService(nil, nil, service.NewMigrationHistory(brokenHistoryTable{}, t.TempDir()))
	router := chi.NewRouter()
	router.Route("/api/provision/{projectId}/migrations", NewMigrationHandler(svc).Routes)
	w := doRequest(router, "GET", "/api/provision/proj-a/migrations/", "")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("got %d, want 500 (body: %s)", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "10.0.0.7") {
		t.Errorf("the response leaks the store's error: %s", w.Body.String())
	}
}
