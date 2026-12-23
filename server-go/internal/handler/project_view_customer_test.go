package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The project a customer reads carries nothing of how the platform names or runs it (EXC-1070).
func platformNamedProject() *domain.DatabaseInstance {
	inst := &domain.DatabaseInstance{
		ProjectID: "proj-1", OrgID: "org1", Status: "ACTIVE", Namespace: "44fe42c7aafbf58eb37804ad53fda36b-prj-l4zmf4aqjiuu",
		DeploymentMode: domain.ModeK8s, StorageClass: "excalibase-tenant",
	}
	inst.Infra = domain.NewInfraNames("proj-1")
	return inst
}

func projectJSON(t *testing.T, ctx context.Context, listed bool) map[string]any {
	t.Helper()
	h := &ProvisioningHandler{}
	var raw []byte
	var err error
	if listed {
		raw, err = json.Marshal(h.projectListResponse(ctx, []*domain.DatabaseInstance{platformNamedProject()}))
	} else {
		raw, err = json.Marshal(h.projectResponse(ctx, platformNamedProject()))
	}
	if err != nil {
		t.Fatal(err)
	}
	if listed {
		var rows []map[string]any
		if err := json.Unmarshal(raw, &rows); err != nil || len(rows) != 1 {
			t.Fatalf("list answer: %s", raw)
		}
		return rows[0]
	}
	var one map[string]any
	if err := json.Unmarshal(raw, &one); err != nil {
		t.Fatal(err)
	}
	return one
}

func TestACustomersProjectNamesNothingOfThePlatformsInfrastructure(t *testing.T) {
	for _, role := range []string{"user", "platform_admin"} {
		for _, listed := range []bool{false, true} {
			assertNoPlatformNames(t, fmt.Sprintf("role %s listed=%v", role, listed), projectJSON(t, userContext(role), listed))
		}
	}
}

func assertNoPlatformNames(t *testing.T, who string, got map[string]any) {
	t.Helper()
	for _, field := range []string{"namespace", "infra", "storageClass", "deploymentMode"} {
		if value, present := got[field]; present {
			t.Errorf("%s: %q is shown to the customer: %v", who, field, value)
		}
	}
	raw, _ := json.Marshal(got)
	for _, leaked := range []string{"prj-l4zmf4aqjiuu", "excalibase-tenant", "ClusterName", "VaultKey"} {
		if strings.Contains(string(raw), leaked) {
			t.Errorf("%s: %q is in the answer: %s", who, leaked, raw)
		}
	}
	if got["projectId"] != "proj-1" || got["status"] != "ACTIVE" {
		t.Errorf("%s: the project itself must stay: %v", who, got)
	}
}

// A single host's own operator is the customer; Studio asks the mode to hide the cluster settings card.
func TestASingleHostProjectStillSaysItIsOne(t *testing.T) {
	inst := platformNamedProject()
	inst.DeploymentMode = domain.ModeDocker
	raw, _ := json.Marshal((&ProvisioningHandler{}).projectResponse(userContext("user"), inst))
	if !strings.Contains(string(raw), `"deploymentMode":"docker"`) {
		t.Fatalf("Studio reads docker to hide what a single host lacks: %s", raw)
	}
}

// A container project's namespace is the platform's own name for it (EXC-1070).
func TestACustomersContainerProjectNamesNoNamespace(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleOwner, 1)
	created := f.do(http.MethodPost, "/api/projects", containerCreate)
	listed := f.do(http.MethodGet, "/api/projects", "")
	for _, answer := range []*httptest.ResponseRecorder{created, listed} {
		if answer.Code >= http.StatusMultipleChoices || !strings.Contains(answer.Body.String(), `"name":"Shop"`) {
			t.Fatalf("answer: %d %s", answer.Code, answer.Body)
		}
		if strings.Contains(answer.Body.String(), "namespace") {
			t.Errorf("the namespace is shown to the customer: %s", answer.Body)
		}
	}
}
