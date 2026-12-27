package handler

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

var internalSteps = []string{"primary pod", "exec CREATE ROLE in database", "apply CNPG cluster", "apply MySQL cluster"}

// A customer reads the step codes Studio turns into words, never what the platform calls its own work (EXC-1070).
func TestAFailedCreateNamesNoInternalStep(t *testing.T) {
	for _, step := range internalSteps {
		inst := &domain.DatabaseInstance{ProjectID: "p1", Status: "FAILED", CurrentStep: step, FailureStep: step}
		customer := visibleTo(userContext("user"), inst)
		if customer.CurrentStep != "" || customer.FailureStep != "" {
			t.Errorf("%q: currentStep=%q failureStep=%q", step, customer.CurrentStep, customer.FailureStep)
		}
		if staff := visibleTo(userContext("platform_admin"), inst); staff.CurrentStep != step || staff.FailureStep != step {
			t.Errorf("%q: staff keep the step, got %q %q", step, staff.CurrentStep, staff.FailureStep)
		}
		resp := &domain.ProvisioningResponse{Status: "FAILED", FailureStep: step}
		if got := customerProvisioning(userContext("user"), resp).FailureStep; got != "" {
			t.Errorf("create answer: %q", got)
		}
		if got := customerProvisioning(userContext("platform_operator"), resp).FailureStep; got != step {
			t.Errorf("create answer (staff): %q", got)
		}
		h := &ProvisioningHandler{instances: &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{"p1": inst}}}
		w := httptest.NewRecorder()
		h.writeLifecycleError(userContext("user"), w, "p1", errors.New("boom"))
		if strings.Contains(w.Body.String(), step) {
			t.Errorf("lifecycle error: %s", w.Body)
		}
	}
}

func TestAStepCodeStillReachesTheCustomer(t *testing.T) {
	for _, step := range []string{domain.RestoreStepRestoreStopped, domain.MajorUpgradeStepWaiting} {
		inst := &domain.DatabaseInstance{ProjectID: "p1", Status: "RESTORING", CurrentStep: step}
		if got := visibleTo(userContext("user"), inst).CurrentStep; got != step {
			t.Errorf("currentStep = %q, want %q", got, step)
		}
	}
}

// The refusal for adding MySQL copies says what happens, not which operator runs the database.
func TestTheWritePauseRefusalNamesNoOperator(t *testing.T) {
	w := httptest.NewRecorder()
	writeClusterChangeError(w, "p1", "copies change", service.ErrWritePauseNotAccepted)
	if body := w.Body.String(); strings.Contains(body, "MOCO") || !strings.Contains(body, "Copies cannot be removed") {
		t.Errorf("refusal: %s", body)
	}
}
