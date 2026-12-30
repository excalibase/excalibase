package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// dockerSDK is the subset of *docker/client.Client we lean on.
// Defined here so tests can fake it without depending on the
// upstream SDK surface.
type dockerSDK interface {
	ContainerExecCreate(ctx context.Context, container string, options container.ExecOptions) (container.ExecCreateResponse, error)
	ContainerExecAttach(ctx context.Context, execID string, options container.ExecStartOptions) (resp dockerHijackedResponse, err error)
	ContainerExecInspect(ctx context.Context, execID string) (container.ExecInspect, error)
}

// dockerHijackedResponse mirrors types.HijackedResponse with only the
// fields we use, keeping the test surface tiny.
type dockerHijackedResponse struct {
	Reader io.Reader
	Closer io.Closer
	// Writer and CloseWrite are the exec's stdin side, set by an attach that asked for stdin.
	Writer     io.Writer
	CloseWrite func() error
}

// realDockerSDK adapts the live *client.Client to dockerSDK.
type realDockerSDK struct{ c *client.Client }

func (r *realDockerSDK) ContainerExecCreate(ctx context.Context, id string, options container.ExecOptions) (container.ExecCreateResponse, error) {
	return r.c.ContainerExecCreate(ctx, id, options)
}

func (r *realDockerSDK) ContainerExecAttach(ctx context.Context, execID string, options container.ExecStartOptions) (dockerHijackedResponse, error) {
	resp, err := r.c.ContainerExecAttach(ctx, execID, options)
	if err != nil {
		return dockerHijackedResponse{}, err
	}
	return dockerHijackedResponse{Reader: resp.Reader, Closer: resp.Conn, Writer: resp.Conn, CloseWrite: resp.CloseWrite}, nil
}

func (r *realDockerSDK) ContainerExecInspect(ctx context.Context, execID string) (container.ExecInspect, error) {
	return r.c.ContainerExecInspect(ctx, execID)
}

// basebackupSilenceLimit is how long pg_basebackup may send nothing before the backup is ended. A database that
// freezes midway sends nothing more, and a pause or a deletion waits for its backup under a lock all projects share.
const basebackupSilenceLimit = 5 * time.Minute

var errBackupSilent = errors.New("pg_basebackup sent nothing")

// silenceGuard closes a stream that one read waits on for longer than limit. The time between reads, which is the
// store taking what did arrive, does not count.
type silenceGuard struct {
	src   io.Reader
	limit time.Duration
	timer *time.Timer
	ended atomic.Bool
}

func guardSilence(src io.Reader, closer io.Closer, limit time.Duration) *silenceGuard {
	if limit == 0 {
		limit = basebackupSilenceLimit
	}
	g := &silenceGuard{src: src, limit: limit}
	g.timer = time.AfterFunc(limit, func() {
		g.ended.Store(true)
		if closer != nil {
			_ = closer.Close()
		}
	})
	g.timer.Stop()
	return g
}

func (g *silenceGuard) Read(p []byte) (int, error) {
	g.timer.Reset(g.limit)
	defer g.timer.Stop()
	return g.src.Read(p)
}

// DockerBackupRunner is the production BackupRunner. It uses
// `docker exec` to run pg_basebackup inside the project's postgres
// container and streams the resulting tar to dst.
type DockerBackupRunner struct {
	sdk dockerSDK
	// silence is how long pg_basebackup may send nothing; zero is basebackupSilenceLimit.
	silence time.Duration
}

// NewDockerBackupRunner wraps a real *client.Client.
func NewDockerBackupRunner(c *client.Client) *DockerBackupRunner {
	return &DockerBackupRunner{sdk: &realDockerSDK{c: c}}
}

// BasebackupTo runs `pg_basebackup -F t -X fetch -D - -P` inside the
// project's postgres container as the postgres superuser. Output is
// the standard pg_basebackup tar stream piped into dst.
//
// The container ID lives in inst.Namespace (DockerProvisioner stamps
// the container ID there at provision time — see
// docker_postgresql.go:102). It connects over the container's local socket,
// which the image trusts, so no password is involved.
func (r *DockerBackupRunner) BasebackupTo(ctx context.Context, inst *domain.DatabaseInstance, dst io.Writer) error {
	if inst.Namespace == "" {
		return fmt.Errorf("instance %s has no container id", inst.ProjectID)
	}
	cmd := []string{
		"pg_basebackup",
		"-U", "postgres",
		"-D", "-",
		"-F", "tar",
		"-X", "fetch",
		"-z",
		// Taken on request: do not wait out a spread checkpoint first.
		"--checkpoint=fast",
		// A frozen database takes the connection and never answers it: without this a pause waits without end.
		"-d", "connect_timeout=10",
	}
	exec, err := r.sdk.ContainerExecCreate(ctx, inst.Namespace, container.ExecOptions{
		Cmd:          cmd,
		AttachStdout: true,
		AttachStderr: true,
	})
	if err != nil {
		return fmt.Errorf("exec create: %w", err)
	}

	att, err := r.sdk.ContainerExecAttach(ctx, exec.ID, container.ExecStartOptions{Detach: false})
	if err != nil {
		return fmt.Errorf("exec attach: %w", err)
	}
	if att.Closer != nil {
		defer att.Closer.Close()
	}

	// Docker's exec attach stream is multiplexed (8-byte header per chunk
	// labelling stdout vs stderr) when TTY is off. stdcopy.StdCopy splits
	// it; we route stdout (the basebackup tar) to dst and stderr to a
	// bounded buffer for error reporting.
	var stderr bytes.Buffer
	copyErr := make(chan error, 1)
	guard := guardSilence(att.Reader, att.Closer, r.silence)
	go func() {
		_, err := stdcopy.StdCopy(dst, &stderr, guard)
		copyErr <- err
	}()

	select {
	case err := <-copyErr:
		if guard.ended.Load() {
			return fmt.Errorf("%w for %s: the database is not answering", errBackupSilent, guard.limit)
		}
		if err != nil {
			return fmt.Errorf("read backup stream: %w (stderr: %s)", err, truncate(stderr.String(), 512))
		}
	case <-ctx.Done():
		return ctx.Err()
	}

	// Confirm pg_basebackup exited 0 — non-zero means the tar we just
	// wrote is incomplete and must not be marked COMPLETED upstream.
	deadline := time.Now().Add(streamExitWait)
	for time.Now().Before(deadline) {
		insp, err := r.sdk.ContainerExecInspect(ctx, exec.ID)
		if err != nil {
			return fmt.Errorf("exec inspect: %w", err)
		}
		if !insp.Running {
			if insp.ExitCode != 0 {
				return fmt.Errorf("pg_basebackup exited %d", insp.ExitCode)
			}
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("pg_basebackup exec did not exit within %s", streamExitWait)
}

// RestoreFrom is the symmetric op: stream `src` (a pg_basebackup tar)
// into the postgres data dir of a freshly-created restore container.
// Phase 1 exposes the surface; the actual implementation lands with
// Phase 3's restore orchestrator (a fresh container is provisioned
// stopped, the tar is unpacked into PGDATA, then it's started).
func (r *DockerBackupRunner) RestoreFrom(_ context.Context, _ *domain.DatabaseInstance, _ io.Reader) error {
	return fmt.Errorf("docker restore not implemented in Phase 1")
}

// truncate returns s clipped to n bytes for safe inclusion in error
// messages. Used so a runaway stderr from pg_basebackup doesn't bloat
// log lines.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
