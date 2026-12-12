package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/sharedvars"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func TestAppEnvResolver_ResolveSharedReadsTheProjectsOwnVariable(t *testing.T) {
	vault := newFakeVault()
	vault.data[sharedvars.Prefix(resolverProject)+"STRIPE_KEY"] = map[string]string{"value": "sk_shared"}
	vault.data[sharedvars.Prefix("proj-other")+"STRIPE_KEY"] = map[string]string{"value": "someone-elses"}
	resolver := NewAppEnvResolver(vault, fakestore.NewInstances())

	got, err := resolver.ResolveShared(resolverProject, "STRIPE_KEY")
	if err != nil || got != "sk_shared" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestAppEnvResolver_ResolveSharedUnknownNameIsTheNamedError(t *testing.T) {
	resolver := NewAppEnvResolver(newFakeVault(), fakestore.NewInstances())
	if _, err := resolver.ResolveShared(resolverProject, "MISSING"); !errors.Is(err, apphost.ErrSharedVariableUnknown) {
		t.Fatalf("err = %v, want apphost.ErrSharedVariableUnknown", err)
	}
}

func TestAppEnvResolver_ResolveSharedNeverEchoesVaultDetail(t *testing.T) {
	vault := newFakeVault()
	failing := &failingGetVault{fakeVault: vault, err: errors.New("dial tcp 10.1.2.3:8200: refused")}
	resolver := NewAppEnvResolver(failing, fakestore.NewInstances())
	_, err := resolver.ResolveShared(resolverProject, "K")
	if err == nil || errors.Is(err, apphost.ErrSharedVariableUnknown) || strings.Contains(err.Error(), "10.1.2.3") {
		t.Fatalf("err = %v: a vault failure is its own error and carries no address", err)
	}
}

func TestAppEnvResolver_ResolveSharedWithNoVaultFails(t *testing.T) {
	resolver := NewAppEnvResolver(nil, fakestore.NewInstances())
	if _, err := resolver.ResolveShared(resolverProject, "K"); err == nil || errors.Is(err, apphost.ErrSharedVariableUnknown) {
		t.Fatalf("err = %v", err)
	}
}

type failingGetVault struct {
	*fakeVault
	err error
}

func (f *failingGetVault) Get(string) (map[string]string, error) { return nil, f.err }

// A deploy that names a shared variable the project does not have fails, says which, and applies nothing.
func TestDeployApp_FailsNamingAnUnknownSharedVariable(t *testing.T) {
	app := sampleDeployApp()
	value := "token-${{ shared.MISSING_KEY }}"
	app.Env = []apphost.EnvVar{{Name: "API_TOKEN", Kind: apphost.KindLiteral, Value: &value}}
	svc, _, kube := newDeployTestService(t, app)
	svc.resolver = NewAppEnvResolver(newFakeVault(), fakestore.NewInstances())

	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	if deploy.Status != apphost.DeployStatusFailed {
		t.Fatalf("status = %q, want failed", deploy.Status)
	}
	for _, want := range []string{`"API_TOKEN"`, `"MISSING_KEY"`} {
		if !strings.Contains(deploy.FailureReason, want) {
			t.Errorf("the reason does not name %s: %s", want, deploy.FailureReason)
		}
	}
	if len(kube.AppWorkloads) != 0 {
		t.Error("a deploy with an unresolved reference applied a workload")
	}
}
