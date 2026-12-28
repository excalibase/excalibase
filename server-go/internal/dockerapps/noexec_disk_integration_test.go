//go:build integration

package dockerapps

import (
	"context"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
)

// EXC-844 on a real Podman engine through the real proxy: nothing written to the app's disk can be
// run, however it is started, while /tmp keeps running native helpers and the disk keeps its data.
// Run (rootless Podman): DOCKER_HOST=unix://$XDG_RUNTIME_DIR/podman/podman.sock go test -tags=integration ./internal/dockerapps/ -run TestRealPodmanDiskIsNoexec -v
func TestRealPodmanDiskIsNoexec(t *testing.T) {
	rig := newRealRigWith(t, func(opts *Options) { opts.DiskNoexec = true })
	ctx := context.Background()
	if !isPodman(ctx, rig) {
		t.Skip("the per-mount noexec option is Podman's; Docker keeps the plain mount until its own route lands")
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
		{"the loader on a file on the disk", "cp /bin/busybox /data/ld && sh -c '/lib/ld-musl-*.so.1 /data/ld true' >/dev/null 2>&1 && echo ran-anyway || echo refused-loader", "refused-loader"},
		{"data written to the disk", "echo kept > /data/note && cat /data/note", "kept"},
		{"a binary copied to /tmp", "cp /bin/busybox /tmp/echo && /tmp/echo ran", "ran"},
	}
	for _, check := range checks {
		if out := rig.exec(id, check.command); !strings.Contains(out, check.want) {
			t.Errorf("%s answered %q, want %q", check.what, out, check.want)
		}
	}
}

func isPodman(ctx context.Context, rig *realRig) bool {
	version, err := rig.direct.ServerVersion(ctx)
	if err != nil {
		return false
	}
	for _, component := range version.Components {
		if strings.Contains(strings.ToLower(component.Name), "podman") {
			return true
		}
	}
	return false
}
