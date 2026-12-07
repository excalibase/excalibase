package dockerapps

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-660 phase 7: a pull request's preview runs on a network of its own, apart from the project's database and apps.

const (
	previewLabelText = "abcdefghijklmnopqrstuvwxyz"
	previewNet       = "excalibase-net-pv-proj-abc"
)

// previewOf is the hidden app that runs one pull request's preview of the test app.
func previewOf(t *testing.T, previewID string) *apphost.App {
	t.Helper()
	parent := freeApp()
	preview, err := apphost.NewPreviewApp(parent, previewID, previewLabelText)
	if err != nil {
		t.Fatal(err)
	}
	return preview
}

func (h *harness) previewRoute(preview *apphost.App) string {
	h.t.Helper()
	raw, err := os.ReadFile(filepath.Join(h.dir, testProject+"."+preview.ID+".caddy"))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return string(raw)
}

func TestAPreviewRunsOnANetworkOfItsOwn(t *testing.T) {
	h := newHarness(t, nil)
	preview := previewOf(t, "p1")
	h.rollout(preview, "dep-1")

	containers := h.engine.appContainers(preview.ID)
	if len(containers) != 1 {
		t.Fatalf("preview containers %+v", containers)
	}
	if got := string(containers[0].host.NetworkMode); got != previewNet {
		t.Fatalf("the preview runs on %q, want %q", got, previewNet)
	}
	if _, made := h.engine.networks[testNet]; made {
		t.Fatalf("a preview made the project's network: %v", h.engine.networks[testNet])
	}
	net := h.engine.networks[previewNet]
	if net == nil || !net.options.Internal || net.options.Labels[labelManaged] != "true" || net.options.Labels[labelProject] != testProject {
		t.Fatalf("preview network %+v", net)
	}
	if slices.Contains(net.members, testDB) {
		t.Fatalf("the project's database is on the preview's network: %v", net.members)
	}
	if !slices.Contains(net.members, "edge01") {
		t.Fatalf("the edge cannot reach the preview: %v", net.members)
	}
	if containers[0].config.Labels[labelPreview] != "true" {
		t.Fatalf("the preview's container is not marked: %v", containers[0].config.Labels)
	}
	if len(h.engine.containers["edge01"].aliases[previewNet]) != 0 {
		t.Fatalf("the edge answers for the platform's hosts on the preview's network: %v", h.engine.containers["edge01"].aliases[previewNet])
	}
}

func TestAPreviewIsNotOnTheProjectNetworkBesideItsApp(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	preview := previewOf(t, "p1")
	h.rollout(preview, "dep-2")

	project := h.engine.networks[testNet]
	previewID := h.engine.appContainers(preview.ID)[0].id
	if slices.Contains(project.members, previewID) {
		t.Fatalf("the preview joined the project's network: %v", project.members)
	}
	appID := h.engine.appContainers("app-01")[0].id
	if slices.Contains(h.engine.networks[previewNet].members, appID) || slices.Contains(h.engine.networks[previewNet].members, testDB) {
		t.Fatalf("the project's app or database is on the preview's network: %v", h.engine.networks[previewNet].members)
	}
}

// A remake of an older project network puts the project's own apps back; a preview is never one of them.
func TestARemadeProjectNetworkNeverTakesAPreview(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.Egress = true })
	verified(t, h)
	h.rollout(freeApp(), "dep-1")
	preview := previewOf(t, "p1")
	h.rollout(preview, "dep-2")
	delete(h.engine.networks[testNet].options.Options, bridgeNameOption)
	if err := h.rt.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	previewID := h.engine.appContainers(preview.ID)[0].id
	if slices.Contains(h.engine.networks[testNet].members, previewID) {
		t.Fatalf("the remake put the preview on the project's network: %v", h.engine.networks[testNet].members)
	}
	if !slices.Contains(h.engine.networks[previewNet].members, previewID) {
		t.Fatalf("the preview left its own network: %v", h.engine.networks[previewNet].members)
	}
}

func TestAPreviewRouteSetsNoindexAndAnAppsDoesNot(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	preview := previewOf(t, "p1")
	h.rollout(preview, "dep-2")

	route := h.previewRoute(preview)
	host := "pv-" + previewLabelText + "-abc.apps.example.com"
	if !strings.Contains(route, host) || !strings.Contains(route, `header >X-Robots-Tag "noindex, nofollow"`) {
		t.Fatalf("the preview's route lacks its own host or noindex:\n%s", route)
	}
	if strings.Contains(h.route(), "X-Robots-Tag") {
		t.Fatalf("an ordinary app's route carries noindex:\n%s", h.route())
	}
}

func TestDeletingAPreviewRemovesItsContainerRouteAndNetworkButNotTheProjects(t *testing.T) {
	h := newHarness(t, nil)
	ctx := context.Background()
	h.rollout(freeApp(), "dep-1")
	preview := previewOf(t, "p1")
	h.rollout(preview, "dep-2")
	if h.engine.networks[previewNet] == nil {
		t.Fatal("the preview has no network of its own to remove")
	}
	if err := h.rt.DeleteAppWorkload(ctx, testDB, preview.ID, 0); err != nil {
		t.Fatal(err)
	}
	if left := h.engine.appContainers(preview.ID); len(left) != 0 {
		t.Fatalf("preview containers left: %+v", left)
	}
	if route := h.previewRoute(preview); route != "" {
		t.Fatalf("the preview is still routed:\n%s", route)
	}
	if _, left := h.engine.networks[previewNet]; left {
		t.Fatal("the preview's network outlived its last preview")
	}
	if _, kept := h.engine.networks[testNet]; !kept || len(h.engine.appContainers("app-01")) != 1 {
		t.Fatal("removing a preview touched the project's own app or network")
	}
	if slices.Contains(h.engine.containers["edge01"].networks, previewNet) {
		t.Fatal("the edge is still configured on the removed network")
	}
}

func TestAPreviewNetworkStaysWhileAnotherPreviewRuns(t *testing.T) {
	h := newHarness(t, nil)
	first, second := previewOf(t, "p1"), previewOf(t, "p2")
	second.Name = "pv-bcdefghijklmnopqrstuvwxyz2"
	h.rollout(first, "dep-1")
	h.rollout(second, "dep-2")
	if err := h.rt.DeleteAppWorkload(context.Background(), testDB, first.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, kept := h.engine.networks[previewNet]; !kept || len(h.engine.appContainers(second.ID)) != 1 {
		t.Fatal("removing one preview took the other's network")
	}
}

func TestTearingDownAProjectRemovesItsPreviewNetwork(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	h.rollout(previewOf(t, "p1"), "dep-2")
	if h.engine.networks[previewNet] == nil {
		t.Fatal("the preview has no network of its own to remove")
	}
	if err := h.rt.TeardownProject(context.Background(), testProject, testDB); err != nil {
		t.Fatal(err)
	}
	for name := range h.engine.networks {
		if strings.HasPrefix(name, "excalibase-net-") {
			t.Fatalf("network %s left after the project was torn down", name)
		}
	}
}

// A removal that stopped after the containers went leaves a network with no preview: the next pass takes it.
func TestReconcileRemovesAPreviewNetworkNoPreviewUses(t *testing.T) {
	h := newHarness(t, nil)
	ctx := context.Background()
	h.rollout(freeApp(), "dep-1")
	preview := previewOf(t, "p1")
	h.rollout(preview, "dep-2")
	if h.engine.networks[previewNet] == nil {
		t.Fatal("the preview has no network of its own to leave behind")
	}
	if err := h.rt.removeRecord(testProject, preview.ID); err != nil {
		t.Fatal(err)
	}
	for _, c := range h.engine.appContainers(preview.ID) {
		if err := h.rt.remove(ctx, c.id); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.rt.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if _, left := h.engine.networks[previewNet]; left {
		t.Fatal("an empty preview network was kept")
	}
}

// The edge is recreated by an upgrade and comes back on no network: the pass puts it back beside every live preview.
func TestReconcileBringsTheEdgeBackToALivePreview(t *testing.T) {
	h := newHarness(t, nil)
	ctx := context.Background()
	h.rollout(previewOf(t, "p1"), "dep-1")
	if err := h.engine.NetworkDisconnect(ctx, previewNet, "edge01", true); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(h.engine.networks[previewNet].members, "edge01") {
		t.Fatalf("the edge is not back on the preview's network: %v", h.engine.networks[previewNet].members)
	}
}

func TestAResizedPreviewStaysOnItsOwnNetwork(t *testing.T) {
	h := newHarness(t, nil)
	ctx := context.Background()
	preview := previewOf(t, "p1")
	h.rollout(preview, "dep-1")
	if err := h.rt.PauseAppWorkload(ctx, testDB, preview.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.ResumeAppWorkload(ctx, testDB, preview.ID, preview.Name, domain.Standard, time.Second); err != nil {
		t.Fatal(err)
	}
	c := h.engine.appContainers(preview.ID)[0]
	if got := string(c.host.NetworkMode); got != previewNet || c.config.Labels[labelPreview] != "true" {
		t.Fatalf("the resumed preview runs on %q, labels %v", got, c.config.Labels)
	}
	if _, made := h.engine.networks[testNet]; made {
		t.Fatal("a resumed preview made the project's network")
	}
}

// A preview does not keep the project's network: it is not on it.
func TestAProjectNetworkGoesWithItsLastAppEvenWhileAPreviewRuns(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	preview := previewOf(t, "p1")
	h.rollout(preview, "dep-2")
	if err := h.rt.DeleteAppWorkload(context.Background(), testDB, "app-01", 0); err != nil {
		t.Fatal(err)
	}
	if _, kept := h.engine.networks[testNet]; kept {
		t.Fatal("a preview kept the project's network")
	}
	if _, kept := h.engine.networks[previewNet]; !kept || len(h.engine.appContainers(preview.ID)) != 1 {
		t.Fatal("deleting the app took its preview's network")
	}
}
