package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"testing/iotest"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// brokenDockerSDK answers like fakeDockerSDK until the given step breaks.
type brokenDockerSDK struct {
	fakeDockerSDK
	output     io.Reader
	inspectErr error
	running    bool
}

func (b *brokenDockerSDK) ContainerExecAttach(ctx context.Context, id string, o container.ExecStartOptions) (dockerHijackedResponse, error) {
	if b.output != nil {
		return dockerHijackedResponse{Reader: b.output}, nil
	}
	return b.fakeDockerSDK.ContainerExecAttach(ctx, id, o)
}

func (b *brokenDockerSDK) ContainerExecInspect(ctx context.Context, id string) (container.ExecInspect, error) {
	if b.inspectErr != nil {
		return container.ExecInspect{}, b.inspectErr
	}
	// The real client fails a request whose context has ended.
	if b.running {
		return container.ExecInspect{Running: true}, ctx.Err()
	}
	return b.fakeDockerSDK.ContainerExecInspect(ctx, id)
}

func TestDockerRunnerRefusesABaseBackupThatBreaksOnTheWay(t *testing.T) {
	lost := errors.New("connection lost")
	hung, w := io.Pipe()
	defer w.Close()
	for name, c := range map[string]struct {
		givesUp bool
		sdk     *brokenDockerSDK
		want    error
	}{
		"the exec is not created":          {false, &brokenDockerSDK{fakeDockerSDK: fakeDockerSDK{createErr: lost}}, lost},
		"the output breaks halfway":        {false, &brokenDockerSDK{output: io.MultiReader(bytes.NewReader(encodeStream(1, []byte("half a tar"))), iotest.ErrReader(lost))}, lost},
		"the exit code cannot be read":     {false, &brokenDockerSDK{inspectErr: lost}, lost},
		"it hangs and the caller gives up": {true, &brokenDockerSDK{output: hung}, context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, giveUp := context.WithCancel(context.Background())
			defer giveUp()
			if c.givesUp {
				giveUp()
			}
			err := (&DockerBackupRunner{sdk: c.sdk}).BasebackupTo(ctx, &domain.DatabaseInstance{ProjectID: "p1", Namespace: "c1"}, &bytes.Buffer{})
			if !errors.Is(err, c.want) {
				t.Fatalf("answered %v, want %v", err, c.want)
			}
		})
	}
}
