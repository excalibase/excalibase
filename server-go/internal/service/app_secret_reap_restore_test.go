package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// removeSecretVar is the PATCH that drops API_KEY, through the store the server runs with.
func removeSecretVar(t *testing.T, store apphost.Store, app *apphost.App) {
	t.Helper()
	current, err := store.Get(app.ProjectID, app.ID)
	if err != nil || current == nil {
		t.Fatalf("read the app: %v", err)
	}
	next := *current
	next.Env = nil
	for _, v := range current.Env {
		if v.Name != "API_KEY" {
			next.Env = append(next.Env, v)
		}
	}
	if err := store.Update(&next, current.Version); err != nil {
		t.Fatalf("PATCH: %v", err)
	}
}

// EXC-1105: a secret variable removed by a PATCH is still in the deploy that serves, and a failed
// deploy restores that deploy from its frozen config: the restore must still find the value.
func TestRemovedSecretVarStillRestoresAfterAFailedDeploy(t *testing.T) {
	svc, deploys, kube, vault, app := envDeployFixture(t)
	ctx := context.Background()
	first, err := svc.DeployApp(ctx, app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, first.ID, apphost.DeployStatusSucceeded)

	removeSecretVar(t, apphost.ReapingSecrets(svc.apps, vault, deploys), app)

	key := rolloutKey(app, testDeployNamespace)
	kube.AppRolloutErr[key] = fmt.Errorf("%w: CrashLoopBackOff", k8s.ErrAppRollout)
	kube.AppAvailable[key] = 1
	second, err := svc.DeployApp(ctx, app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, second.ID, apphost.DeployStatusFailed)

	if len(kube.RollBacks) != 1 || kube.RollBacks[0] == nil {
		t.Fatalf("the serving deploy must be restored, rollbacks %v", kube.RollBacks)
	}
	if got := string(kube.RollBacks[0].EnvSecret.Data["API_KEY"]); got != envTestSecretValue {
		t.Fatalf("the restore lost the secret: API_KEY = %q", got)
	}
	if got := reportOf(t, deploys, second.ID).Rollback; got == nil || got.Outcome == apphost.RollbackFailed {
		t.Fatalf("rollback %+v", got)
	}
}

// Once a deploy without the secret succeeds, nothing restores the old one: the entry goes.
func TestRemovedSecretVarLeavesTheVaultWhenTheNextDeploySucceeds(t *testing.T) {
	svc, deploys, _, vault, app := envDeployFixture(t)
	svc.SetSecretSweeper(apphost.NewSecretReaper(vault, deploys, svc.apps))
	ctx := context.Background()
	first, err := svc.DeployApp(ctx, app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, first.ID, apphost.DeployStatusSucceeded)
	path := apphost.AppSecretRef(app.ProjectID, app.ID, "API_KEY").Path

	removeSecretVar(t, apphost.ReapingSecrets(svc.apps, vault, deploys), app)
	if _, kept := vault.data[path]; !kept {
		t.Fatal("the serving deploy still names the secret: the PATCH must not delete it")
	}
	second, err := svc.DeployApp(ctx, app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, second.ID, apphost.DeployStatusSucceeded)
	if _, kept := vault.data[path]; kept {
		t.Fatal("no kept deploy names the secret any more: its vault entry must be gone")
	}
}
