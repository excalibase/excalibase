//go:build integration

package dockerapps

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/pkg/stdcopy"
)

// EXC-965 on a real engine through the real proxy: the secret volume is made and filled through a
// filler that never runs, and a runtime-shaped container reads the file as the runtime's user, read-only.
// Run: go test -tags=integration ./internal/dockerapps/ -run TestRealEngineFunctionSecret -v
func TestRealEngineFunctionSecretVolumeIsFilledAndReadOnlyToTheRuntime(t *testing.T) {
	rig := newRealRig(t)
	ctx := context.Background()
	runtime, err := NewFunctionRuntime(rig.rt, FunctionRuntimeOptions{Provisioning: "unused"})
	if err != nil {
		t.Fatal(err)
	}
	name, err := runtime.makeSecretVolume(ctx, functionScope, "s3cret-value")
	if err != nil {
		t.Fatalf("make the secret volume through the proxy: %v", err)
	}
	t.Cleanup(func() { _ = rig.direct.VolumeRemove(ctx, name, true) })

	owner := functionOwner(functionScope)
	read := func(user string, readOnly bool, command string) (string, int64) {
		created, err := rig.direct.ContainerCreate(ctx, &container.Config{Image: itBusybox, User: user, Cmd: []string{"sh", "-c", command}},
			&container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: name, Target: functionSecretDir, ReadOnly: readOnly}}}, nil, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		defer rig.direct.ContainerRemove(ctx, created.ID, container.RemoveOptions{Force: true})
		if err := rig.direct.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
			t.Fatal(err)
		}
		results, errs := rig.direct.ContainerWait(ctx, created.ID, container.WaitConditionNotRunning)
		select {
		case result := <-results:
			return logsOf(t, rig, created.ID), result.StatusCode
		case err := <-errs:
			t.Fatal(err)
		}
		return "", -1
	}
	if out, code := read(asUser(1000), true, "cat "+functionSecretFile); code != 0 || strings.TrimSpace(out) != "s3cret-value" {
		t.Fatalf("the runtime's user reads %q (exit %d)", out, code)
	}
	if _, code := read(asUser(1000), true, "echo x >> "+functionSecretFile); code == 0 {
		t.Error("the read-only mount accepted a write")
	}
	if _, code := read(asUser(65534), true, "cat "+functionSecretFile); code == 0 {
		t.Error("another user read a file made for the runtime's user")
	}
	inspect, err := rig.direct.VolumeInspect(ctx, name)
	if err != nil || inspect.Labels[labelManaged] != "true" || inspect.Labels["excalibase.function"] != owner {
		t.Fatalf("volume %+v (%v)", inspect, err)
	}
	if err := runtime.removeSecretVolume(ctx, functionScope); err != nil {
		t.Fatalf("remove through the proxy: %v", err)
	}
}

func logsOf(t *testing.T, rig *realRig, id string) string {
	t.Helper()
	logs, err := rig.direct.ContainerLogs(context.Background(), id, container.LogsOptions{ShowStdout: true})
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()
	var out bytes.Buffer
	_, _ = stdcopy.StdCopy(&out, io.Discard, logs)
	return out.String()
}

// asUser is a user and group id in the form a container's User takes.
func asUser(id int) string { return fmt.Sprintf("%d:%d", id, id) }
