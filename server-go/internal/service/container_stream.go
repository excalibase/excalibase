package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
)

// ContainerStreamer runs a command in a container with its stdout streamed to
// dst, so a dump of any size never sits in the platform's memory.
type ContainerStreamer interface {
	StreamExec(ctx context.Context, container string, cmd []string, dst io.Writer) error
}

// DockerStreamer streams execs through the engine's API.
type DockerStreamer struct{ sdk dockerSDK }

// NewDockerStreamer wraps a live SDK client.
func NewDockerStreamer(c *client.Client) *DockerStreamer {
	return &DockerStreamer{sdk: &realDockerSDK{c: c}}
}

// streamExitWait bounds the wait for an exec's exit code once its output ended. A variable so tests need not wait it out.
var streamExitWait = 30 * time.Second

// StreamExec copies the command's stdout to dst and fails unless it exits 0;
// the error carries the start of its stderr.
func (d *DockerStreamer) StreamExec(ctx context.Context, target string, cmd []string, dst io.Writer) error {
	return d.stream(ctx, target, cmd, nil, dst)
}

// ContainerInputStreamer is a ContainerStreamer that can also feed the command's stdin.
type ContainerInputStreamer interface {
	StreamExecInput(ctx context.Context, container string, cmd []string, stdin io.Reader, dst io.Writer) error
}

// StreamExecInput is StreamExec with stdin read from src, which is closed to the command when it ends. A source that
// fails fails the exec: the command must never read a short input as a whole one.
func (d *DockerStreamer) StreamExecInput(ctx context.Context, target string, cmd []string, src io.Reader, dst io.Writer) error {
	return d.stream(ctx, target, cmd, src, dst)
}

func (d *DockerStreamer) stream(ctx context.Context, target string, cmd []string, src io.Reader, dst io.Writer) error {
	exec, err := d.sdk.ContainerExecCreate(ctx, target, container.ExecOptions{Cmd: cmd, AttachStdin: src != nil, AttachStdout: true, AttachStderr: true})
	if err != nil {
		return fmt.Errorf("exec create: %w", err)
	}
	attached, err := d.sdk.ContainerExecAttach(ctx, exec.ID, container.ExecStartOptions{})
	if err != nil {
		return fmt.Errorf("exec attach: %w", err)
	}
	if attached.Closer != nil {
		defer attached.Closer.Close()
	}
	sent := d.sendInput(attached, src)
	var stderr bytes.Buffer
	if _, err := stdcopy.StdCopy(dst, &limitedBuffer{buffer: &stderr, limit: 4096}, attached.Reader); err != nil {
		if inputErr := <-sent; inputErr != nil {
			return inputErr
		}
		return fmt.Errorf("exec output: %w (stderr: %s)", err, stderr.String())
	}
	if err := d.waitForExit(ctx, exec.ID, &stderr); err != nil {
		return err
	}
	return <-sent
}

// waitForExit reads the exec's exit code once its output has ended; the command's own failure comes before any
// failure of the input, which is usually the broken pipe it caused.
func (d *DockerStreamer) waitForExit(ctx context.Context, execID string, stderr *bytes.Buffer) error {
	deadline := time.Now().Add(streamExitWait)
	for time.Now().Before(deadline) {
		inspect, err := d.sdk.ContainerExecInspect(ctx, execID)
		if err != nil {
			return fmt.Errorf("exec inspect: %w", err)
		}
		if !inspect.Running {
			if inspect.ExitCode != 0 {
				return fmt.Errorf("exited %d: %s", inspect.ExitCode, stderr.String())
			}
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("exec did not report its exit within %s", streamExitWait)
}

// sendInput copies src to the exec's stdin and closes that side; the result is on the channel. No src sends nothing.
func (d *DockerStreamer) sendInput(attached dockerHijackedResponse, src io.Reader) <-chan error {
	done := make(chan error, 1)
	if src == nil {
		done <- nil
		return done
	}
	if attached.Writer == nil || attached.CloseWrite == nil {
		done <- errors.New("exec input: the daemon gave no way to write to the command")
		return done
	}
	go func() {
		_, err := io.Copy(attached.Writer, src)
		if closeErr := attached.CloseWrite(); err == nil {
			err = closeErr
		}
		if err != nil {
			err = fmt.Errorf("exec input: %w", err)
			if attached.Closer != nil {
				attached.Closer.Close()
			}
		}
		done <- err
	}()
	return done
}

// limitedBuffer keeps the first limit bytes and drops the rest.
type limitedBuffer struct {
	buffer *bytes.Buffer
	limit  int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.limit - l.buffer.Len(); room > 0 {
		l.buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}
