//go:build integration

package provisioner

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1273: a new database keeps its data in a named volume, which outlives a container removed by
// hand, is never taken over by a later container, and goes when the platform removes the database.

var volumeTestImage = imagepull.Mirrored(testimages.Postgres16)

// platformEngine is the engine as a single host's platform reaches it: through the engine proxy.
func platformEngine(t *testing.T) (*client.Client, *RealDockerClient) {
	t.Helper()
	direct, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = direct.Close() })
	socket := strings.TrimPrefix(client.DefaultDockerHost, "unix://")
	if host, ok := strings.CutPrefix(os.Getenv("DOCKER_HOST"), "unix://"); ok {
		socket = host
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "unix", socket)
	}}
	policy := engineproxy.Policy{ManagedLabel: engineproxy.ManagedLabel, ContainerPrefix: "excalibase-",
		VolumePrefix: MySQLVolumePrefix, PortBindIPs: []string{"127.0.0.1"}}
	proxy := httptest.NewServer(engineproxy.NewHandler(policy, &url.URL{Scheme: "http", Host: "engine"}, transport))
	t.Cleanup(proxy.Close)
	platform, err := NewRealDockerClient(DockerClientOptions{Host: "tcp://" + strings.TrimPrefix(proxy.URL, "http://")})
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.EnsureImage(context.Background(), volumeTestImage); err != nil {
		t.Fatal(err)
	}
	return direct, platform
}

func databaseSpec(project string) ContainerSpec {
	return ContainerSpec{Name: DatabaseContainerName(project), Image: volumeTestImage, Project: project,
		DataVolume: PostgresDataMount, Env: map[string]string{"POSTGRES_PASSWORD": NewOwnerPassword()}}
}

// newTestProject names a project of this run and removes whatever the test left of it.
func newTestProject(t *testing.T, direct *client.Client) string {
	t.Helper()
	project := "it1273-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	t.Cleanup(func() {
		_ = direct.ContainerRemove(context.Background(), DatabaseContainerName(project), container.RemoveOptions{Force: true, RemoveVolumes: true})
		for _, name := range DataVolumeNames(project) {
			_ = direct.VolumeRemove(context.Background(), name, true)
		}
	})
	return project
}

func mountedVolume(t *testing.T, direct *client.Client, id string) string {
	t.Helper()
	inspected, err := direct.ContainerInspect(context.Background(), id)
	if err != nil || len(inspected.Mounts) != 1 {
		t.Fatalf("mounts of %s: %+v %v", id, inspected.Mounts, err)
	}
	return inspected.Mounts[0].Name
}

func volumeExists(t *testing.T, direct *client.Client, name string) bool {
	t.Helper()
	_, err := direct.VolumeInspect(context.Background(), name)
	return err == nil
}

func TestADatabaseVolumeOutlivesAHandRemovedContainerAndIsNeverTakenOver(t *testing.T) {
	ctx := context.Background()
	direct, platform := platformEngine(t)
	project := newTestProject(t, direct)

	first, err := CreateOnNewDataVolume(ctx, platform, databaseSpec(project))
	if err != nil {
		t.Fatal(err)
	}
	old := mountedVolume(t, direct, first)
	if old != DataVolumeNames(project)[0] {
		t.Fatalf("mounted %q, want the project's volume", old)
	}
	// What `docker rm -v` and a prune of containers do: anonymous volumes go or are orphaned, this stays.
	if err := direct.ContainerRemove(ctx, first, container.RemoveOptions{Force: true, RemoveVolumes: true}); err != nil {
		t.Fatal(err)
	}
	if !volumeExists(t, direct, old) {
		t.Fatal("the data went with the container")
	}
	second, err := CreateOnNewDataVolume(ctx, platform, databaseSpec(project))
	if err != nil {
		t.Fatal(err)
	}
	if got := mountedVolume(t, direct, second); got == old {
		t.Fatalf("a new database took over the volume %s", old)
	}
	if err := direct.ContainerRemove(ctx, second, container.RemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateOnNewDataVolume(ctx, platform, databaseSpec(project)); err == nil {
		t.Fatal("with both names taken a third database must be refused")
	}
	if err := RemoveDataVolumes(ctx, platform, project); err != nil {
		t.Fatal(err)
	}
	for _, name := range DataVolumeNames(project) {
		if volumeExists(t, direct, name) {
			t.Errorf("%s is left behind", name)
		}
	}
}

func TestRemovingADatabaseRemovesItsDataVolumeAndNoOtherNamedOne(t *testing.T) {
	ctx := context.Background()
	direct, platform := platformEngine(t)
	project := newTestProject(t, direct)
	id, err := CreateOnNewDataVolume(ctx, platform, databaseSpec(project))
	if err != nil {
		t.Fatal(err)
	}
	data := mountedVolume(t, direct, id)
	if err := platform.RemoveContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	if volumeExists(t, direct, data) {
		t.Fatalf("%s is orphaned", data)
	}

	// A named volume that is not a database's data, as MySQL's and an app's are, stays.
	other := MySQLVolumePrefix + project + "-pgdata-keep"
	labels := map[string]string{engineproxy.ManagedLabel: "true", projectLabel: project}
	if _, err := direct.VolumeCreate(ctx, volume.CreateOptions{Name: other, Labels: labels}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = direct.VolumeRemove(context.Background(), other, true) })
	spec := databaseSpec(project)
	spec.DataVolumeName = other
	id, err = platform.CreateContainerSpec(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.RemoveContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	if !volumeExists(t, direct, other) {
		t.Fatal("a volume that is not a database's data was removed")
	}
}

// A recreate leaves two containers on one volume for a moment: removing the old one keeps the data.
func TestRemovingOneOfTwoContainersOnAVolumeKeepsIt(t *testing.T) {
	ctx := context.Background()
	direct, platform := platformEngine(t)
	project := newTestProject(t, direct)
	first, err := CreateOnNewDataVolume(ctx, platform, databaseSpec(project))
	if err != nil {
		t.Fatal(err)
	}
	data := mountedVolume(t, direct, first)
	successor := databaseSpec(project)
	successor.Name, successor.DataVolumeName = successor.Name+"-next", data
	second, err := platform.CreateContainerSpec(ctx, successor)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = direct.ContainerRemove(context.Background(), successor.Name, container.RemoveOptions{Force: true})
	})
	if err := platform.RemoveContainer(ctx, first); err != nil {
		t.Fatalf("removing the replaced container: %v", err)
	}
	if !volumeExists(t, direct, data) || mountedVolume(t, direct, second) != data {
		t.Fatal("the successor lost the data volume")
	}
}
