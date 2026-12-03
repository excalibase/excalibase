package main

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// The copies route answers when either dbha or planbudget is on, and looks
// unmounted when neither is, whichever role asks.
func TestCopiesRoute_FollowsDbhaOrPlanBudgetOnTheRealRouter(t *testing.T) {
	cases := []struct {
		name    string
		flags   []features.Feature
		mounted bool
	}{
		{"neither", nil, false},
		{"dbha only", []features.Feature{features.DBHA}, true},
		{"planbudget only", []features.Feature{features.PlanBudget}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			router, who, _ := buildMatrixWith(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(deps *handlerDeps) {
				deps.features = features.NewStatic(tc.flags...)
			})
			mounted := matrixRequest(router, http.MethodPut, "/api/provision/proj-a/copies", who[callerDeveloper]) != http.StatusNotFound
			if mounted != tc.mounted {
				t.Errorf("PUT copies with %s: mounted = %v, want %v", tc.name, mounted, tc.mounted)
			}
		})
	}
}
