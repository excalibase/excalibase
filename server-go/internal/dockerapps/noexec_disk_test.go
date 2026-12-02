package dockerapps

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const noexecDiskBind = "excalibase-vol-app-disk-app-01:/data:noexec,nosuid,nodev"

func noexecHarness(t *testing.T) *harness {
	t.Helper()
	return newHarness(t, func(opts *Options) { opts.DiskNoexec = true })
}

func diskMount(host container.HostConfig) (mount.Mount, bool) {
	for _, m := range host.Mounts {
		if m.Target == "/data" {
			return m, true
		}
	}
	return mount.Mount{}, false
}

// EXC-844: on a runtime that can mount a volume noexec (Podman), a file the app writes to its disk
// cannot be run, whatever its name or how it is loaded.
func TestADiskIsMountedNoexecWhenTheRuntimeCanDoIt(t *testing.T) {
	h := noexecHarness(t)
	h.engine.toolOutput = func([]string) (string, int) { return "", 0 }
	app := diskApp()
	if err := h.rt.CreateAppDisk(context.Background(), testDB, app, "", diskJobs); err != nil {
		t.Fatal(err)
	}
	h.rollout(app, "dep-1")
	c := h.engine.appContainers("app-01")[0]
	if !slices.Contains(c.host.Binds, noexecDiskBind) {
		t.Errorf("binds %v, want %s", c.host.Binds, noexecDiskBind)
	}
	if m, found := diskMount(c.host); found {
		t.Errorf("the disk is also mounted with no options: %+v", m)
	}
}

func TestADiskKeepsItsPlainMountWhereTheRuntimeCannotMountNoexec(t *testing.T) {
	h := newHarness(t, nil)
	h.engine.toolOutput = func([]string) (string, int) { return "", 0 }
	app := diskApp()
	if err := h.rt.CreateAppDisk(context.Background(), testDB, app, "", diskJobs); err != nil {
		t.Fatal(err)
	}
	h.rollout(app, "dep-1")
	c := h.engine.appContainers("app-01")[0]
	if _, found := diskMount(c.host); !found || len(c.host.Binds) != 0 {
		t.Errorf("mounts %+v binds %v: Docker keeps the plain volume mount until its own route lands", c.host.Mounts, c.host.Binds)
	}
}

func TestARepointedDiskIsStillMountedNoexec(t *testing.T) {
	h := noexecHarness(t)
	h.engine.toolOutput = func([]string) (string, int) { return "", 0 }
	ctx := context.Background()
	app := diskApp()
	if err := h.rt.CreateAppDisk(ctx, testDB, app, "", diskJobs); err != nil {
		t.Fatal(err)
	}
	h.rollout(app, "dep-1")
	to := *app.Disk
	to.Generation = 1
	if err := h.rt.CopyAppDisk(ctx, testDB, app, to, "", diskJobs); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.PauseAppWorkload(ctx, testDB, "app-01"); err != nil {
		t.Fatal(err)
	}
	claim := k8s.AppDiskClaimName("app-01", 1)
	if err := h.rt.RepointAppDisk(ctx, testDB, "app-01", claim); err != nil {
		t.Fatal(err)
	}
	c := h.engine.appContainers("app-01")[0]
	if want := "excalibase-vol-" + claim + ":/data:noexec,nosuid,nodev"; !slices.Contains(c.host.Binds, want) {
		t.Errorf("binds %v, want %s", c.host.Binds, want)
	}
	if err := h.rt.DeleteOtherAppDisks(ctx, testDB, "app-01", 1, time.Second); err != nil {
		t.Fatalf("the old disk is removed once nothing binds it: %v", err)
	}
}

func TestAPreDeployContainerBindsNoDiskEitherWay(t *testing.T) {
	h := noexecHarness(t)
	h.engine.toolOutput = func([]string) (string, int) { return "", 0 }
	app := diskApp()
	if err := h.rt.CreateAppDisk(context.Background(), testDB, app, "", diskJobs); err != nil {
		t.Fatal(err)
	}
	var bound []string
	h.engine.onCreate = func(c *fakeContainer) {
		if c.config.Labels[labelComponent] == componentPreDeploy {
			bound = append(bound, c.host.Binds...)
		}
	}
	if _, err := h.rt.RunPreDeploy(context.Background(), testDB, restoreOf(t, app, "dep-2"), time.Second); err != nil {
		t.Fatalf("RunPreDeploy: %v", err)
	}
	if len(bound) != 0 {
		t.Errorf("the one-off container binds %v; the disk is the serving copy's", bound)
	}
}

func TestTheNoexecBindFollowsTheDisksMountPath(t *testing.T) {
	h := noexecHarness(t)
	h.engine.toolOutput = func([]string) (string, int) { return "", 0 }
	app := diskApp()
	app.Disk.MountPath = "/var/lib/app"
	if err := h.rt.CreateAppDisk(context.Background(), testDB, app, "", diskJobs); err != nil {
		t.Fatal(err)
	}
	h.rollout(app, "dep-1")
	c := h.engine.appContainers("app-01")[0]
	if want := "excalibase-vol-app-disk-app-01:/var/lib/app:noexec,nosuid,nodev"; !slices.Contains(c.host.Binds, want) {
		t.Errorf("binds %v, want %s", c.host.Binds, want)
	}
}

// A container made before the upgrade has an executable disk; the resume that follows makes it noexec,
// and a container that is already noexec is kept as it is.
func TestResumeMakesAnOlderDiskNoexecAndKeepsACurrentOne(t *testing.T) {
	h := newHarness(t, nil)
	h.engine.toolOutput = func([]string) (string, int) { return "", 0 }
	ctx := context.Background()
	app := diskApp()
	if err := h.rt.CreateAppDisk(ctx, testDB, app, "", diskJobs); err != nil {
		t.Fatal(err)
	}
	h.rollout(app, "dep-1")
	if err := h.rt.PauseAppWorkload(ctx, testDB, "app-01"); err != nil {
		t.Fatal(err)
	}
	h.rt.opts.DiskNoexec = true
	if err := h.rt.ResumeAppWorkload(ctx, testDB, "app-01", app.Name, app.Tier, time.Second); err != nil {
		t.Fatal(err)
	}
	c := h.engine.appContainers("app-01")[0]
	if !slices.Contains(c.host.Binds, noexecDiskBind) {
		t.Fatalf("a resumed older container keeps an executable disk: binds %v mounts %+v", c.host.Binds, c.host.Mounts)
	}
	id := c.id
	if err := h.rt.PauseAppWorkload(ctx, testDB, "app-01"); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.ResumeAppWorkload(ctx, testDB, "app-01", app.Name, app.Tier, time.Second); err != nil {
		t.Fatal(err)
	}
	if again := h.engine.appContainers("app-01")[0]; again.id != id {
		t.Errorf("a container that is already noexec was replaced: %s then %s", id, again.id)
	}
}
