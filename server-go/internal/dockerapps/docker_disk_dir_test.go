package dockerapps

import (
	"context"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"slices"
	"strings"
	"testing"
)

const diskHostRoot = "/srv/excalibase-app-disks"

func dockerDiskHarness(t *testing.T) *harness {
	t.Helper()
	return newHarness(t, func(opts *Options) { opts.DiskRoot, opts.SandboxRuntime = diskHostRoot, "runc" })
}

// EXC-844: Docker has no per-mount noexec, so an app's disk is a bind of its own directory under a
// root the installer mounted noexec.
func TestDockerCreatesAnAppDiskAsABindOfItsOwnDirectory(t *testing.T) {
	h := dockerDiskHarness(t)
	h.engine.toolOutput = func([]string) (string, int) { return "", 0 }
	if err := h.rt.CreateAppDisk(context.Background(), testDB, diskApp(), "", diskJobs); err != nil {
		t.Fatal(err)
	}
	name := h.rt.diskVolume("app-01", 0)
	opts := h.engine.volumeOpts[name]
	want := map[string]string{"type": "none", "o": "bind", "device": diskHostRoot + "/" + name}
	if len(opts) != len(want) || opts["type"] != want["type"] || opts["o"] != want["o"] || opts["device"] != want["device"] {
		t.Errorf("driver options %v, want %v", opts, want)
	}
}

func TestWithoutADiskRootAVolumeIsTheEnginesOwn(t *testing.T) {
	h := newHarness(t, nil)
	h.engine.toolOutput = func([]string) (string, int) { return "", 0 }
	if err := h.rt.CreateAppDisk(context.Background(), testDB, diskApp(), "", diskJobs); err != nil {
		t.Fatal(err)
	}
	if opts := h.engine.volumeOpts[h.rt.diskVolume("app-01", 0)]; len(opts) != 0 {
		t.Errorf("driver options %v on a plain volume", opts)
	}
}

func TestADiskRootIsRefusedWithPodmansMountOption(t *testing.T) {
	opts := testOptions(t.TempDir())
	opts.DiskRoot, opts.DiskNoexec = diskHostRoot, true
	if _, err := New(newFakeEngine(), opts); err == nil {
		t.Error("both mechanisms were accepted")
	}
	for _, root := range []string{"srv/disks", "/srv/disks/", "/srv/../x", "/", "/srv/a,b", "/srv/a:b"} {
		opts := testOptions(t.TempDir())
		opts.DiskRoot = root
		if _, err := New(newFakeEngine(), opts); err == nil {
			t.Errorf("disk root %q was accepted", root)
		}
	}
}

func TestDeletingAnAppEmptiesItsDiskBeforeTheVolumeGoes(t *testing.T) {
	h := dockerDiskHarness(t)
	app := diskApp()
	h.engine.toolOutput = func(cmd []string) (string, int) { h.engine.record("tool %s", strings.Join(cmd, " ")); return "", 0 }
	if err := h.rt.CreateAppDisk(context.Background(), testDB, app, "", diskJobs); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.DeleteAppWorkload(context.Background(), testDB, "app-01", diskJobs.Timeout); err != nil {
		t.Fatal(err)
	}
	name := h.rt.diskVolume("app-01", 0)
	empty, remove := -1, -1
	for i, call := range h.engine.calls {
		switch {
		case strings.HasPrefix(call, "tool ") && strings.Contains(call, "rm -rf") && empty < 0:
			empty = i
		case call == "volume remove "+name:
			remove = i
		}
	}
	if empty < 0 || remove < 0 || empty > remove {
		t.Errorf("the disk was emptied at %d and the volume removed at %d: %v", empty, remove, h.engine.calls)
	}
}

func TestADiskThatCannotBeEmptiedKeepsItsVolume(t *testing.T) {
	h := dockerDiskHarness(t)
	h.engine.toolOutput = func(cmd []string) (string, int) {
		if strings.Contains(strings.Join(cmd, " "), "rm -rf") {
			return "", 1
		}
		return "", 0
	}
	if err := h.rt.CreateAppDisk(context.Background(), testDB, diskApp(), "", diskJobs); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.DeleteAppWorkload(context.Background(), testDB, "app-01", diskJobs.Timeout); err == nil {
		t.Fatal("a failed empty was reported as a delete")
	}
	if _, err := h.engine.VolumeInspect(context.Background(), h.rt.diskVolume("app-01", 0)); err != nil {
		t.Errorf("the volume went though its data was not removed: %v", err)
	}
}

func TestLoweringADiskDeletesTheOldGenerationsData(t *testing.T) {
	h := dockerDiskHarness(t)
	app := diskApp()
	h.engine.toolOutput = func(cmd []string) (string, int) { h.engine.record("tool %s", strings.Join(cmd, " ")); return "", 0 }
	if err := h.rt.CreateAppDisk(context.Background(), testDB, app, "", diskJobs); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.DeleteOtherAppDisks(context.Background(), testDB, "app-01", 1, diskJobs.Timeout); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(h.engine.calls, func(c string) bool { return strings.Contains(c, "rm -rf") }) {
		t.Errorf("the old generation was removed without emptying it: %v", h.engine.calls)
	}
}

// EXC-844: a disk with no marker is not protected, so it is listed rather than left out; otherwise the
// rollout would read 0 while old Docker disks still run executable.
func TestDockerListsAnOldDiskAsNotProtectedAndNotANewOne(t *testing.T) {
	h := dockerDiskHarness(t)
	h.engine.toolOutput = func([]string) (string, int) { return "", 0 }
	ctx := context.Background()
	h.rt.opts.DiskRoot = ""
	old := diskApp()
	if err := h.rt.CreateAppDisk(ctx, testDB, old, "", diskJobs); err != nil {
		t.Fatal(err)
	}
	h.rollout(old, "dep-1")
	h.rt.opts.DiskRoot = diskHostRoot

	_ = h.rt.Reconcile(ctx)
	got := h.rt.ExecDiskApps()
	if len(got) != 1 || got[0].AppID != "app-01" || got[0].Reason != ReasonCreatedBeforeNoexec {
		t.Fatalf("listed %+v, want the old disk with the reason %q", got, ReasonCreatedBeforeNoexec)
	}
	if !h.rt.TracksExecDisks() {
		t.Error("a Docker runtime with a disk root does not report on executable disks")
	}

	h.engine.volumeOpts[h.rt.diskVolume("app-01", 0)] = map[string]string{"type": "none", "o": "bind", "device": diskHostRoot + "/" + h.rt.diskVolume("app-01", 0)}
	_ = h.rt.Reconcile(ctx)
	if got := h.rt.ExecDiskApps(); len(got) != 0 {
		t.Errorf("a disk bound under the root is still listed: %+v", got)
	}
	h.engine.volumeOpts[h.rt.diskVolume("app-01", 0)] = map[string]string{"type": "none", "o": "bind", "device": "/elsewhere/disk"}
	_ = h.rt.Reconcile(ctx)
	if got := h.rt.ExecDiskApps(); len(got) != 1 {
		t.Errorf("a disk bound outside the root counts as protected: %+v", got)
	}
}

// Docker refuses to remove a volume a container mounts, which protected the data; a bound directory's data
// is wiped by us first, so the same refusal has to come before the wipe.
func TestADiskAContainerStillMountsIsNotWipedOrRemoved(t *testing.T) {
	h := dockerDiskHarness(t)
	var ran []string
	h.engine.toolOutput = func(cmd []string) (string, int) { ran = append(ran, strings.Join(cmd, " ")); return "", 0 }
	app := diskApp()
	if err := h.rt.CreateAppDisk(context.Background(), testDB, app, "", diskJobs); err != nil {
		t.Fatal(err)
	}
	h.rollout(app, "dep-1")
	ran = nil
	disk := h.engine.volumeSummary(h.rt.diskVolume("app-01", 0))
	if err := h.rt.removeDisk(context.Background(), &disk); err == nil {
		t.Fatal("a disk a container mounts was removed")
	}
	for _, cmd := range ran {
		if strings.Contains(cmd, "rm -rf") {
			t.Errorf("the disk was wiped although a container mounts it: %v", ran)
		}
	}
}

// A copy or inspection container of the app mounts its disk without being the app's own container; the
// wipe still waits for it, so the check asks the engine which containers mount the volume rather than
// matching on the app container's name. A container outside the managed set is not seen: the engine proxy
// refuses a list that is not filtered to managed ones, and the engine's own refusal to remove a mounted
// volume does not protect a bound directory.
func TestADiskAnotherContainerOfTheAppMountsIsNotWiped(t *testing.T) {
	h := dockerDiskHarness(t)
	var ran []string
	h.engine.toolOutput = func(cmd []string) (string, int) { ran = append(ran, strings.Join(cmd, " ")); return "", 0 }
	app := diskApp()
	if err := h.rt.CreateAppDisk(context.Background(), testDB, app, "", diskJobs); err != nil {
		t.Fatal(err)
	}
	name := h.rt.diskVolume("app-01", 0)
	host := &container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: name, Target: "/x"}}}
	if _, err := h.engine.ContainerCreate(context.Background(), &container.Config{Image: "tools-copy", Labels: map[string]string{labelManaged: "true", labelProject: "proj-abc", labelApp: "app-01"}}, host, &network.NetworkingConfig{}, nil, "stray-copy"); err != nil {
		t.Fatal(err)
	}
	ran = nil
	disk := h.engine.volumeSummary(name)
	if err := h.rt.removeDisk(context.Background(), &disk); err == nil {
		t.Fatal("a disk a stray container mounts was removed")
	}
	for _, cmd := range ran {
		if strings.Contains(cmd, "rm -rf") {
			t.Errorf("the disk was wiped although a container mounts it: %v", ran)
		}
	}
}

// gVisor may ignore the host's noexec mount flag and nothing here verifies it, so under runsc a bound disk
// is listed too, with that reason, rather than counted as protected.
func TestUnderGVisorABoundDiskIsListedAsNotVerified(t *testing.T) {
	h := dockerDiskHarness(t)
	h.engine.toolOutput = func([]string) (string, int) { return "", 0 }
	ctx := context.Background()
	app := diskApp()
	if err := h.rt.CreateAppDisk(ctx, testDB, app, "", diskJobs); err != nil {
		t.Fatal(err)
	}
	h.rollout(app, "dep-1")
	h.rt.opts.SandboxRuntime = "runc"
	_ = h.rt.Reconcile(ctx)
	if got := h.rt.ExecDiskApps(); len(got) != 0 {
		t.Fatalf("a bound disk under runc is listed: %+v", got)
	}
	h.rt.opts.SandboxRuntime = "runsc"
	_ = h.rt.Reconcile(ctx)
	got := h.rt.ExecDiskApps()
	if len(got) != 1 || got[0].Reason != ReasonSandboxNotVerified {
		t.Errorf("listed %+v, want the disk with the reason %q", got, ReasonSandboxNotVerified)
	}
}
