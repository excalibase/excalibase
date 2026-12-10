package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
)

// EXC-660: an Admin lets an app's previews read the project's database; every change is audited.

type databaseControl struct {
	refuse      error
	withdrawErr error
	withdrawn   int
}

func (c *databaseControl) DatabaseSupported(context.Context, string) error { return c.refuse }

func (c *databaseControl) WithdrawDatabaseAccess(context.Context, string, string) error {
	c.withdrawn++
	return c.withdrawErr
}

const databasePath = "/api/projects/p1/apps/a1/previews/database"

func databaseRouter(audit auditWriter, control *databaseControl) (http.Handler, *previewStore) {
	store := &previewStore{connection: &sitebuilds.AppConnection{}}
	service := sitebuilds.NewService(store, nil, nil, nil, nil, sitebuilds.Options{Mode: sitebuilds.ModeOn})
	service.EnableApps(sitebuilds.AppSupport{Apps: previewApps{}, PreviewDatabase: control,
		Flags: features.NewStatic(features.AppGitBuilds, features.AppPreviews)})
	return appPreviewRouter(service, true, audit), store
}

func TestAppPreviews_DatabaseNeedsAnAdmin(t *testing.T) {
	router, store := databaseRouter(nil, &databaseControl{})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("PUT", databasePath, "developer", `{"enabled":true}`))
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "gate admin") || store.connection.Previews.DatabaseRead {
		t.Fatalf("developer = %d %s, on = %v", recorder.Code, recorder.Body.String(), store.connection.Previews.DatabaseRead)
	}
}

func TestAppPreviews_DatabaseRouteSavesTheSettingAndAuditsEveryChange(t *testing.T) {
	audit := &recordedAudit{}
	control := &databaseControl{}
	router, store := databaseRouter(audit, control)
	for _, enabled := range []bool{true, false} {
		body := `{"enabled":false}`
		if enabled {
			body = `{"enabled":true}`
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, appPreviewRequest("PUT", databasePath, "admin", body))
		if recorder.Code != http.StatusOK || store.connection.Previews.DatabaseRead != enabled {
			t.Fatalf("enabled=%v: status %d, body %s", enabled, recorder.Code, recorder.Body.String())
		}
	}
	if len(audit.entries) != 2 {
		t.Fatalf("audit %+v", audit.entries)
	}
	first, second := audit.entries[0], audit.entries[1]
	if first.Action != "app_preview.database.update" || first.ResourceID != "a1" || first.ProjectID != "p1" ||
		!strings.Contains(first.Details, `"enabled":true`) || !strings.Contains(second.Details, `"enabled":false`) {
		t.Fatalf("audit %+v / %+v", first, second)
	}
	if control.withdrawn != 1 {
		t.Fatalf("withdrawn %d: only turning it off takes logins back", control.withdrawn)
	}
}

func TestAppPreviews_DatabaseRouteRefusesWhatTheDatabaseCannotDoAndAuditsNothing(t *testing.T) {
	audit := &recordedAudit{}
	router, store := databaseRouter(audit, &databaseControl{refuse: &apppreviews.DatabaseRefusal{Reason: "previews can read a Postgres database only for now"}})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("PUT", databasePath, "admin", `{"enabled":true}`))
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "Postgres database only for now") {
		t.Fatalf("status %d, body %s", recorder.Code, recorder.Body.String())
	}
	if len(audit.entries) != 0 || store.connection.Previews.DatabaseRead {
		t.Fatalf("audit %d, on = %v", len(audit.entries), store.connection.Previews.DatabaseRead)
	}
}

func TestAppPreviews_DatabaseRouteRefusesBadJSONAndAMissingFlag(t *testing.T) {
	router, _ := databaseRouter(nil, &databaseControl{})
	for _, body := range []string{`{`, `{}`, `{"enabled":"yes"}`} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, appPreviewRequest("PUT", databasePath, "admin", body))
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("%s = %d", body, recorder.Code)
		}
	}
}

// The setting is saved, so the change is audited, but the answer says the logins are not all gone.
func TestAppPreviews_DatabaseOffThatCouldNotTakeTheLoginsBackIsAuditedAndNotSuccess(t *testing.T) {
	audit := &recordedAudit{}
	control := &databaseControl{}
	router, store := databaseRouter(audit, control)
	router.ServeHTTP(httptest.NewRecorder(), appPreviewRequest("PUT", databasePath, "admin", `{"enabled":true}`))
	control.withdrawErr = errors.New("database down: secret detail")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("PUT", databasePath, "admin", `{"enabled":false}`))
	if recorder.Code != http.StatusBadGateway || strings.Contains(recorder.Body.String(), "secret detail") {
		t.Fatalf("status %d, body %s", recorder.Code, recorder.Body.String())
	}
	if store.connection.Previews.DatabaseRead || len(audit.entries) != 2 || !strings.Contains(audit.entries[1].Details, "withdrawal_failed") {
		t.Fatalf("on = %v, audit %+v", store.connection.Previews.DatabaseRead, audit.entries)
	}
}

func TestAppPreviews_OverviewShowsTheDatabaseSettingToAnyRole(t *testing.T) {
	router, store := databaseRouter(nil, &databaseControl{})
	store.connection.Previews.DatabaseRead = true
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("GET", "/api/projects/p1/apps/a1/previews", "viewer", ""))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"databaseRead":true`) {
		t.Fatalf("status %d, body %s", recorder.Code, recorder.Body.String())
	}
}
