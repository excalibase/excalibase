package sites_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/cfworkers"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/sites"
	"github.com/excalibase/provisioning-poc/internal/testutil/sitestest"
)

type sharedFake struct {
	values map[string]string
	asked  []string
}

func (f *sharedFake) ResolveShared(projectID, name string) (string, error) {
	f.asked = append(f.asked, projectID+"/"+name)
	value, held := f.values[name]
	if !held {
		return "", apphost.ErrSharedVariableUnknown
	}
	return value, nil
}

func newSharedHarness(t *testing.T, shared sites.SharedReader) *serviceHarness {
	t.Helper()
	store, publisher, origins := sitestest.NewMemoryStore(), sitestest.NewPublisher(), sitestest.NewOrigins()
	options := serverOptions(t, features.NewStatic(features.SitesServer), store)
	options.Shared = shared
	service, err := sites.NewService(store, publisher, origins, options)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return &serviceHarness{service: service, store: store, publisher: publisher, origins: origins}
}

func bindingOf(version cfworkers.ScriptVersion, name string) (cfworkers.Binding, int) {
	var found cfworkers.Binding
	count := 0
	for _, binding := range version.Bindings {
		if binding.Name == name {
			found = binding
			count++
		}
	}
	return found, count
}

func TestASharedReferenceIsBoundAsSecretTextAndTheDeployKeepsTheReference(t *testing.T) {
	shared := &sharedFake{values: map[string]string{"STRIPE": "sk_live_1"}}
	h := newSharedHarness(t, shared)
	ctx := context.Background()
	site := h.createServerSite(t, "ssr")
	if err := h.service.SetRuntimeVars(ctx, testProject, site.ID, map[string]string{"KEY": "pre-${{ shared.STRIPE }}", "MODE": "a"}); err != nil {
		t.Fatalf("SetRuntimeVars: %v", err)
	}
	deploy, err := h.deploy(t, site, sitestest.ServerDist(t, "export default 1"))
	if err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	version := h.publisher.Versions[sites.ScriptName(site)]
	if binding, n := bindingOf(version, "KEY"); n != 1 || binding.Type != cfworkers.BindingSecretText || binding.Text != "pre-sk_live_1" {
		t.Fatalf("KEY = %+v bound %d times", binding, n)
	}
	if binding, _ := bindingOf(version, "MODE"); binding.Type != cfworkers.BindingPlainText || binding.Text != "a" {
		t.Fatalf("a plain variable = %+v", binding)
	}
	if got := deploy.Server.RuntimeVars["KEY"]; got != "pre-${{ shared.STRIPE }}" {
		t.Fatalf("the deploy row holds %q, want the reference text", got)
	}
	if strings.Contains(h.storedDeploys(t, site), "sk_live_1") {
		t.Fatal("the shared value was copied into a deploy row")
	}
}

func TestAnUnknownSharedNameFailsThePublishNamingBoth(t *testing.T) {
	h := newSharedHarness(t, &sharedFake{values: map[string]string{}})
	site := h.createServerSite(t, "ssr")
	if err := h.service.SetRuntimeVars(context.Background(), testProject, site.ID, map[string]string{"API_KEY": "${{ shared.MISSING }}"}); err != nil {
		t.Fatal(err)
	}
	_, err := h.deploy(t, site, sitestest.ServerDist(t, "export default 1"))
	if err == nil || !strings.Contains(err.Error(), "API_KEY") || !strings.Contains(err.Error(), "MISSING") {
		t.Fatalf("error = %v, want one naming API_KEY and MISSING", err)
	}
	if _, live := h.publisher.Versions[sites.ScriptName(site)]; live {
		t.Fatal("a deploy with an unresolved reference was published")
	}
}

func TestARollbackResolvesAgainFromTheStoredReference(t *testing.T) {
	shared := &sharedFake{values: map[string]string{"TOKEN": "old"}}
	h := newSharedHarness(t, shared)
	ctx := context.Background()
	site := h.createServerSite(t, "ssr")
	if err := h.service.SetRuntimeVars(ctx, testProject, site.ID, map[string]string{"T": "${{ shared.TOKEN }}"}); err != nil {
		t.Fatal(err)
	}
	first, err := h.deploy(t, site, sitestest.ServerDist(t, "export default 'v1'"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.deploy(t, site, sitestest.ServerDist(t, "export default 'v2'")); err != nil {
		t.Fatal(err)
	}
	shared.values["TOKEN"] = "rotated"
	if _, err := h.service.Rollback(ctx, testProject, site.ID, first.ID); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if binding, _ := bindingOf(h.publisher.Versions[sites.ScriptName(site)], "T"); binding.Text != "rotated" || binding.Type != cfworkers.BindingSecretText {
		t.Fatalf("T after rollback = %+v, want the rotated value", binding)
	}
}

func TestAReferenceWithNoSharedStoreFailsClosed(t *testing.T) {
	h := newSharedHarness(t, nil)
	site := h.createServerSite(t, "ssr")
	if err := h.service.SetRuntimeVars(context.Background(), testProject, site.ID, map[string]string{"K": "${{ shared.X }}"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.deploy(t, site, sitestest.ServerDist(t, "export default 1")); err == nil {
		t.Fatal("a reference was published on an install with no shared variables")
	}
}

func TestAMalformedReferenceIsRefusedWhenSet(t *testing.T) {
	h := newSharedHarness(t, &sharedFake{})
	site := h.createServerSite(t, "ssr")
	for _, value := range []string{"${{ shared.X", "${{ shared.1bad }}", "${{ shared. }}"} {
		err := h.service.SetRuntimeVar(context.Background(), testProject, site.ID, "K", value)
		var input *sites.InputError
		if !errors.As(err, &input) {
			t.Errorf("%q: error = %v, want an input error", value, err)
		}
	}
	if err := h.service.SetRuntimeVar(context.Background(), testProject, site.ID, "K", "${{ secrets.X }}"); err != nil {
		t.Errorf("another template is kept as written: %v", err)
	}
}

func (h *serviceHarness) storedDeploys(t *testing.T, _ *sites.Site) string {
	t.Helper()
	raw, err := json.Marshal(h.store.Deploys)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
