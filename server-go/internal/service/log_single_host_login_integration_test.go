//go:build integration

package service

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1207: on a real Postgres made before, the reload puts the login in each line, and what is then shown is
// the customer's statement and not the platform's.
func TestSingleHostLogsAreJudgedByLoginAfterAReload(t *testing.T) {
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
	if err := docker.EnsureImage(ctx, "postgres:16"); err != nil {
		t.Fatal(err)
	}
	// Started as before: the image's own command.
	created, err := sdk.ContainerCreate(ctx, &container.Config{Image: "postgres:16",
		Env: []string{"POSTGRES_HOST_AUTH_METHOD=trust"}}, nil, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = sdk.ContainerRemove(context.Background(), created.ID, container.RemoveOptions{Force: true, RemoveVolumes: true})
	})
	if err := sdk.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
		t.Fatal(err)
	}
	psql := func(user, statement string) error {
		_, err := docker.ExecInContainerStdin(ctx, created.ID,
			[]string{"psql", "-h", "127.0.0.1", "-U", user, "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-f", "-"}, statement)
		return err
	}
	for psql("postgres", "SELECT 1;") != nil {
		select {
		case <-ctx.Done():
			t.Fatal("postgres never answered")
		case <-time.After(500 * time.Millisecond):
		}
	}
	if err := psql("postgres", "CREATE ROLE excalibase_app LOGIN;"); err != nil {
		t.Fatal(err)
	}
	pg := provisioner.NewDockerPostgreSQLProvisioner(docker)
	if changed, err := pg.SetLogLinePrefix(ctx, created.ID); err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	time.Sleep(time.Second)
	if changed, err := pg.SetLogLinePrefix(ctx, created.ID); err != nil || changed {
		t.Fatalf("a second pass: changed=%v err=%v", changed, err)
	}
	_ = psql("excalibase_app", "SELECT /* excalibase:platform */ customer_missing\nFROM nowhere;")
	_ = psql("postgres", "SELECT /* excalibase:platform */ platform_marked_missing;")
	_ = psql("postgres", "SELECT platform_unmarked_missing;")
	time.Sleep(time.Second)

	stream, err := sdk.ContainerLogs(ctx, created.ID, container.LogsOptions{ShowStdout: true, ShowStderr: true})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	var out strings.Builder
	if _, err := stdcopy.StdCopy(&out, &out, io.LimitReader(stream, 1<<20)); err != nil {
		t.Fatal(err)
	}
	var shown []string
	for _, line := range strings.Split(out.String(), "\n") {
		if text, ok := customerLogLine(line, true); ok {
			shown = append(shown, text)
		}
	}
	read := strings.Join(shown, "\n")
	for _, want := range []string{"excalibase_app ERROR:", "excalibase_app STATEMENT:  SELECT /* excalibase:platform */ customer_missing"} {
		if !strings.Contains(read, want) {
			t.Errorf("not shown: %q", want)
		}
	}
	for _, gone := range []string{"platform_marked_missing", "platform_unmarked_missing"} {
		if !strings.Contains(out.String(), gone) {
			t.Errorf("the test proves nothing: %q was never logged", gone)
		}
		if strings.Contains(read, gone) {
			t.Errorf("shown: %q", gone)
		}
	}
	if t.Failed() {
		t.Log(out.String())
	}
}
