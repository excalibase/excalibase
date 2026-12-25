//go:build integration

package service

import (
	"context"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1232: a database container has its closed change files shipped through the engine proxy, also when
// it takes no exec (stopped, crashed, paused).
func TestClosedChangeFilesAreShippedThroughTheProxy(t *testing.T) {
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
	timeout := 1
	halts := map[string]func(id string) error{
		// Running is the everyday case: both ship by exec, which the proxy must admit.
		"running": func(string) error { return nil },
		"stopped": func(id string) error { return sdk.ContainerStop(ctx, id, container.StopOptions{Timeout: &timeout}) },
		"paused":  func(id string) error { return sdk.ContainerPause(ctx, id) },
	}
	for name, halt := range halts {
		t.Run(name, func(t *testing.T) {
			id := startWithChangeFiles(ctx, t, sdk, docker)
			if err := halt(id); err != nil {
				t.Fatal(err)
			}

			proxied, platform := throughProxy(t)
			assertWALShipped(ctx, t, proxied, platform, id)
			assertBinlogShipped(ctx, t, proxied, platform, id)
		})
	}
}

func assertWALShipped(ctx context.Context, t *testing.T, sdk *client.Client, docker provisioner.DockerClient, id string) {
	t.Helper()
	uploader := newFakeS3Uploader()
	adapter := NewDockerBackupAdapter(DockerBackupAdapterConfig{Uploader: uploader, Bucket: "b"})
	adapter.SetDockerClient(docker)
	adapter.SetStreamer(NewDockerStreamer(sdk))
	// Clearing the shipped files needs an exec, so the pass still reports that, as it did before EXC-1232.
	err := adapter.ShipWAL(ctx, &domain.DatabaseInstance{ProjectID: "p1", Namespace: id})
	if len(uploader.objects) != 1 {
		t.Fatalf("WAL shipped %d objects: %v", len(uploader.objects), err)
	}
}

func assertBinlogShipped(ctx context.Context, t *testing.T, sdk *client.Client, docker provisioner.DockerClient, id string) {
	t.Helper()
	uploader := newFakeS3Uploader()
	adapter := NewHostMySQLBackupAdapter(HostMySQLBackupAdapterConfig{
		Docker: docker, Streamer: NewDockerStreamer(sdk), Uploader: uploader, Bucket: "b"})
	if _, err := adapter.shipBinlog(ctx, id, "binlog.000001", "k/binlog.000001.gz"); err != nil {
		t.Fatalf("ship the binlog: %v", err)
	}
	if len(uploader.objects) != 1 {
		t.Fatalf("binlog objects %d", len(uploader.objects))
	}
}

// startWithChangeFiles is a container holding one closed WAL segment and one binlog.
func startWithChangeFiles(ctx context.Context, t *testing.T, sdk *client.Client, docker provisioner.DockerClient) string {
	t.Helper()
	name, labels := projectContainer()
	created, err := sdk.ContainerCreate(ctx, &container.Config{Image: archiveTestImage, Labels: labels,
		Cmd: []string{"sh", "-c", "mkdir -p /walarchive /var/lib/mysql && echo wal > /walarchive/" + segment +
			" && echo binlog > /var/lib/mysql/binlog.000001 && touch /ready; exec sleep 600"}}, nil, nil, nil, name)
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
			return created.ID
		}
		select {
		case <-ctx.Done():
			t.Fatal("the files were never written")
		case <-time.After(200 * time.Millisecond):
		}
	}
}
