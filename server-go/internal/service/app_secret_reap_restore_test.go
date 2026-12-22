package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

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

	removeSecretVar(t, apphost.ReapingSecrets(svc.apps, vault, deploys, newMemReapMarks()), app)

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
	clock := time.Now()
	marks := newMemReapMarks()
	reaper := apphost.NewSecretReaper(vault, marks, deploys, svc.apps).WithClock(func() time.Time { return clock }, func(time.Duration, func()) {})
	svc.SetSecretSweeper(reaper)
	ctx := context.Background()
	first, err := svc.DeployApp(ctx, app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, first.ID, apphost.DeployStatusSucceeded)
	path := apphost.AppSecretRef(app.ProjectID, app.ID, "API_KEY").Path

	removeSecretVar(t, apphost.ReapingSecrets(svc.apps, vault, deploys, marks), app)
	if _, kept := vault.data[path]; !kept {
		t.Fatal("the serving deploy still names the secret: the PATCH must not delete it")
	}
	second, err := svc.DeployApp(ctx, app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, second.ID, apphost.DeployStatusSucceeded)
	if _, kept := vault.data[path]; !kept {
		t.Fatal("the entry must wait out its grace first")
	}
	clock = clock.Add(apphost.ReapGrace + time.Second)
	reaper.SweepApp(app.ProjectID, app.ID)
	if _, kept := vault.data[path]; kept {
		t.Fatal("no kept deploy names the secret any more: its vault entry must be gone")
	}
}

type sweepRecorder struct{ swept []string }

func (r *sweepRecorder) SweepApp(projectID, appID string) {
	r.swept = append(r.swept, projectID+"/"+appID)
}

// A blue-green deploy keeps the old version's secrets while its standby is open; the sweep that ends the
// standby is where they are released.
func TestRetiringAStandbySweepsTheSecretsOfThatProjectsApps(t *testing.T) {
	svc, _, _, app := blueGreenService(t, true, nil)
	secondDeploy(t, svc, app)
	recorder := &sweepRecorder{}
	svc.SetSecretSweeper(recorder)
	if got := svc.RetireExpiredStandbys(context.Background(), time.Now().Add(26*time.Hour)); got != 1 {
		t.Fatalf("retired %d, want 1", got)
	}
	if want := app.ProjectID + "/" + app.ID; len(recorder.swept) != 1 || recorder.swept[0] != want {
		t.Fatalf("swept %v, want [%s]", recorder.swept, want)
	}
	recorder.swept = nil
	svc.RetireExpiredStandbys(context.Background(), time.Now().Add(27*time.Hour))
	if len(recorder.swept) != 0 {
		t.Fatalf("nothing was retired, nothing to sweep: %v", recorder.swept)
	}
}

// A redeploy of an older deploy whose secret was reaped is refused with the variable named, before a deploy
// is recorded or the cluster is touched.
func TestRedeployOfAnOlderDeployWhoseSecretIsGoneIsRefusedBeforeTheCluster(t *testing.T) {
	svc, deploys, kube, vault, app := envDeployFixture(t)
	ctx := context.Background()
	first, err := svc.DeployApp(ctx, app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, first.ID, apphost.DeployStatusSucceeded)
	removeSecretVar(t, svc.apps, app)
	second, err := svc.DeployApp(ctx, app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, second.ID, apphost.DeployStatusSucceeded)
	delete(vault.data, apphost.AppSecretRef(app.ProjectID, app.ID, "API_KEY").Path) // reaped
	before, calls := len(deploys.deploys), len(kube.Calls)

	_, err = svc.RedeployApp(ctx, app.ProjectID, app.ID, first.ID, "dev-1")

	if err == nil {
		t.Fatal("the redeploy must be refused: its secret value is gone")
	}
	if !strings.Contains(err.Error(), "API_KEY") || strings.Contains(strings.ToLower(err.Error()), "vault") {
		t.Fatalf("the refusal must name the variable and no internals: %q", err)
	}
	if !errors.Is(err, ErrRollbackImageRemoved) {
		t.Errorf("the refusal must reach the customer as the same 422 the image refusal gets: %v", err)
	}
	if len(deploys.deploys) != before || len(kube.Calls) != calls {
		t.Fatalf("a refused redeploy recorded a deploy or touched the cluster: deploys %d->%d, calls %d->%d", before, len(deploys.deploys), calls, len(kube.Calls))
	}
}

// memReapMarks is the reaper's marks in memory; the platform keeps them in its own table.
type memReapMarks struct{ m map[string]apphost.ReapMark }

func newMemReapMarks() *memReapMarks { return &memReapMarks{m: map[string]apphost.ReapMark{}} }

func (k *memReapMarks) Get(_, _, path string) (*apphost.ReapMark, error) {
	if mark, ok := k.m[path]; ok {
		return &mark, nil
	}
	return nil, nil
}
func (k *memReapMarks) Put(_, _, path string, mark apphost.ReapMark) error {
	k.m[path] = mark
	return nil
}
func (k *memReapMarks) Delete(_, _, path string) error { delete(k.m, path); return nil }
