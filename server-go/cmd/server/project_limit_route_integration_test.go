//go:build integration

package main

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1096 on the real router over a real platform database: a Free org's failed project does not hold its
// only slot, and the refusal for the next create names the projects that do, in the customer's words.
func TestEmptyProjectCreateAtTheLimitNamesTheProjectsHoldingTheSlots(t *testing.T) {
	world := newPGWorld(t)
	owner := world.signUp("limitowner")
	org := world.createOrg(owner, "limitorg")
	provSvc := newProvisioningService(world.store, provisioner.NewFactory(), k8s.NewMockClient())
	provSvc.SetOrgStore(world.store)
	provSvc.SetProjectCap(func(context.Context, domain.TierType) (int, bool) { return 1, true })
	deps := world.deps()
	// As the real server: one service for the create route and the project containers, so one limit.
	deps.provHandler = handler.NewProvisioningHandler(provSvc, world.store)
	deps.containerProjects = buildContainerProjects(world.store, provSvc)
	world.router = buildRouter(config.AppConfig{DeploymentMode: "cloud", AppHostingEnabled: true}, world.store, world.store, deps)

	broken := world.project(owner, org, "broken")
	if _, err := world.store.DB().Exec(`UPDATE database_instances SET status = 'FAILED' WHERE project_id = $1`, broken.key); err != nil {
		t.Fatal(err)
	}
	world.setup(owner.session, http.MethodPost, "/api/projects", jsonOf(map[string]string{"orgId": org, "name": "shop"}), http.StatusCreated)

	code, body := world.call(owner.session, http.MethodPost, "/api/projects", jsonOf(map[string]string{"orgId": org, "name": "third"}))

	if code != http.StatusConflict {
		t.Fatalf("a create at the limit: %d %s, want 409", code, body)
	}
	if !strings.Contains(body, `\"shop\" (no database)`) {
		t.Fatalf("the refusal must name the project holding the slot: %s", body)
	}
	for _, leak := range []string{"broken", org, broken.container, broken.key} {
		if strings.Contains(body, leak) {
			t.Fatalf("the refusal must not carry %q: %s", leak, body)
		}
	}
}
