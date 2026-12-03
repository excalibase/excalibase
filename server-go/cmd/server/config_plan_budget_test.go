package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
)

func TestServeConfig_PlanBudgetShowsOnOnlyWhereItCharges(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want bool
	}{{"cloud", true}, {"selfhosted", false}} {
		t.Run(tc.mode, func(t *testing.T) {
			handlerFn := serveConfig(config.AppConfig{DeploymentMode: tc.mode}, features.NewStatic(features.PlanBudget))
			rec := httptest.NewRecorder()
			handlerFn(rec, httptest.NewRequest(http.MethodGet, "/api/config", nil))
			var body struct{ Features map[string]bool }
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if got := body.Features[string(features.PlanBudget)]; got != tc.want {
				t.Errorf("planbudget reported %v in %s mode, want %v", got, tc.mode, tc.want)
			}
		})
	}
}
