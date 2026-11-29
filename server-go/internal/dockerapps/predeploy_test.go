package dockerapps

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func preDeployWorkload(t *testing.T, app *apphost.App, deployID string) *k8s.AppWorkload {
	t.Helper()
	opts := renderOptions()
	opts.DeployID = deployID
	workload, err := k8s.RenderPreDeploy("4f1c9a0e", app, stubResolver{}, opts)
	if err != nil {
		t.Fatal(err)
	}
	return workload
}

func appWithPreDeploy() *apphost.App {
	app := freeApp()
	app.PreDeployCommand = []string{"migrate", "up"}
	return app
}

func TestRunPreDeployRunsTheCommandOnceUnderTheAppsSandboxAndLimits(t *testing.T) {
	h := newHarness(t, nil)
	var ran [][]string
	h.engine.toolOutput = func(cmd []string) (string, int) { ran = append(ran, cmd); return "migrated 3 tables\n", 0 }

	result, err := h.rt.RunPreDeploy(context.Background(), testDB, preDeployWorkload(t, appWithPreDeploy(), "dep-2"), time.Second)
	if err != nil {
		t.Fatalf("RunPreDeploy: %v", err)
	}
	if result.ExitCode != 0 || result.TimedOut || result.Failure != "" || !strings.Contains(result.Output, "migrated 3 tables") {
		t.Fatalf("result %+v", result)
	}
	if len(ran) != 1 || !slices.Equal(ran[0], []string{"migrate", "up"}) {
		t.Fatalf("ran %v, want the pre-deploy command once", ran)
	}
	var created string
	for _, call := range h.engine.calls {
		if strings.HasPrefix(call, "create excalibase-app-") {
			created = strings.TrimPrefix(call, "create ")
		}
	}
	if created == "" {
		t.Fatalf("no container was created: %v", h.engine.calls)
	}
	if len(h.engine.containers) != 2 { // the project's database and the edge only
		t.Errorf("the one-off container must be removed, containers left: %d", len(h.engine.containers))
	}
	if !slices.Contains(h.engine.pulled, "docker.io/library/busybox:1.37") {
		t.Errorf("the new image must be pulled before it runs, pulled %v", h.engine.pulled)
	}
}

func TestRunPreDeployContainerIsNotAServingCopy(t *testing.T) {
	h := newHarness(t, nil)
	h.engine.toolOutput = func([]string) (string, int) { return "", 0 }
	var seen *fakeContainer
	h.engine.onCreate = func(c *fakeContainer) { copied := *c; seen = &copied }
	if _, err := h.rt.RunPreDeploy(context.Background(), testDB, preDeployWorkload(t, appWithPreDeploy(), "dep-2"), time.Second); err != nil {
		t.Fatal(err)
	}
	if seen == nil {
		t.Fatal("no container was created")
	}
	host := seen.host
	if host.Runtime != "runsc" || !slices.Contains(host.SecurityOpt, "no-new-privileges") || host.Memory != 256<<20 || !host.ReadonlyRootfs {
		t.Errorf("sandbox or limits lost: runtime %q memory %d readonly %v", host.Runtime, host.Memory, host.ReadonlyRootfs)
	}
	if host.RestartPolicy.Name == container.RestartPolicyUnlessStopped || host.RestartPolicy.Name == container.RestartPolicyAlways {
		t.Errorf("a one-off command must not be restarted, policy %q", host.RestartPolicy.Name)
	}
	if seen.config.Labels[labelComponent] == componentApp {
		t.Errorf("labelled as an app container, the rollout would count it: %v", seen.config.Labels)
	}
	if len(seen.aliases) != 0 {
		t.Errorf("it must not answer to the app's name, aliases %v", seen.aliases)
	}
	if !slices.Equal(seen.networks, []string{testNet}) {
		t.Errorf("it needs the project's network to reach its database, got %v", seen.networks)
	}
	if got := seen.config.Cmd; !slices.Equal(got, []string{"migrate", "up"}) {
		t.Errorf("cmd = %v", got)
	}
}

func TestRunPreDeployReportsAFailingExitCodeAndItsOutput(t *testing.T) {
	h := newHarness(t, nil)
	h.engine.toolOutput = func([]string) (string, int) { return "relation users already exists\n", 5 }
	result, err := h.rt.RunPreDeploy(context.Background(), testDB, preDeployWorkload(t, appWithPreDeploy(), "dep-2"), time.Second)
	if err != nil {
		t.Fatalf("a failing command is a result: %v", err)
	}
	if result.ExitCode != 5 || !strings.Contains(result.Output, "already exists") {
		t.Fatalf("result %+v", result)
	}
	if len(h.engine.containers) != 2 {
		t.Errorf("a failed run must be removed too, containers left %d", len(h.engine.containers))
	}
}

func TestRunPreDeployTimesOutACommandThatNeverEnds(t *testing.T) {
	h := newHarness(t, nil)
	h.engine.waitHang = true
	started := time.Now()
	result, err := h.rt.RunPreDeploy(context.Background(), testDB, preDeployWorkload(t, appWithPreDeploy(), "dep-2"), 200*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !result.TimedOut {
		t.Fatalf("result %+v, want a timeout", result)
	}
	if time.Since(started) > 5*time.Second {
		t.Error("the timeout must end the wait")
	}
	if !slices.Contains(h.engine.calls, "stop "+firstCreated(h.engine)) {
		t.Errorf("the command must be stopped, calls %v", h.engine.calls)
	}
	if len(h.engine.containers) != 2 {
		t.Errorf("a timed out run must be removed, containers left %d", len(h.engine.containers))
	}
}

func firstCreated(engine *fakeEngine) string {
	for _, call := range engine.calls {
		if strings.HasPrefix(call, "create excalibase-app-") {
			return strings.TrimPrefix(call, "create ")
		}
	}
	return ""
}

func TestRunPreDeployRefusesAnImageThatCannotBePulled(t *testing.T) {
	h := newHarness(t, nil)
	h.engine.pullErr["docker.io/library/busybox:1.37"] = "pull access denied"
	result, err := h.rt.RunPreDeploy(context.Background(), testDB, preDeployWorkload(t, appWithPreDeploy(), "dep-2"), time.Second)
	if err != nil {
		t.Fatalf("an image that cannot be pulled is the deploy's failure, not an infrastructure error: %v", err)
	}
	if !strings.Contains(result.Failure, "pull access denied") {
		t.Fatalf("failure %q", result.Failure)
	}
}

func restoreOf(t *testing.T, app *apphost.App, deployID string) *k8s.AppWorkload {
	t.Helper()
	opts := renderOptions()
	opts.DeployID = deployID
	workload, err := k8s.RenderAppWorkload(testDB, app, stubResolver{}, opts)
	if err != nil {
		t.Fatal(err)
	}
	return workload
}

func idsOf(engine *fakeEngine, appID, deployID string) []string {
	var ids []string
	for _, c := range engine.appContainers(appID) {
		if c.config.Labels[labelDeploy] == deployID {
			ids = append(ids, c.id)
		}
	}
	return ids
}

func TestRollBackKeepsTheServingCopiesAndRemovesTheFailedOnes(t *testing.T) {
	h := newHarness(t, nil)
	app := freeApp()
	h.rollout(app, "dep-1")
	serving := idsOf(h.engine, "app-01", "dep-1")
	h.deploy(app, "dep-2") // applied beside dep-1, never healthy
	h.engine.calls = nil

	err := h.rt.RollBackAppWorkload(context.Background(), testDB, "dep-2", restoreOf(t, app, "dep-1"))
	if err != nil {
		t.Fatalf("RollBackAppWorkload: %v", err)
	}
	h.waitRestored(app, "dep-1")
	if got := idsOf(h.engine, "app-01", "dep-2"); len(got) != 0 {
		t.Errorf("the failed deploy's containers must be gone, found %v", got)
	}
	if got := idsOf(h.engine, "app-01", "dep-1"); !slices.Equal(got, serving) {
		t.Errorf("the serving containers were replaced: before %v after %v", serving, got)
	}
	for _, call := range h.engine.calls {
		if strings.HasPrefix(call, "stop ") && strings.Contains(call, shortHash("proj-abc/app-01", 12)+"-"+shortHash("dep-1", 8)) {
			t.Errorf("the serving copy was stopped during the rollback: %s", call)
		}
	}
	record, err := h.rt.loadRecord(testProject, "app-01")
	if err != nil || record == nil {
		t.Fatalf("record %v %v", record, err)
	}
	if record.Pending != nil || record.Deploy != "dep-1" || len(record.Serving) != 1 {
		t.Errorf("the record must say dep-1 is serving and nothing is rolling: %+v", record)
	}
	if !strings.Contains(h.route(), record.Serving[0]) {
		t.Errorf("the route must still point at the serving copy: %s", h.route())
	}
}

func TestRollBackRestoresAnAppWithADiskWhoseCopiesWereStopped(t *testing.T) {
	h := newHarness(t, nil)
	h.engine.toolOutput = func([]string) (string, int) { return "", 0 }
	app := diskApp()
	if err := h.rt.CreateAppDisk(context.Background(), testDB, app, "", diskJobs); err != nil {
		t.Fatal(err)
	}
	h.rollout(app, "dep-1")
	h.deploy(app, "dep-2") // Recreate: dep-1 was stopped to start dep-2, which never became healthy
	if got := idsOf(h.engine, "app-01", "dep-1"); len(got) != 0 {
		t.Fatalf("test setup: dep-1 should have been recreated away, found %v", got)
	}

	if err := h.rt.RollBackAppWorkload(context.Background(), testDB, "dep-2", restoreOf(t, app, "dep-1")); err != nil {
		t.Fatalf("RollBackAppWorkload: %v", err)
	}
	h.waitRestored(app, "dep-1")
	if got := idsOf(h.engine, "app-01", "dep-2"); len(got) != 0 {
		t.Errorf("failed copies left: %v", got)
	}
	back := idsOf(h.engine, "app-01", "dep-1")
	if len(back) != 1 {
		t.Fatalf("the previous deploy must be running again, got %v", back)
	}
	record, _ := h.rt.loadRecord(testProject, "app-01")
	if record.Pending != nil || record.Deploy != "dep-1" || len(record.Serving) != 1 {
		t.Errorf("record %+v", record)
	}
}

func TestRollBackWithNothingToRestoreOnlyRemovesTheFailedCopies(t *testing.T) {
	h := newHarness(t, nil)
	h.deploy(freeApp(), "dep-1")
	if err := h.rt.RollBackAppWorkload(context.Background(), testDB, "dep-1", nil); err != nil {
		t.Fatal(err)
	}
	if got := idsOf(h.engine, "app-01", "dep-1"); len(got) != 0 {
		t.Errorf("failed copies left: %v", got)
	}
	record, _ := h.rt.loadRecord(testProject, "app-01")
	if record != nil && record.Pending != nil {
		t.Errorf("nothing is rolling any more: %+v", record.Pending)
	}
}

func TestDeployLogTailReadsTheLogOfTheDeploysContainers(t *testing.T) {
	h := newHarness(t, nil)
	h.deploy(freeApp(), "dep-1")
	h.deploy(freeApp(), "dep-2")
	for _, c := range h.engine.appContainers("app-01") {
		switch c.config.Labels[labelDeploy] {
		case "dep-2":
			c.logs = "boot\nerror: cannot bind :8080\n"
		default:
			c.logs = "serving fine\n"
		}
	}
	tail, err := h.rt.DeployLogTail(context.Background(), testDB, "app-01", "app-web", "dep-2", 5)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tail, "cannot bind") || strings.Contains(tail, "serving fine") {
		t.Errorf("tail %q: want the failed deploy's lines only", tail)
	}
}

func TestRollBackPutsTheRecordBackOnThePreviousPort(t *testing.T) {
	h := newHarness(t, nil)
	app := freeApp()
	app.Port = 8080
	h.rollout(app, "dep-1")
	failed := freeApp()
	failed.Port = 9080
	h.deploy(failed, "dep-2") // listens on 9080 and never gets healthy

	if err := h.rt.RollBackAppWorkload(context.Background(), testDB, "dep-2", restoreOf(t, app, "dep-1")); err != nil {
		t.Fatalf("RollBackAppWorkload: %v", err)
	}
	record, err := h.rt.loadRecord(testProject, "app-01")
	if err != nil || record == nil {
		t.Fatalf("record %v %v", record, err)
	}
	if record.Port != 8080 {
		t.Errorf("the edge must route to the port dep-1 listens on, got %d", record.Port)
	}
}

func TestRollBackPutsTheRecordBackOnThePreviousName(t *testing.T) {
	h := newHarness(t, nil)
	app := freeApp()
	h.rollout(app, "dep-1")
	renamed := freeApp()
	renamed.Name = "renamed-app"
	h.deploy(renamed, "dep-2")
	before, _ := h.rt.loadRecord(testProject, "app-01")
	if before.AppName != "renamed-app" {
		t.Fatalf("test setup: the pending deploy should carry its name, got %q", before.AppName)
	}

	if err := h.rt.RollBackAppWorkload(context.Background(), testDB, "dep-2", restoreOf(t, app, "dep-1")); err != nil {
		t.Fatalf("RollBackAppWorkload: %v", err)
	}
	record, _ := h.rt.loadRecord(testProject, "app-01")
	if record.AppName != app.Name {
		t.Errorf("the record must carry the serving deploy's name %q, got %q", app.Name, record.AppName)
	}
}

// leftPreDeploy is a one-off container a dead control plane never removed.
func (h *harness) leftPreDeploy(id string, age time.Duration, limitSeconds string) {
	h.t.Helper()
	h.engine.addContainer(id, "excalibase-app-left-"+id, map[string]string{
		labelManaged: "true", labelComponent: componentPreDeploy, labelProject: testProject, labelApp: "app-01",
		labelPreDeployLimit: limitSeconds})
	h.engine.containers[id].created = time.Now().Add(-age)
}

func (h *harness) hasContainer(id string) bool {
	h.engine.mu.Lock()
	defer h.engine.mu.Unlock()
	_, ok := h.engine.containers[id]
	return ok
}

func TestReconcileRemovesAPreDeployContainerThatOutlivedItsLimit(t *testing.T) {
	h := newHarness(t, nil)
	h.leftPreDeploy("stale", 20*time.Minute, "300") // 5 minutes and 2 minutes of grace are long gone
	h.leftPreDeploy("running", 4*time.Minute, "300")
	h.leftPreDeploy("unlabelled", 3*time.Hour, "")

	if err := h.rt.Reconcile(context.Background()); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if h.hasContainer("stale") {
		t.Error("a one-off container past its limit and the grace must be removed")
	}
	if !h.hasContainer("running") {
		t.Error("a one-off container still inside its limit may be running a migration: leave it")
	}
	if h.hasContainer("unlabelled") {
		t.Error("a one-off container that does not say its limit is judged by the longest limit a command may have")
	}
}

func TestDeletingAnAppRemovesItsPreDeployContainers(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	h.leftPreDeploy("one-off", time.Minute, "300")
	if err := h.rt.DeleteAppWorkload(context.Background(), testDB, "app-01", time.Second); err != nil {
		t.Fatal(err)
	}
	if h.hasContainer("one-off") {
		t.Error("an app's one-off container must go with the app")
	}
}

func TestRunPreDeployMountsNothingEvenWhenTheWorkloadCarriesTheDisk(t *testing.T) {
	h := newHarness(t, nil)
	h.engine.toolOutput = func([]string) (string, int) { return "", 0 }
	app := diskApp()
	if err := h.rt.CreateAppDisk(context.Background(), testDB, app, "", diskJobs); err != nil {
		t.Fatal(err)
	}
	var mounted []string
	h.engine.onCreate = func(c *fakeContainer) {
		if c.config.Labels[labelComponent] == componentPreDeploy {
			for _, m := range c.host.Mounts {
				mounted = append(mounted, m.Target)
			}
		}
	}
	// A workload that still holds the disk: the serving copy owns it, a one-off must never take it.
	if _, err := h.rt.RunPreDeploy(context.Background(), testDB, restoreOf(t, app, "dep-2"), time.Second); err != nil {
		t.Fatalf("RunPreDeploy: %v", err)
	}
	if len(mounted) != 0 {
		t.Errorf("the one-off container must mount no volume, the disk and the probe's are the serving copy's: %v", mounted)
	}
}

// waitRestored is the wait the service makes once it has let go of the app's lease.
func (h *harness) waitRestored(app *apphost.App, deployID string) {
	h.t.Helper()
	if err := h.rt.WaitForAppRollout(context.Background(), testDB, k8s.AppObjectName(app.Name), deployID, time.Second); err != nil {
		h.t.Fatalf("the restored deploy must settle: %v", err)
	}
}
