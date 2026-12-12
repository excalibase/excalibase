package main

import (
	"context"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-839: the guard and the digest pin are wired at boot, and the guard starts only where it can run (config.TestPlatformCapabilities).
func TestCrashGuard_StartedAtBootAndPinFlagsHandedToDeploys(t *testing.T) {
	body, err := readWiringSource()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"startCrashGuard(cfg, sqlStore, store, k8sClient, deps)", "appDeploySvc.SetFeatureFlags(cfg.Features())"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("the wiring source never calls %s", want)
		}
	}
}

func TestCrashGuard_NoGuardWithoutAKubernetesClient(t *testing.T) {
	cfg := config.AppConfig{AppHostingEnabled: true}
	deploys := service.NewAppDeployService(nil, nil, k8s.NewMockClient(), fakestore.NewInstances(), nil, k8s.AppRenderOptions{})
	// A mock client reads no pods, so nothing is started and a stop function still comes back.
	stop := newCrashGuardStarter(cfg, crashGuardDeps{kube: k8s.NewMockClient(), deploys: deploys})
	if stop == nil {
		t.Fatal("a stop function is always returned")
	}
	stop()
}

func TestCrashGuard_ProtectsThePlatformsOwnNamespaces(t *testing.T) {
	cfg := config.AppConfig{PodNamespace: "excalibase-platform", EdgeNamespace: "edge"}
	got := crashGuardProtectedNamespaces(cfg)
	for _, want := range []string{"excalibase-platform", "edge", "kube-system", "default"} {
		found := false
		for _, namespace := range got {
			found = found || namespace == want
		}
		if !found {
			t.Errorf("%s is not protected: %v", want, got)
		}
	}
}

type noMembers struct{}

func (noMembers) ListOrgMembers(context.Context, string) ([]*domain.OrgMember, error) {
	return nil, nil
}

type liveSender struct{}

func (liveSender) Send(context.Context, email.Message) (string, error) { return "id", nil }

func TestCrashStopNotifier_NeedsAConfiguredSenderAndMembers(t *testing.T) {
	cfg := config.AppConfig{}
	if crashStopNotifier(cfg, email.NewNoopSender(), noMembers{}) != nil {
		t.Error("a no-op sender must leave the owners unmailed")
	}
	if crashStopNotifier(cfg, liveSender{}, nil) != nil {
		t.Error("no member source, no mail")
	}
	if crashStopNotifier(cfg, liveSender{}, noMembers{}) == nil {
		t.Error("a configured sender must mail")
	}
}
