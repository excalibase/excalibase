//go:build integration

package handler

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	pgtest "github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

const secondSuspendedApp = "susp-app-b"

// copyCluster counts the copies of each app the way Kubernetes would: an applied workload runs
// its replicas, a pause or a withdrawal of the project scales them to none.
type copyCluster struct {
	// missing are apps without a workload, as one that was created and never deployed .
	missing map[string]bool
	*k8s.MockClient
	mu     sync.Mutex
	copies map[string]int32
	// hold keeps every rollout rolling until release is closed.
	rolling chan struct{}
	release chan struct{}
	// hangPause, when set, runs inside the cluster's pause before it answers.
	hangPause func()
	// onResume runs once, while an app is being started.
	onResume func()
	// onRestart runs once, while the function runtime is being started.
	onRestart func()
}

func (c *copyCluster) set(name string, copies int32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.copies[name] = copies
}

func (c *copyCluster) running() int32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	total := int32(0)
	for _, copies := range c.copies {
		total += copies
	}
	return total
}

var copyNames = map[string]string{suspendedApp: "web", secondSuspendedApp: "api"}

func (c *copyCluster) ApplyAppWorkload(ctx context.Context, namespace string, workload *k8s.AppWorkload) error {
	if err := c.MockClient.ApplyAppWorkload(ctx, namespace, workload); err != nil {
		return err
	}
	c.set(workload.Deployment.Name, *workload.Deployment.Spec.Replicas)
	return nil
}

func (c *copyCluster) ApplyAppSlot(ctx context.Context, namespace string, workload *k8s.AppWorkload) error {
	if err := c.MockClient.ApplyAppSlot(ctx, namespace, workload); err != nil {
		return err
	}
	c.set(workload.Deployment.Name, *workload.Deployment.Spec.Replicas)
	return nil
}

func (c *copyCluster) PauseAppWorkload(ctx context.Context, namespace, appID string) error {
	if c.missing[appID] {
		return k8s.ErrAppNotDeployed
	}
	if c.hangPause != nil {
		c.hangPause()
	}
	if err := c.MockClient.PauseAppWorkload(ctx, namespace, appID); err != nil {
		return err
	}
	// Every Deployment of the app, the one in the second slot too.
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, slot := range []k8s.AppSlot{k8s.SlotBlue, k8s.SlotGreen} {
		delete(c.copies, k8s.AppSlotDeploymentName(copyNames[appID], slot))
	}
	return nil
}

func (c *copyCluster) WithdrawProjectWorkloads(ctx context.Context, namespace string, opts k8s.WithdrawOptions) error {
	if err := c.MockClient.WithdrawProjectWorkloads(ctx, namespace, opts); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.copies)
	return nil
}

func (c *copyCluster) DiscardAppSlot(ctx context.Context, namespace, appName, appID string, slot k8s.AppSlot) error {
	if err := c.MockClient.DiscardAppSlot(ctx, namespace, appName, appID, slot); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.copies, k8s.AppSlotDeploymentName(appName, slot))
	return nil
}

// hookClaimer runs a hook once, just before an operation of that kind takes an app's lease:
// the moment after its first checks and before it can change anything.
type hookClaimer struct {
	inner service.ProjectOperationClaimer
	mu    sync.Mutex
	hooks map[service.ProjectOperation]func()
}

func (h *hookClaimer) before(op service.ProjectOperation, hook func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hooks[op] = hook
}

func (h *hookClaimer) Claim(ctx context.Context, key string, op service.ProjectOperation) (func(), bool, error) {
	h.mu.Lock()
	hook := h.hooks[op]
	delete(h.hooks, op)
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	return h.inner.Claim(ctx, key, op)
}

// suspendDeployFixture is the admin console's suspension over the real deploy service and a
// real Postgres, wired as cmd/server wires it. alice owns the org and is not yet suspended.
type suspendDeployFixture struct {
	t           *testing.T
	store       *pgstore.Store
	dsn         string
	apps        *apphost.PostgresAppStore
	history     *apphost.PostgresDeployStore
	cluster     *copyCluster
	claims      *hookClaimer
	deploys     *service.AppDeployService
	suspensions *adminconsole.SuspensionService
}

func newSuspendDeployFixture(t *testing.T) *suspendDeployFixture {
	t.Helper()
	store, dsn := pgtest.NewWithURL(t)
	suspendedSeed(t, store)
	for _, statement := range []string{`DELETE FROM abuse_suspensions`, `UPDATE users SET active = true`} {
		if _, err := store.DB().Exec(statement); err != nil {
			t.Fatalf("lift the seeded suspension: %v", err)
		}
	}
	mock := k8s.NewMockClient()
	mock.Capacity = k8s.ClusterCapacity{AllocatableCPUMilli: 64000, AllocatableMemBytes: 256 << 30,
		Nodes: []k8s.NodeCapacity{{Name: "n1", AllocatableCPUMilli: 64000, AllocatableMemBytes: 256 << 30}}}
	mock.PausedReplicas = 1
	f := &suspendDeployFixture{t: t, store: store, dsn: dsn,
		apps:    apphost.NewPostgresAppStore(store.DB()),
		history: apphost.NewPostgresDeployStore(store.DB()),
		cluster: &copyCluster{MockClient: mock, copies: map[string]int32{}, rolling: make(chan struct{}, 8), release: make(chan struct{})},
		claims:  &hookClaimer{inner: service.NewInProcessOperationClaimer(), hooks: map[service.ProjectOperation]func(){}},
	}
	mock.AppRolloutFunc = func(ctx context.Context, _, _, _ string, _ time.Duration) error {
		f.cluster.rolling <- struct{}{}
		select {
		case <-f.cluster.release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.deploys = f.newService()
	console := pgstore.NewAdminConsole(store.DB())
	guard := orgguard.New(store, console.OwnerSuspendedOrgs).WithSuspendedUsers(console.SuspendedUsers)
	f.suspensions = adminconsole.NewSuspensionService(console, f.deploys, store)
	f.suspensions.AddServingSteps(service.NewSuspendedWorkloads(f.deploys, store, guard))
	return f
}

// newService is the deploy service as a process starts it; a second one is a restart.
func (f *suspendDeployFixture) newService() *service.AppDeployService {
	prov := service.NewProvisioningService(f.store, provisioner.NewFactory(), nil)
	prov.SetTierStore(f.store)
	deploys := service.NewAppDeployService(f.apps, f.history, f.cluster, f.store, nil, k8s.AppRenderOptions{TmpPercent: 25,
		RuntimeClass: "gvisor", Route: k8s.AppRouteOptions{Domain: "apps.example.com", IngressClass: "haproxy", IngressFromNamespace: "haproxy-controller"}})
	deploys.SetPlanTiers(service.NewOrgPlanTiers(f.store, f.store))
	deploys.SetNamespaceQuotaTiers(prov)
	deploys.SetOperationClaimer(f.claims)
	deploys.SetImageResolver(&fixedDigest{})
	console := pgstore.NewAdminConsole(f.store.DB())
	deploys.SetOrgGuard(orgguard.New(f.store, console.OwnerSuspendedOrgs).WithSuspendedUsers(console.SuspendedUsers))
	return deploys
}

func (f *suspendDeployFixture) addSecondApp() {
	f.t.Helper()
	app := &apphost.App{ID: secondSuspendedApp, ProjectID: suspendedProject, Name: "api", Image: "ghcr.io/acme/api:v1",
		Env: []apphost.EnvVar{}, Port: 8080, Replicas: 1, Tier: domain.Free, Status: apphost.StatusStopped}
	if err := f.apps.Create(app, 5); err != nil {
		f.t.Fatalf("create the second app: %v", err)
	}
}

// deploy presses Deploy and returns once the new version is rolling out.
func (f *suspendDeployFixture) deploy(appID string) *apphost.Deploy {
	f.t.Helper()
	deploy, err := f.deploys.DeployApp(context.Background(), suspendedProject, appID, carolID)
	if err != nil {
		f.t.Fatalf("deploy %s: %v", appID, err)
	}
	if deploy.Status != apphost.DeployStatusRolling {
		f.t.Fatalf("deploy %s = %s (%s), want rolling", appID, deploy.Status, deploy.FailureReason)
	}
	f.waitRolling()
	return deploy
}

func (f *suspendDeployFixture) waitRolling() {
	f.t.Helper()
	select {
	case <-f.cluster.rolling:
	case <-time.After(10 * time.Second):
		f.t.Fatal("the rollout was never watched")
	}
}

func (f *suspendDeployFixture) suspend() *adminconsole.Result {
	f.t.Helper()
	result, err := f.suspensions.Suspend(context.Background(), adminconsole.Actor{ID: platformAdminID}, testAliceID,
		adminconsole.Reason{Text: "abuse", Code: adminconsole.ReasonSpamOrPhishing})
	if err != nil {
		f.t.Fatalf("suspend: %v", err)
	}
	return result
}

// finishRollouts lets every held rollout end and waits until no deploy is left unfinished.
func (f *suspendDeployFixture) finishRollouts() {
	f.t.Helper()
	close(f.cluster.release)
	f.waitFor("every deploy to end", func() bool {
		unfinished, err := f.history.ListUnfinished()
		return err == nil && len(unfinished) == 0
	})
}

func (f *suspendDeployFixture) waitFor(what string, done func() bool) {
	f.t.Helper()
	for deadline := time.Now().Add(time.Minute); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			f.t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func (f *suspendDeployFixture) app(appID string) *apphost.App {
	f.t.Helper()
	app, err := f.apps.Get(suspendedProject, appID)
	if err != nil || app == nil {
		f.t.Fatalf("read app %s: %v", appID, err)
	}
	return app
}

func (f *suspendDeployFixture) deployStatus(appID, deployID string) string {
	f.t.Helper()
	deploy, err := f.history.Get(suspendedProject, appID, deployID)
	if err != nil || deploy == nil {
		f.t.Fatalf("read deploy %s: %v", deployID, err)
	}
	return deploy.Status
}

// wantNothingRuns is the promise of a suspension: no app reads ACTIVE and no copy runs.
func (f *suspendDeployFixture) wantNothingRuns(appIDs ...string) {
	f.t.Helper()
	for _, appID := range appIDs {
		if got := f.app(appID).Status; got != apphost.StatusStopped {
			f.t.Errorf("app %s = %s after the suspension, want %s", appID, got, apphost.StatusStopped)
		}
	}
	if got := f.cluster.running(); got != 0 {
		f.t.Errorf("%d copies run after the suspension, want 0", got)
	}
}

func (f *suspendDeployFixture) recordedToRestart() int {
	f.t.Helper()
	var count int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM abuse_suspension_apps`).Scan(&count); err != nil {
		f.t.Fatal(err)
	}
	return count
}

func TestSuspend_APausedAppWhoseDeployRollsEndsStopped(t *testing.T) {
	f := newSuspendDeployFixture(t)
	f.addSecondApp()
	first, second := f.deploy(suspendedApp), f.deploy(secondSuspendedApp)

	result := f.suspend()
	f.finishRollouts()

	f.wantNothingRuns(suspendedApp, secondSuspendedApp)
	for appID, deployID := range map[string]string{suspendedApp: first.ID, secondSuspendedApp: second.ID} {
		if got := f.deployStatus(appID, deployID); got != apphost.DeployStatusSuperseded {
			t.Errorf("deploy of %s = %s, want %s", appID, got, apphost.DeployStatusSuperseded)
		}
	}
	if len(result.AppsFailed) != 0 || f.recordedToRestart() != 0 {
		t.Errorf("failed %v, recorded to restart %d: a paused app is neither", result.AppsFailed, f.recordedToRestart())
	}
	if _, err := f.suspensions.Unsuspend(context.Background(), adminconsole.Actor{ID: platformAdminID}, testAliceID, "appeal"); err != nil {
		t.Fatalf("unsuspend: %v", err)
	}
	f.wantNothingRuns(suspendedApp, secondSuspendedApp)
}

func TestSuspend_APausedAppsDeployOfNoCopiesIsEndedToo(t *testing.T) {
	f := newSuspendDeployFixture(t)
	if _, err := f.store.DB().Exec(`UPDATE apps SET doc = jsonb_set(doc, '{replicas}', '0') WHERE id = $1`, suspendedApp); err != nil {
		t.Fatal(err)
	}
	deploy := f.deploy(suspendedApp)

	f.suspend()
	f.finishRollouts()

	f.wantNothingRuns(suspendedApp)
	if got := f.deployStatus(suspendedApp, deploy.ID); got != apphost.DeployStatusSuperseded {
		t.Errorf("deploy = %s, want %s", got, apphost.DeployStatusSuperseded)
	}
}

// pauseAfterARun deploys the app with these settings, lets it serve and pauses it, as its owner would.
// Rollouts started after this are held again.
func (f *suspendDeployFixture) pauseAfterARun(settings string) {
	f.t.Helper()
	if _, err := f.store.DB().Exec(`UPDATE apps SET status = 'ACTIVE', doc = doc || $2::jsonb || '{"status": "ACTIVE"}' WHERE id = $1`,
		suspendedApp, settings); err != nil {
		f.t.Fatal(err)
	}
	f.deploy(suspendedApp)
	f.finishRollouts()
	f.cluster.release = make(chan struct{})
	if _, err := f.deploys.PauseApp(context.Background(), suspendedProject, suspendedApp); err != nil {
		f.t.Fatalf("pause: %v", err)
	}
}

// An app that was paused after it ran can still deploy beside its old version, in the second slot.
func TestSuspend_APausedAppsBlueGreenOrCanaryDeployEndsStopped(t *testing.T) {
	for name, settings := range map[string]string{
		"blue-green": `{"deployStrategy": "blue-green"}`,
		"canary":     `{"deployStrategy": "canary", "canaryPercent": 50}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newSuspendDeployFixture(t)
			f.pauseAfterARun(settings)
			deploy, err := f.deploys.DeployApp(context.Background(), suspendedProject, suspendedApp, carolID)
			if err != nil {
				t.Fatalf("deploy the paused app: %v", err)
			}
			f.waitRolling()
			if !slices.ContainsFunc(f.cluster.Calls, func(call string) bool { return call == "Slot:apply" }) {
				t.Fatalf("the deploy did not use the second slot: %v", f.cluster.Calls)
			}

			f.suspend()
			f.finishRollouts()

			f.wantNothingRuns(suspendedApp)
			if got := f.deployStatus(suspendedApp, deploy.ID); got != apphost.DeployStatusSuperseded {
				t.Errorf("deploy = %s, want %s", got, apphost.DeployStatusSuperseded)
			}
		})
	}
}

func TestSuspend_ADeployThatEndsAsTheAppIsStoppedLeavesItStopped(t *testing.T) {
	f := newSuspendDeployFixture(t)
	deploy := f.deploy(suspendedApp)
	f.claims.before(service.OperationPause, func() { f.finishRollouts() })

	f.suspend()

	f.wantNothingRuns(suspendedApp)
	if got := f.deployStatus(suspendedApp, deploy.ID); got != apphost.DeployStatusSucceeded {
		t.Errorf("deploy = %s, want it recorded as it ended", got)
	}
}

func TestSuspend_ADeployPressedJustBeforeItStartsNothing(t *testing.T) {
	f := newSuspendDeployFixture(t)
	close(f.cluster.release)
	f.claims.before(service.OperationDeploy, func() { f.suspend() })

	_, err := f.deploys.DeployApp(context.Background(), suspendedProject, suspendedApp, carolID)
	if !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Errorf("deploy = %v, want %v", err, orgguard.ErrOrgSuspended)
	}
	f.waitFor("every deploy to end", func() bool { u, e := f.history.ListUnfinished(); return e == nil && len(u) == 0 })
	f.wantNothingRuns(suspendedApp)
}

func TestSuspend_AResumePressedJustBeforeItStartsNothing(t *testing.T) {
	f := newSuspendDeployFixture(t)
	f.claims.before(service.OperationResume, func() { f.suspend() })

	_, err := f.deploys.ResumeApp(context.Background(), suspendedProject, suspendedApp, carolID)
	if !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Errorf("resume = %v, want %v", err, orgguard.ErrOrgSuspended)
	}
	f.wantNothingRuns(suspendedApp)
}

func TestSuspend_ASwitchBackPressedJustBeforeItIsRefused(t *testing.T) {
	f := newSuspendDeployFixture(t)
	f.claims.before(service.OperationDeploy, func() { f.suspend() })

	_, err := f.deploys.SwitchBackApp(context.Background(), suspendedProject, suspendedApp, "any", 1, apphost.DeployOrigin{Actor: carolID}, true)
	if !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Errorf("switch back = %v, want %v", err, orgguard.ErrOrgSuspended)
	}
	f.wantNothingRuns(suspendedApp)
}

func TestSuspend_ADeployPressedAfterItIsRefused(t *testing.T) {
	f := newSuspendDeployFixture(t)
	f.suspend()

	_, err := f.deploys.DeployApp(context.Background(), suspendedProject, suspendedApp, carolID)
	if !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("deploy = %v, want %v", err, orgguard.ErrOrgSuspended)
	}
	f.wantNothingRuns(suspendedApp)
}

func TestSuspend_APausedAppsPreDeployCommandEndsWithNothingStarted(t *testing.T) {
	f := newSuspendDeployFixture(t)
	if _, err := f.store.DB().Exec(`UPDATE apps SET doc = jsonb_set(doc, '{preDeployCommand}', '["migrate"]') WHERE id = $1`, suspendedApp); err != nil {
		t.Fatal(err)
	}
	started, finish := make(chan struct{}), make(chan struct{})
	f.cluster.PreDeployFunc = func(context.Context, string, *k8s.AppWorkload, time.Duration) (k8s.PreDeployResult, error) {
		close(started)
		<-finish
		return k8s.PreDeployResult{}, nil
	}
	close(f.cluster.release)
	deploy, err := f.deploys.DeployApp(context.Background(), suspendedProject, suspendedApp, carolID)
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
	<-started

	f.suspend()
	close(finish)

	f.waitFor("every deploy to end", func() bool { u, e := f.history.ListUnfinished(); return e == nil && len(u) == 0 })
	f.wantNothingRuns(suspendedApp)
	if got := f.deployStatus(suspendedApp, deploy.ID); got != apphost.DeployStatusSuperseded {
		t.Errorf("deploy = %s, want %s", got, apphost.DeployStatusSuperseded)
	}
}

// A stop the cluster refuses is reported and leaves the deploy ended; suspending again finishes it,
// also when the process that started the deploy is gone.
func TestSuspend_AStopTheClusterRefusesIsReportedAndFinishedBySuspendingAgain(t *testing.T) {
	f := newSuspendDeployFixture(t)
	deploy := f.deploy(suspendedApp)
	f.cluster.AppPauseErr = errors.New("the API server is down")

	result := f.suspend()

	if len(result.AppsFailed) != 1 || result.AppsFailed[0].AppID != suspendedApp {
		t.Errorf("failed = %+v, want the paused app named", result.AppsFailed)
	}
	if got := f.deployStatus(suspendedApp, deploy.ID); got != apphost.DeployStatusSuperseded {
		t.Errorf("deploy = %s, want it ended before the cluster is asked", got)
	}
	f.cluster.AppPauseErr = nil
	if err := f.newService().ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.suspend()
	f.wantNothingRuns(suspendedApp)
}

func TestSuspend_AStopThatCannotBeWrittenIsReportedAndCanBeRepeated(t *testing.T) {
	f := newSuspendDeployFixture(t)
	f.deploy(suspendedApp)
	for _, statement := range []string{
		`CREATE FUNCTION refuse_pausing() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no space left on device'; END $$`,
		`CREATE TRIGGER refuse_pausing BEFORE UPDATE ON apps FOR EACH ROW WHEN (NEW.status = 'PAUSING') EXECUTE FUNCTION refuse_pausing()`,
	} {
		if _, err := f.store.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}

	result := f.suspend()

	if len(result.AppsFailed) != 1 || f.cluster.running() != 0 {
		t.Errorf("failed = %+v with %d copies running, want the app named and none running", result.AppsFailed, f.cluster.running())
	}
	if _, err := f.store.DB().Exec(`DROP TRIGGER refuse_pausing ON apps`); err != nil {
		t.Fatal(err)
	}
	f.suspend()
	f.finishRollouts()
	f.wantNothingRuns(suspendedApp)
}

func TestSuspend_TwoAtTheSameMomentEndTheDeployOnce(t *testing.T) {
	f := newSuspendDeployFixture(t)
	f.deploy(suspendedApp)
	var wg sync.WaitGroup
	results := make([]*adminconsole.Result, 2)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = f.suspend()
		}()
	}
	wg.Wait()
	f.finishRollouts()

	for _, result := range results {
		if len(result.AppsFailed) != 0 {
			t.Errorf("failed = %+v, want none", result.AppsFailed)
		}
	}
	f.wantNothingRuns(suspendedApp)
}

// The account is blocked before any app is stopped, so a cluster that does not answer the stop of a
// paused app holds up no part of the block.
func TestSuspend_AClusterThatDoesNotAnswerLeavesTheAccountBlocked(t *testing.T) {
	f := newSuspendDeployFixture(t)
	f.addSecondApp()
	f.deploy(suspendedApp)
	asked, answer := make(chan struct{}), make(chan struct{})
	f.cluster.hangPause = func() { close(asked); <-answer }
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.suspend()
	}()
	select {
	case <-asked:
	case <-done:
		t.Fatal("the paused app was never stopped")
	}

	_, err := f.deploys.DeployApp(context.Background(), suspendedProject, secondSuspendedApp, carolID)
	if !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Errorf("deploy while the stop hangs = %v, want %v", err, orgguard.ErrOrgSuspended)
	}
	close(answer)
	<-done
	f.finishRollouts()
	f.wantNothingRuns(suspendedApp, secondSuspendedApp)
}

// A paused app with nothing rolling is not touched: its record keeps why a start was refused and
// that it ran before a deletion, and nothing is reported as stopped or failed.
func TestSuspend_APausedAppWithNothingRollingIsLeftAsItIs(t *testing.T) {
	f := newSuspendDeployFixture(t)
	if err := f.apps.RecordStoppedByDeletion(suspendedProject, suspendedApp, true); err != nil {
		t.Fatal(err)
	}
	if err := f.apps.RecordLifecycleFailure(suspendedProject, suspendedApp,
		&apphost.LifecycleFailure{Operation: "resume", Reason: "refused", At: time.Now()}); err != nil {
		t.Fatal(err)
	}

	result := f.suspend()

	app := f.app(suspendedApp)
	if !app.StoppedByDeletion || app.LifecycleFailure == nil || app.LifecycleFailure.Reason != "refused" || app.Status != apphost.StatusStopped {
		t.Errorf("app = %s, deletion record %v, reason %v: want all kept", app.Status, app.StoppedByDeletion, app.LifecycleFailure)
	}
	if len(result.AppsStopped) != 0 || len(result.AppsFailed) != 0 {
		t.Errorf("stopped %v failed %v, want neither", result.AppsStopped, result.AppsFailed)
	}
}

func TestSuspend_AnotherOwnersPausedAppKeepsRolling(t *testing.T) {
	f := newSuspendDeployFixture(t)
	deploy := f.deploy(suspendedApp)
	// The org passes to carol, so alice owns nothing of it.
	if _, err := f.store.DB().Exec(`UPDATE orgs SET owner_id = $1 WHERE id = $2`, carolID, e2eOrgA); err != nil {
		t.Fatal(err)
	}

	f.suspend()

	if got := f.deployStatus(suspendedApp, deploy.ID); got != apphost.DeployStatusRolling {
		t.Errorf("deploy of another owner's app = %s, want it left rolling", got)
	}
	f.finishRollouts()
}

// liveCanary pauses the app after a run, deploys it again and returns once the canary takes traffic.
func (f *suspendDeployFixture) liveCanary() *apphost.Deploy {
	f.t.Helper()
	f.pauseAfterARun(`{"deployStrategy": "canary", "canaryPercent": 50}`)
	deploy, err := f.deploys.DeployApp(context.Background(), suspendedProject, suspendedApp, carolID)
	if err != nil {
		f.t.Fatalf("deploy the paused app: %v", err)
	}
	f.waitRolling()
	close(f.cluster.release)
	f.waitFor("the canary to take traffic", func() bool {
		return f.deployStatus(suspendedApp, deploy.ID) == apphost.DeployStatusCanary
	})
	if f.app(suspendedApp).Status != apphost.StatusStopped || f.cluster.running() == 0 {
		f.t.Fatalf("app %s with %d copies, want a paused app with a running canary", f.app(suspendedApp).Status, f.cluster.running())
	}
	return deploy
}

// Without the function-runtime step, so the stop of the app itself has to end the canary.
func (f *suspendDeployFixture) suspendAppsOnly() {
	f.suspensions = adminconsole.NewSuspensionService(pgstore.NewAdminConsole(f.store.DB()), f.deploys, f.store)
	f.suspend()
}

func TestSuspend_APausedAppsLiveCanaryEndsStopped(t *testing.T) {
	f := newSuspendDeployFixture(t)
	deploy := f.liveCanary()

	f.suspendAppsOnly()

	f.wantNothingRuns(suspendedApp)
	if got := f.deployStatus(suspendedApp, deploy.ID); got != apphost.DeployStatusAborted {
		t.Errorf("canary deploy = %s, want %s", got, apphost.DeployStatusAborted)
	}
}

// A newer deploy that never started leaves the canary's copies running, though recording it already ended the
// canary's record. No stop reads that record; the canary sweep removes the copies.
func TestSuspend_ACanaryUnderADeployThatNeverStartedIsEndedByTheSweep(t *testing.T) {
	f := newSuspendDeployFixture(t)
	canary := f.liveCanary()
	newer := *canary
	newer.ID, newer.Status, newer.CreatedAt = "never-started", apphost.DeployStatusPending, time.Now().UTC()
	if err := f.history.Create(&newer); err != nil {
		t.Fatal(err)
	}
	if err := f.history.Finish(newer.ID, apphost.DeployStatusFailed, "the deploy did not start", time.Now().UTC(), ""); err != nil {
		t.Fatal(err)
	}

	f.suspendAppsOnly()
	f.deploys.SweepCanaries(context.Background(), time.Now())

	f.wantNothingRuns(suspendedApp)
}

// closedStep stands for a step that closes something of a project, such as its sites or database port.
type closedStep struct {
	name   string
	closed []string
}

func (s *closedStep) Name() string { return s.name }

func (s *closedStep) Stop(ctx context.Context, projectID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.closed = append(s.closed, projectID)
	return nil
}

func (s *closedStep) Restore(context.Context, string) error { return nil }

// The admin's request ends while an app is slow to stop: the deadline passed, or the page was closed.
func TestSuspend_ARequestThatEndsStillStopsEverything(t *testing.T) {
	t.Run("paused app", func(t *testing.T) { requestEndsDuringStop(t, true) })
	t.Run("running app", func(t *testing.T) { requestEndsDuringStop(t, false) })
}

func requestEndsDuringStop(t *testing.T, paused bool) {
	f := newSuspendDeployFixture(t)
	sites, port := &closedStep{name: "sites"}, &closedStep{name: "database port"}
	f.suspensions.AddServingSteps(sites, port)
	f.deploy(suspendedApp)
	if !paused {
		f.finishRollouts()
	}
	ctx, end := context.WithCancel(context.Background())
	defer end()
	f.cluster.hangPause = sync.OnceFunc(end)

	result, err := f.suspensions.Suspend(ctx, adminconsole.Actor{ID: platformAdminID}, testAliceID,
		adminconsole.Reason{Text: "abuse", Code: adminconsole.ReasonSpamOrPhishing})

	if err != nil {
		t.Fatalf("suspend: %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("the app was never stopped, so the request never ended")
	}
	if len(result.AppsFailed) != 0 || len(result.ServingFailed) != 0 {
		t.Errorf("apps failed %v, serving failed %v, want neither", result.AppsFailed, result.ServingFailed)
	}
	if len(sites.closed) == 0 || len(port.closed) == 0 {
		t.Errorf("sites closed %v, database ports closed %v, want every project", sites.closed, port.closed)
	}
	if paused {
		f.finishRollouts()
	}
	f.wantNothingRuns(suspendedApp)
}
