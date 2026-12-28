//go:build integration

package dockerapps

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func (r *realRig) itPlainApp(body string) *apphost.App {
	app := r.itApp(body)
	app.Disk = nil
	return app
}

func (r *realRig) workload(app *apphost.App, deployID string) *k8s.AppWorkload {
	r.t.Helper()
	opts := RenderOptions("apps.example.com", "default")
	opts.DeployID, opts.EnvRevision = deployID, "1"
	workload, err := k8s.RenderAppWorkload(r.db, app, stubResolver{}, opts)
	if err != nil {
		r.t.Fatal(err)
	}
	return workload
}

func (r *realRig) containersOf(deployID string) []container.Summary {
	r.t.Helper()
	list, err := r.direct.ContainerList(context.Background(), container.ListOptions{All: true, Filters: labelFilter(labelProject, r.project, labelDeploy, deployID)})
	if err != nil {
		r.t.Fatal(err)
	}
	return list
}

// A pre-deploy command on a real engine runs once in the new image, its exit
// code and output come back, and the container is gone afterwards.
func TestRealEnginePreDeployReportsTheExitCodeAndOutputAndLeavesNothing(t *testing.T) {
	rig := newRealRig(t)
	app := rig.itPlainApp("one")
	app.PreDeployCommand = []string{"sh", "-c", "echo migrating; echo trouble >&2; exit 3"}
	opts := RenderOptions("apps.example.com", "default")
	opts.DeployID, opts.EnvRevision = "dep-pre", "1"
	oneOff, err := k8s.RenderPreDeploy(rig.db, app, stubResolver{}, opts)
	if err != nil {
		t.Fatal(err)
	}
	result, err := rig.rt.RunPreDeploy(context.Background(), rig.db, oneOff, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if result.ExitCode != 3 || result.TimedOut || !strings.Contains(result.Output, "migrating") || !strings.Contains(result.Output, "trouble") {
		t.Fatalf("result %+v", result)
	}
	if left := rig.containersOf("dep-pre"); len(left) != 0 {
		t.Fatalf("the one-off container was left: %d", len(left))
	}
	app.PreDeployCommand = []string{"sleep", "60"}
	oneOff, _ = k8s.RenderPreDeploy(rig.db, app, stubResolver{}, opts)
	started := time.Now()
	result, err = rig.rt.RunPreDeploy(context.Background(), rig.db, oneOff, 3*time.Second)
	if err != nil || !result.TimedOut {
		t.Fatalf("a command past its limit must be timed out: %+v (%v)", result, err)
	}
	if time.Since(started) > 40*time.Second {
		t.Errorf("the timeout took %s", time.Since(started))
	}
	if left := rig.containersOf("dep-pre"); len(left) != 0 {
		t.Fatalf("the timed out container was left: %d", len(left))
	}
}

// A deploy that never becomes healthy on a real engine fails, is rolled back,
// and the copy that was serving is the same container, never restarted.
func TestRealEngineADeployThatNeverGetsHealthyRollsBack(t *testing.T) {
	rig := newRealRig(t)
	ctx := context.Background()
	rig.deploy(rig.itPlainApp("one"), "dep-1")
	serving := rig.serving()
	before := rig.containersOf("dep-1")
	if len(before) != 1 {
		t.Fatalf("containers of dep-1: %d", len(before))
	}

	broken := rig.itPlainApp("two")
	broken.Args = []string{"sh", "-c", "echo cannot start; exit 1"}
	if err := rig.rt.ApplyAppWorkload(ctx, rig.db, rig.workload(broken, "dep-2")); err != nil {
		t.Fatal(err)
	}
	err := rig.rt.WaitForAppRollout(ctx, rig.db, k8s.AppObjectName("web"), "dep-2", 90*time.Second)
	if err == nil {
		t.Fatal("a container that exits at once must not roll out")
	}
	tail, err := rig.rt.DeployLogTail(ctx, rig.db, rig.appID("it"), k8s.AppObjectName("web"), "dep-2", 20)
	if err != nil || !strings.Contains(tail, "cannot start") {
		t.Fatalf("the failed copy's log: %q (%v)", tail, err)
	}

	if err := rig.rt.RollBackAppWorkload(ctx, rig.db, "dep-2", rig.workload(rig.itPlainApp("one"), "dep-1")); err != nil {
		t.Fatal(err)
	}
	if err := rig.rt.WaitForAppRollout(ctx, rig.db, k8s.AppObjectName("web"), "dep-1", time.Minute); err != nil {
		t.Fatalf("the restored deploy must settle: %v", err)
	}
	if left := rig.containersOf("dep-2"); len(left) != 0 {
		t.Fatalf("the failed deploy's containers were left: %d", len(left))
	}
	after := rig.containersOf("dep-1")
	if len(after) != 1 || after[0].ID != before[0].ID || after[0].State != container.StateRunning {
		t.Fatalf("the serving container must be the very one that served: before %v after %v", before, after)
	}
	if got := rig.serving(); got != serving {
		t.Fatalf("serving changed from %s to %s", serving, got)
	}
	if body, err := rig.fromEdge(serving); err != nil || body != "one" {
		t.Fatalf("after the rollback: %q (%v)", body, err)
	}
}
