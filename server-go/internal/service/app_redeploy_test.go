package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// The sentence Studio shows before a redeploy: plain variables come back as they were at that deploy,
// secret variables are read at render time and so carry their current value.
func TestRedeployRestoresPlainVariablesAndNotSecrets(t *testing.T) {
	svc, deploys, kube, vault, app := envDeployFixture(t)
	ctx := context.Background()
	plain := func(value string) apphost.EnvVar {
		return apphost.EnvVar{Name: "LOG_LEVEL", Kind: apphost.KindLiteral, Value: &value}
	}
	secrets := app.Env
	app.Env = append([]apphost.EnvVar{plain("info")}, secrets...)
	first, err := svc.DeployApp(ctx, app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, first.ID, apphost.DeployStatusSucceeded)

	current, err := svc.apps.Get(app.ProjectID, app.ID)
	if err != nil || current == nil {
		t.Fatalf("read the app: %v", err)
	}
	next := *current
	next.Env = append([]apphost.EnvVar{plain("debug")}, secrets...)
	if err := svc.apps.Update(&next, current.Version); err != nil {
		t.Fatalf("change the plain variable: %v", err)
	}
	ref := apphost.AppSecretRef(app.ProjectID, app.ID, "API_KEY")
	vault.data[ref.Path] = map[string]string{ref.Key: "rotated-value"}

	again, err := svc.RedeployApp(ctx, app.ProjectID, app.ID, first.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, again.ID, apphost.DeployStatusSucceeded)

	workload := kube.AppWorkloads[rolloutKey(app, testDeployNamespace)]
	var level string
	for _, v := range workload.Deployment.Spec.Template.Spec.Containers[0].Env {
		if v.Name == "LOG_LEVEL" {
			level = v.Value
		}
	}
	if level != "info" {
		t.Errorf("plain variable after the redeploy = %q, want the value of that deploy %q", level, "info")
	}
	if got := string(workload.EnvSecret.Data["API_KEY"]); got != "rotated-value" {
		t.Errorf("secret after the redeploy = %q, want the current value", got)
	}
}
