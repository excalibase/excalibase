package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// stoppedRestoreOwner drives the real router on org A's project as a protected
// project whose restore is at step, and keeps what a request changed.
func stoppedRestoreOwner(t *testing.T, step, source string) (func(method, path, body, who string) (int, string), string) {
	t.Helper()
	seeded := false
	h, principals := policyRouterWith(t, func(inst *domain.DatabaseInstance) {
		if seeded {
			return
		}
		protected := true
		inst.Status, inst.CurrentStep, inst.DeletionProtection = string(domain.StatusRestoring), step, &protected
		inst.RestoredFromProjectID = source
	})
	seeded = true
	tokens := map[string]string{}
	for _, p := range principals {
		tokens[p.Name] = p.token
	}
	return func(method, path, body, who string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tokens[who])
		w := httptest.NewRecorder()
		h.router.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}, "/api/provision/" + matrixProjectA
}

// A restore that stopped, in place or into a new project, leaves a project its
// owner can still get rid of (EXC-1278).
func TestAStoppedRestoreCanBeUnprotectedAndDeleted(t *testing.T) {
	for name, source := range map[string]string{"in place": "", "into a new project": "proj-source"} {
		t.Run(name, func(t *testing.T) {
			call, project := stoppedRestoreOwner(t, domain.RestoreStepRestoreStopped, source)
			if code, body := call(http.MethodDelete, project, "", "orgOwner"); code != http.StatusBadRequest || !strings.Contains(body, "protection") {
				t.Fatalf("protected delete: %d %s", code, body)
			}
			if code, body := call(http.MethodPatch, project+"/deletion-protection", `{"enabled":false}`, "orgOwner"); code != http.StatusOK {
				t.Fatalf("switching protection off: %d %s", code, body)
			}
			// The teardown itself has no cluster here; what matters is that the delete is taken.
			if code, body := call(http.MethodDelete, project, "", "orgOwner"); code >= http.StatusBadRequest && code < http.StatusInternalServerError {
				t.Fatalf("delete: %d %s", code, body)
			}
		})
	}
}

func TestProtectionStaysShutWhileARestoreRunsAndToAViewer(t *testing.T) {
	for name, tc := range map[string]struct {
		step, who string
		want      int
	}{
		"replacing":       {domain.RestoreStepReplacing, "orgOwner", http.StatusConflict},
		"stopping writes": {domain.RestoreStepStoppingWrites, "orgOwner", http.StatusConflict},
		"no step yet":     {"", "orgOwner", http.StatusConflict},
		"a viewer":        {domain.RestoreStepRestoreStopped, "orgViewer", http.StatusForbidden},
		"another org":     {domain.RestoreStepRestoreStopped, "otherOrgMember", http.StatusNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			call, project := stoppedRestoreOwner(t, tc.step, "")
			if code, body := call(http.MethodPatch, project+"/deletion-protection", `{"enabled":false}`, tc.who); code != tc.want {
				t.Fatalf("%d %s, want %d", code, body, tc.want)
			}
		})
	}
}
