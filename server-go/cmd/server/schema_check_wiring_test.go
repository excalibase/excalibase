package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
)

var errNoPool = errors.New("no database in this test")

// closedPools opens nothing: a check must not need the database.
type closedPools struct{}

func (closedPools) Open(context.Context, string) (*sql.DB, error)      { return nil, errNoPool }
func (closedPools) OpenOwner(context.Context, string) (*sql.DB, error) { return nil, errNoPool }
func (closedPools) OpenMySQL(context.Context, string, bool) (*sql.DB, error) {
	return nil, errNoPool
}
func (closedPools) KillMySQLQuery(context.Context, *sql.DB, int64) error { return errNoPool }
func (closedPools) Evict(string)                                         {}
func (closedPools) ProjectStatusChanged(string, string)                  {}

type publishedChanges struct{ events []domain.PolicyChangeEvent }

func (p *publishedChanges) PublishPolicyChange(_ context.Context, event domain.PolicyChangeEvent) {
	p.events = append(p.events, event)
}

func (p *publishedChanges) PublishConfirmed(ctx context.Context, evt domain.PolicyChangeEvent) error {
	p.PublishPolicyChange(ctx, evt)
	return nil
}

type recordedActivity struct{ projects []string }

func (a *recordedActivity) Record(_ context.Context, projectID string, _ domain.ActivitySource) {
	a.projects = append(a.projects, projectID)
}

// EXC-933: Studio checks every schema change before it runs. A check runs
// nothing, so it must not evict the engine's schema cache or count as activity.
func TestASQLCheckAnnouncesNoSchemaChange(t *testing.T) {
	published, activity := &publishedChanges{}, &recordedActivity{}
	router, who, _ := buildMatrixWith(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(deps *handlerDeps) {
		schemaHandler := handler.NewSchemaHandler(closedPools{}, time.Second)
		schemaHandler.SetPublisher(published)
		deps.schemaHandler = schemaHandler
		deps.activity = custommw.ProjectActivity(activity)
	})

	req := httptest.NewRequest(http.MethodPost, "/api/schema/"+matrixProjectA+"/check",
		strings.NewReader(`{"query":"CREATE INDEX i ON t (a)"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+who[callerDeveloper])
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "index_locks_writes") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	if len(published.events) != 0 {
		t.Errorf("a check announced a schema change: %+v", published.events)
	}
	if len(activity.projects) != 0 {
		t.Errorf("a check counted as project activity: %v", activity.projects)
	}
}

// The production /check route reads ?schema= like the other schema routes, so
// an invalid one is refused before anything is read.
func TestASQLCheckRefusesAnInvalidSchemaParam(t *testing.T) {
	router, who, _ := buildMatrixWith(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(deps *handlerDeps) {
		deps.schemaHandler = handler.NewSchemaHandler(closedPools{}, time.Second)
	})
	req := httptest.NewRequest(http.MethodPost, "/api/schema/"+matrixProjectA+"/check?schema=bad%20name",
		strings.NewReader(`{"query":"CREATE INDEX i ON t (a)"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+who[callerDeveloper])
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}
