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
	return b.fakeDockerSDK.ContainerExecInspect(ctx, id)
}

func TestDockerRunnerRefusesABaseBackupThatBreaksOnTheWay(t *testing.T) {
	lost := errors.New("connection lost")
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	hung, w := io.Pipe()
	defer w.Close()
	for name, c := range map[string]struct {
		ctx  context.Context
		sdk  *brokenDockerSDK
		want error
	}{
		"the exec is not created":          {context.Background(), &brokenDockerSDK{fakeDockerSDK: fakeDockerSDK{createErr: lost}}, lost},
		"the output breaks halfway":        {context.Background(), &brokenDockerSDK{output: io.MultiReader(bytes.NewReader(encodeStream(1, []byte("half a tar"))), iotest.ErrReader(lost))}, lost},
		"the exit code cannot be read":     {context.Background(), &brokenDockerSDK{inspectErr: lost}, lost},
		"it hangs and the caller gives up": {cancelled, &brokenDockerSDK{output: hung}, context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			err := (&DockerBackupRunner{sdk: c.sdk}).BasebackupTo(c.ctx, &domain.DatabaseInstance{ProjectID: "p1", Namespace: "c1"}, &bytes.Buffer{})
			if !errors.Is(err, c.want) {
				t.Fatalf("answered %v, want %v", err, c.want)
			}
		})
	}
}
