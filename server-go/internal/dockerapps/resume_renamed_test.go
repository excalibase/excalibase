package dockerapps

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const appNewName = "shop"

func renamedApp(name string) *apphost.App {
	app := freeApp()
	app.Name = name
	return app
}

// startAgain is what the service asks of the runtime to start a stopped app.
func (h *harness) startAgain(app *apphost.App) {
	h.t.Helper()
	ctx := context.Background()
	name, err := h.rt.AppWorkloadName(ctx, testDB, app.ID, app.Name)
	if err != nil {
		h.t.Fatal(err)
	}
	if replicas, err := h.rt.PausedAppReplicas(ctx, testDB, app.ID, name); err != nil || replicas != 1 {
		h.t.Fatalf("paused copies of %s: %d (%v)", name, replicas, err)
	}
	if images, err := h.rt.PausedAppImages(ctx, testDB, app.ID, name); err != nil || len(images) != 1 {
		h.t.Fatalf("paused images of %s: %v (%v)", name, images, err)
	}
	if err := h.rt.ResumeAppWorkload(ctx, testDB, app.ID, name, domain.Free, time.Second); err != nil {
		h.t.Fatal(err)
	}
	served := *app
	served.Name = name
	if err := h.rt.RestoreAppRoute(ctx, testDB, &served, k8s.AppRouteOptions{}); err != nil {
		h.t.Fatal(err)
	}
}

func TestARenamedAppStartsAgainAtTheAddressItHad(t *testing.T) {
	ctx := context.Background()
	for name, tt := range map[string]struct {
		before func(*harness)
		now    string
		host   string
	}{
		"renamed":       {func(*harness) {}, appNewName, "web-abc"},
		"never renamed": {func(*harness) {}, "web", "web-abc"},
		"its own domain was routed after the rename": {func(h *harness) {
			if err := h.rt.SyncAppDomains(ctx, testDB, renamedApp(appNewName), []string{"shop.example.org"}, k8s.AppDomainOptions{}); err != nil {
				h.t.Fatal(err)
			}
		}, appNewName, "web-abc"},
		// The service puts the version before back under the failed deploy's name: its copies stay as they are.
		"a deploy under the new name failed": {func(h *harness) {
			h.deploy(renamedApp(appNewName), "dep-2")
			if err := h.rt.RollBackAppWorkload(ctx, testDB, "dep-2", restoreOf(h.t, renamedApp(appNewName), "dep-1")); err != nil {
				h.t.Fatal(err)
			}
			h.waitRestored(renamedApp(appNewName), "dep-1")
		}, appNewName, "shop-abc"},
		"and renamed once more after that": {func(h *harness) {
			h.deploy(renamedApp(appNewName), "dep-2")
			if err := h.rt.RollBackAppWorkload(ctx, testDB, "dep-2", restoreOf(h.t, renamedApp(appNewName), "dep-1")); err != nil {
				h.t.Fatal(err)
			}
			h.waitRestored(renamedApp(appNewName), "dep-1")
		}, "third", "shop-abc"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.rollout(freeApp(), "dep-1")
			tt.before(h)
			if err := h.rt.PauseAppWorkload(ctx, testDB, "app-01"); err != nil {
				t.Fatal(err)
			}
			h.startAgain(renamedApp(tt.now))
			if !h.routedTo("dep-1") || !strings.Contains(h.route(), tt.host+".apps.example.com") {
				t.Errorf("want the copies of dep-1 at %s, the route is:\n%s", tt.host, h.route())
			}
		})
	}
}

// Another app that now has the earlier name gets neither the copies nor the address while the renamed one holds them.
func TestTheNameOfAnAppNeverDeployedIsItsOwn(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	if name, err := h.rt.AppWorkloadName(context.Background(), testDB, "app-02", "web"); err != nil || name != "web" {
		t.Fatalf("name %q (%v)", name, err)
	}
	if _, err := h.rt.PausedAppReplicas(context.Background(), testDB, "app-02", "web"); err == nil {
		t.Error("another app's copies were taken for this app's")
	}
}
