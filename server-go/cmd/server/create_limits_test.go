package main

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

// EXC-1131: the router hands the create budget to every handler that creates, and it bites on the real routes.
func TestTheRouterLimitsCreates(t *testing.T) {
	var deps *handlerDeps
	router, who, _, _ := buildMatrixPlatform(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(d *handlerDeps, platform *fakePlatform) {
		platform.AddMember(matrixOrgA, matrixDevID, domain.OrgRoleOwner)
		d.createBudget = handler.NewCreateBudget(ratelimit.NewMemory(), 1, 1)
		deps = d
	})

	for name, h := range map[string]any{"provisioning": deps.provHandler, "backup": deps.backupHandler, "projects": deps.containerProjects} {
		if reflect.ValueOf(h).Elem().FieldByName("creates").IsNil() {
			t.Errorf("the %s handler was given no create budget", name)
		}
	}

	create := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/projects", strings.NewReader(`{"orgId":"`+matrixOrgA+`","name":"Shop"}`))
		req.Header.Set("Authorization", "Bearer "+who[callerDeveloper])
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	if w := create(); w.Code == http.StatusTooManyRequests {
		t.Fatalf("first create: %d %s", w.Code, w.Body)
	}
	if w := create(); w.Code != http.StatusTooManyRequests {
		t.Fatalf("second create: %d %s", w.Code, w.Body)
	}
}

func TestTheProductionCreateBudget(t *testing.T) {
	if createsPerUserPerHour != 20 || createsPerOrgPerHour != 30 || newCreateBudget(ratelimit.NewMemory()) == nil {
		t.Fatalf("per user %d, per org %d", createsPerUserPerHour, createsPerOrgPerHour)
	}
}
