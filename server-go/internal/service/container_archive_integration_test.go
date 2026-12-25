//go:build integration

package service

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// archiveTestImage is the database of the archive and log tests, from the mirror when CI names one.
var archiveTestImage = imagepull.Mirrored(testimages.Postgres16)

// stalledUploader takes the first bytes of a shipment and then waits, as a slow store does.
type stalledUploader struct {
	*fakeS3Uploader
	reached, release chan struct{}
}

func (u stalledUploader) Upload(context.Context, string, string, io.Reader) (int64, error) {
	u.reached <- struct{}{}
	<-u.release
	return 0, errors.New("the store gave up")
}

// EXC-1232: while segments are on their way to the store, the engine still answers about the container.
func TestShippingWALLeavesTheContainerAnswering(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	sdk, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		t.Fatal(err)
	}
	defer sdk.Close()
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := docker.EnsureImage(ctx, archiveTestImage); err != nil {
		t.Fatal(err)
	}
	id := startFullWALArchive(ctx, t, sdk, docker)
	proxied, platform := throughProxy(t)
	uploader := stalledUploader{fakeS3Uploader: newFakeS3Uploader(), reached: make(chan struct{}, 1), release: make(chan struct{})}
	adapter := NewDockerBackupAdapter(DockerBackupAdapterConfig{Uploader: uploader, Bucket: "b"})
	adapter.SetDockerClient(platform)
	adapter.SetStreamer(NewDockerStreamer(proxied))
	done := make(chan error, 1)
	go func() { done <- adapter.ShipWAL(ctx, &domain.DatabaseInstance{ProjectID: "p1", Namespace: id}) }()
	select {
	case <-uploader.reached:
	case err := <-done:
		t.Fatalf("nothing reached the store: %v", err)
	}
	inspectCtx, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	_, inspectErr := proxied.ContainerInspect(inspectCtx, id)
	close(uploader.release)
	if inspectErr != nil {
		t.Fatalf("inspect while shipping: %v", inspectErr)
	}
	if err := <-done; err == nil {
		t.Fatal("a failed upload reported success")
	}
	if code, err := docker.ExecInContainer(ctx, id, []string{"test", "-f", "/walarchive/" + segment}); err != nil || code != 0 {
		t.Fatalf("the segment that never reached the store is gone: %d %v", code, err)
	}
	// The abandoned tar does not stay in the container.
	waitForNoTar(ctx, t, docker, id)
}

// startFullWALArchive is a container whose archive holds several segments: with the first one on its way, far
// more than any buffer holds is still to be read.
func startFullWALArchive(ctx context.Context, t *testing.T, sdk *client.Client, docker provisioner.DockerClient) string {
	t.Helper()
	name, labels := projectContainer()
	created, err := sdk.ContainerCreate(ctx, &container.Config{Image: archiveTestImage, Labels: labels,
		Cmd: []string{"sh", "-c", "mkdir /walarchive && for i in 0 1 2 3 4 5 6 7; do " +
			"dd if=/dev/urandom of=/walarchive/00000001000000000000000$i bs=1M count=16 || exit 1; done; " +
			"touch /ready; sleep 600"}}, nil, nil, nil, name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = sdk.ContainerRemove(context.Background(), created.ID, container.RemoveOptions{Force: true, RemoveVolumes: true})
	})
	if err := sdk.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
		t.Fatal(err)
	}
	for {
		if code, err := docker.ExecInContainer(ctx, created.ID, []string{"test", "-f", "/ready"}); err == nil && code == 0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("the segments were never written")
		case <-time.After(200 * time.Millisecond):
		}
	}
	return created.ID
}

func waitForNoTar(ctx context.Context, t *testing.T, docker provisioner.DockerClient, id string) {
	t.Helper()
	for left := 0; ; left++ {
		code, err := docker.ExecInContainer(ctx, id, []string{"sh", "-c",
			`for p in /proc/[0-9]*; do [ "$(cat $p/comm 2>/dev/null)" = tar ] && exit 1; done; exit 0`})
		if err == nil && code == 0 {
			return
		}
		if left > 50 {
			t.Fatalf("tar still runs in the container: %d %v", code, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
