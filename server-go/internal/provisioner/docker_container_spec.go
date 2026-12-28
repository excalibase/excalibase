package provisioner

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/pkg/stdcopy"
)

// ContainerSpec is everything provisioning sets on a container it creates.
type ContainerSpec struct {
	Name  string
	Image string
	Env   map[string]string
	// Entrypoint replaces the image's entrypoint; nil keeps it.
	Entrypoint []string
	// Cmd replaces the image's command; nil keeps it.
	Cmd []string
	// Ports maps container port to host port ("" lets the engine choose),
	// published on the client's bind address.
	Ports  map[string]string
	Limits ContainerLimits
	// DataVolume mounts a volume there: anonymous and removed with the
	// container, or DataVolumeName, which outlives it.
	DataVolume     string
	DataVolumeName string
	// StopSignal replaces the image's; empty keeps it.
	StopSignal string
	// NetnsOf runs the container in that container's network namespace
	// instead of on a network; it then publishes no ports of its own.
	NetnsOf string
	// Networks are joined besides the client's own network.
	Networks []string
	// Hardened drops every capability, forbids privilege escalation and caps processes.
	Hardened bool
	// User runs the container as this uid:gid; empty keeps the image's.
	User string
	// VolumesFrom makes the container use the volumes, anonymous ones too, of that other container; a
	// recreate of a database (netraw_recreate.go) keeps its data this way.
	VolumesFrom string
	// Project labels the container as the project's, which the engine proxy
	// requires to mount the project's named volume (EXC-682).
	Project string
}

// ContainerState is what an inspect reports about a container.
type ContainerState struct {
	// ID is the engine's id, whatever name the container was asked by.
	ID      string
	Found   bool
	Running bool
	// NoExec is a container that counts as running and takes no exec: paused, or between two restarts.
	NoExec bool
	// Restarts is how often the engine has started the container again by itself.
	Restarts  int
	StartedAt time.Time
	// Image is the image reference the container was created from.
	Image string
	// HostPorts maps a published container port ("5432") to its host port.
	HostPorts map[string]int
}

// ContainerState inspects the container. A container the engine does not
// know is reported as not found, not as an error.
func (r *RealDockerClient) ContainerState(ctx context.Context, id string) (ContainerState, error) {
	insp, err := r.c.ContainerInspect(ctx, id)
	if errdefs.IsNotFound(err) {
		return ContainerState{}, nil
	}
	if err != nil {
		return ContainerState{}, fmt.Errorf("inspect container %s: %w", id, err)
	}
	state := ContainerState{ID: insp.ID, Found: true, HostPorts: map[string]int{}, Restarts: insp.RestartCount}
	if insp.Config != nil {
		state.Image = insp.Config.Image
	}
	if insp.State != nil {
		state.Running = insp.State.Running
		state.NoExec = insp.State.Paused || insp.State.Restarting
		state.StartedAt, _ = time.Parse(time.RFC3339Nano, insp.State.StartedAt)
	}
	if insp.NetworkSettings != nil {
		for port, bindings := range insp.NetworkSettings.Ports {
			for _, binding := range bindings {
				if hostPort, err := strconv.Atoi(binding.HostPort); err == nil && hostPort > 0 {
					state.HostPorts[port.Port()] = hostPort
					break
				}
			}
		}
	}
	return state, nil
}

// execOutputLimit bounds what an exec's output may hold in memory.
const execOutputLimit = 64 << 10

// ExecInContainerStdin runs cmd with stdin fed to it and waits for it to end,
// returning its output. A non-zero exit is an error carrying that output. The
// input never appears in the exec's command line, which the engine logs.
// It returns when ctx ends, as the cluster's exec does; the command is not
// stopped by that and runs on in the container.
func (r *RealDockerClient) ExecInContainerStdin(ctx context.Context, id string, cmd []string, stdin string) (string, error) {
	create, err := r.c.ContainerExecCreate(ctx, id, container.ExecOptions{
		Cmd: cmd, AttachStdin: true, AttachStdout: true, AttachStderr: true,
	})
	if err != nil {
		return "", fmt.Errorf("exec create: %w", err)
	}
	attached, err := r.c.ContainerExecAttach(ctx, create.ID, container.ExecStartOptions{})
	if err != nil {
		return "", fmt.Errorf("exec attach: %w", err)
	}
	defer attached.Close()
	// The attached stream does not watch ctx: closing it ends the read below.
	stop := context.AfterFunc(ctx, attached.Close)
	defer stop()
	// Fed alongside the read: a command that exits early stops reading, and what
	// it printed is the real error, not the broken pipe.
	fed := make(chan error, 1)
	go func() { fed <- feedExecStdin(attached, stdin) }()
	var stdout, stderr bytes.Buffer
	_, err = stdcopy.StdCopy(&limitedWriter{&stdout}, &limitedWriter{&stderr}, attached.Reader)
	if ctx.Err() != nil {
		return "", fmt.Errorf("exec: %w", ctx.Err())
	}
	if err != nil {
		return "", fmt.Errorf("exec output: %w", err)
	}
	out, err := r.execResult(ctx, create.ID, stdout.String(), stderr.String())
	if err != nil {
		return out, err
	}
	if err := <-fed; err != nil {
		return out, err
	}
	return out, nil
}

func feedExecStdin(attached types.HijackedResponse, stdin string) error {
	if _, err := io.Copy(attached.Conn, strings.NewReader(stdin)); err != nil {
		return fmt.Errorf("exec stdin: %w", err)
	}
	if err := attached.CloseWrite(); err != nil {
		return fmt.Errorf("exec stdin close: %w", err)
	}
	return nil
}

// execResult waits for the exec's exit code once its streams have ended.
func (r *RealDockerClient) execResult(ctx context.Context, execID, stdout, stderr string) (string, error) {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		inspect, err := r.c.ContainerExecInspect(ctx, execID)
		if err != nil {
			return "", fmt.Errorf("exec inspect: %w", err)
		}
		if !inspect.Running {
			if inspect.ExitCode != 0 {
				return stdout, fmt.Errorf("exit code %d: %s", inspect.ExitCode, strings.TrimSpace(stderr+stdout))
			}
			return stdout, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return "", fmt.Errorf("exec did not report its exit code within 10s")
}

// limitedWriter keeps the first execOutputLimit bytes and drops the rest, so
// a chatty command cannot grow the platform's memory.
type limitedWriter struct{ buffer *bytes.Buffer }

func (w *limitedWriter) Write(p []byte) (int, error) {
	if room := execOutputLimit - w.buffer.Len(); room > 0 {
		w.buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}
