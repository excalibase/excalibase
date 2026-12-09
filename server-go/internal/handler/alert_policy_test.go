package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
)

// An alert of a project is listed to a member only when the policies, where they have a say, let them read that
// project's alerts and see the project.
func TestAlertsLeaveOutProjectsThePoliciesHideFromTheMember(t *testing.T) {
	h := alertScopeHandler(t)
	user := &domain.User{ID: alertMemberA, Role: "user", Active: true}
	for name, tc := range map[string]struct {
		allow func(authz.Action) bool
		want  int
	}{
		"no checker":          {nil, 1},
		"policies allow":      {func(authz.Action) bool { return true }, 1},
		"alerts read denied":  {func(a authz.Action) bool { return a != authz.MonitoringGetAlerts }, 0},
		"project read denied": {func(a authz.Action) bool { return a != authz.ProjectGet }, 0},
	} {
		ctx := auth.SetToken(auth.SetUser(context.Background(), user), &domain.AccessToken{})
		if tc.allow != nil {
			ctx = policyctx.With(ctx, &fixedPolicy{allow: tc.allow})
		}
		recorder := httptest.NewRecorder()
		h.GetActive(recorder, httptest.NewRequest(http.MethodGet, "/api/alerts/", nil).WithContext(ctx))
		var alerts []domain.Alert
		_ = json.Unmarshal(recorder.Body.Bytes(), &alerts)
		if recorder.Code != http.StatusOK || len(alerts) != tc.want {
			t.Errorf("%s: %d, %d alerts, want %d", name, recorder.Code, len(alerts), tc.want)
		}
	}
}

type fixedPolicy struct{ allow func(authz.Action) bool }

func (f *fixedPolicy) ForProject(context.Context, string, string) func(authz.Action) bool {
	return f.allow
}

func (f *fixedPolicy) ForOrg(context.Context, string, string, string) func(authz.Action) bool {
	return f.allow
}
