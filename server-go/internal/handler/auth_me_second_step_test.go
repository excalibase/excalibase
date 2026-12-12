package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

type noSecondStep struct{}

func (noSecondStep) SecondStepEnrolled(context.Context, string) (bool, error) { return false, nil }

func TestWhoAmISaysWhenStaffMustEnrolFirst(t *testing.T) {
	h := NewAuthHandler(newMockUserStore(), newMockTokenStore())
	gated := auth.RequireStaffSecondStep(true, noSecondStep{}, nil)(http.HandlerFunc(h.WhoAmI))
	for role, want := range map[string]bool{"platform_admin": true, "user": false} {
		req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
		req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "u1", Username: "u1", Role: role, Active: true}))
		w := httptest.NewRecorder()
		gated.ServeHTTP(w, req)
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", role, w.Code, w.Body.String())
		}
		if got, _ := body["mfaEnrollmentRequired"].(bool); got != want || body["id"] != "u1" {
			t.Fatalf("%s: want mfaEnrollmentRequired=%v, got %v", role, want, body)
		}
	}
}
