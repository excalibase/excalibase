//go:build integration

package dockerapps

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
)

// noexecRoots are writable places that are mounted noexec, nosuid and nodev on a stock Linux host.
var noexecRoots = []string{"/run/lock", "/dev/shm"}

// noexecParentsEnv names a directory the caller mounted noexec, nosuid and nodev for this test (CI).
const noexecParentsEnv = "EXC844_NOEXEC_DIR"

func noexecTestRoot(t *testing.T) string {
	t.Helper()
	candidates := noexecRoots
	if dir := os.Getenv(noexecParentsEnv); dir != "" {
		candidates = append([]string{dir}, noexecRoots...)
	}
	for _, parent := range candidates {
		if engineproxy.RequireNoexecMount(parent) != nil {
			continue
		}
		root, err := os.MkdirTemp(parent, "exc844-disks-")
		if err != nil {
			continue
		}
		t.Cleanup(func() { _ = os.RemoveAll(root) })
		return root
	}
	const missing = "no writable noexec, nosuid, nodev directory here (the installer makes one for the app disks)"
	if os.Getenv("CI") != "" {
		t.Fatal(missing + "; in CI the test must run, not skip")
	}
	t.Skip(missing)
	return ""
}

// EXC-844 on a real Docker engine through the real proxy: an app's disk is a bind of its own directory
// under a noexec root, so nothing written there runs, /tmp still does, the data survives a restart, and
// deleting the app empties and removes the directory.
// Run: go test -tags=integration ./internal/dockerapps/ -run TestRealDockerDiskIsNoexec -v
func TestRealDockerDiskIsNoexec(t *testing.T) {
	root := noexecTestRoot(t)
	rig := newRealRigWith(t, func(opts *Options) { opts.DiskRoot = root })
	ctx := context.Background()
	if isPodman(ctx, rig) {
		t.Skip("Podman mounts the option itself; this is Docker's route")
	}
	rig.deploy(rig.itApp("one"), "dep-1")
	list, err := rig.direct.ContainerList(ctx, container.ListOptions{Filters: filters.NewArgs(filters.Arg("label", labelApp+"="+rig.appID("it")))})
	if err != nil || len(list) != 1 {
		t.Fatalf("app containers %d (%v)", len(list), err)
	}
	id := list[0].ID
	checks := []struct{ what, command, want string }{
		{"the disk mount", "grep ' /data ' /proc/mounts", "noexec"},
		{"a binary copied to the disk", "cp /bin/busybox /data/echo && /data/echo ran 2>&1; echo refused-$?", "refused-126"},
		{"data written to the disk", "echo kept > /data/note && cat /data/note", "kept"},
		{"hidden and nested files", "echo x > /data/.hidden && echo x > /data/..odd && mkdir -p /data/sub/.deep && echo x > /data/sub/.deep/f && echo made", "made"},
		{"a binary copied to /tmp", "cp /bin/busybox /tmp/echo && /tmp/echo ran", "ran"},
	}
	for _, check := range checks {
		if out := rig.exec(id, check.command); !strings.Contains(out, check.want) {
			t.Errorf("%s answered %q, want %q", check.what, out, check.want)
		}
	}
	disk := filepath.Join(root, rig.rt.diskVolume(rig.appID("it"), 0))
	if _, err := os.Stat(filepath.Join(disk, "note")); err != nil {
		t.Errorf("the app's data is not in the disk's directory on the host: %v", err)
	}
	if err := rig.rt.DeleteAppWorkload(ctx, rig.db, rig.appID("it"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(disk); !os.IsNotExist(err) {
		t.Errorf("the disk's directory outlived the app (%v)", err)
	}
}
