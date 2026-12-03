package provisioner

import (
	"slices"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/go-connections/nat"
)

// EXC-683: which tenant containers still hold NET_RAW, and what a replacement keeps of the old one.

func TestHoldsNetRaw(t *testing.T) {
	cases := map[string]struct {
		host *container.HostConfig
		want bool
	}{
		"docker defaults":       {&container.HostConfig{}, true},
		"no config":             {nil, true},
		"net_raw dropped":       {&container.HostConfig{CapDrop: []string{"NET_RAW"}}, false},
		"spelled with CAP_":     {&container.HostConfig{CapDrop: []string{"CAP_NET_RAW"}}, false},
		"lower case":            {&container.HostConfig{CapDrop: []string{"net_raw"}}, false},
		"all dropped":           {&container.HostConfig{CapDrop: []string{"ALL"}}, false},
		"another one dropped":   {&container.HostConfig{CapDrop: []string{"MKNOD"}}, true},
		"privileged, all given": {&container.HostConfig{Privileged: true, CapDrop: []string{"ALL"}}, true},
	}
	for name, c := range cases {
		if got := holdsNetRaw(c.host); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func inspected(name string, host *container.HostConfig, mounts ...container.MountPoint) container.InspectResponse {
	return container.InspectResponse{
		ContainerJSONBase: &container.ContainerJSONBase{Name: "/" + name, ID: "id-" + name, HostConfig: host},
		Config: &container.Config{
			Image: "postgres:17", Env: []string{"POSTGRES_DB=app", "PATH=/usr/bin"}, Cmd: []string{"postgres", "-c", "wal_level=logical"},
			User: "", StopSignal: "SIGINT", Labels: map[string]string{excalibaseLabel: "true", projectLabel: "proj1"},
		},
		Mounts: mounts,
	}
}

func TestSpecFromInspectKeepsWhatTheOldOneHad(t *testing.T) {
	host := &container.HostConfig{
		Resources:    container.Resources{Memory: 512 << 20, NanoCPUs: 1_000_000_000},
		PortBindings: nat.PortMap{"5432/tcp": {{HostIP: "127.0.0.1", HostPort: "30007"}}},
	}
	anonymous := container.MountPoint{Type: mount.TypeVolume, Name: strings.Repeat("ab", 32), Destination: "/var/lib/postgresql/data"}
	spec, err := (&RealDockerClient{}).specFromInspect(inspected("excalibase-p-postgres", host, anonymous), "excalibase-p-postgres-pre-recreate-x1")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Name != "excalibase-p-postgres" || spec.Image != "postgres:17" || spec.Env["POSTGRES_DB"] != "app" ||
		!slices.Equal(spec.Cmd, []string{"postgres", "-c", "wal_level=logical"}) || spec.Ports["5432"] != "30007" ||
		spec.Limits.MemoryBytes != 512<<20 || spec.Limits.NanoCPUs != 1_000_000_000 || spec.Project != "proj1" || spec.StopSignal != "SIGINT" {
		t.Fatalf("spec %+v", spec)
	}
	if spec.VolumesFrom != "excalibase-p-postgres-pre-recreate-x1" || spec.DataVolumeName != "" {
		t.Fatalf("an anonymous data volume is handed over from the old container, not named: %+v", spec)
	}
}

func TestSpecFromInspectKeepsANamedVolumeByName(t *testing.T) {
	named := container.MountPoint{Type: mount.TypeVolume, Name: "excalibase-mysql-proj1", Destination: "/var/lib/mysql"}
	spec, err := (&RealDockerClient{}).specFromInspect(inspected("excalibase-proj1-mysql", &container.HostConfig{}, named), "parked")
	if err != nil {
		t.Fatal(err)
	}
	if spec.DataVolume != "/var/lib/mysql" || spec.DataVolumeName != "excalibase-mysql-proj1" || spec.VolumesFrom != "" {
		t.Fatalf("spec %+v", spec)
	}
}

func TestSpecFromInspectRefusesWhatItCannotCarryOver(t *testing.T) {
	bind := container.MountPoint{Type: mount.TypeBind, Source: "/srv/data", Destination: "/data"}
	two := []container.MountPoint{
		{Type: mount.TypeVolume, Name: "one", Destination: "/a"}, {Type: mount.TypeVolume, Name: "two", Destination: "/b"},
	}
	cases := map[string]container.InspectResponse{
		"a bind mount":      inspected("c", &container.HostConfig{}, bind),
		"two named volumes": inspected("c", &container.HostConfig{}, two...),
		"binds":             inspected("c", &container.HostConfig{Binds: []string{"/x:/y"}}),
		"two host ports":    inspected("c", &container.HostConfig{PortBindings: nat.PortMap{"5432/tcp": {{HostPort: "1"}, {HostPort: "2"}}}}),
		"a udp port":        inspected("c", &container.HostConfig{PortBindings: nat.PortMap{"53/udp": {{HostPort: "1"}}}}),
	}
	for name, old := range cases {
		if _, err := (&RealDockerClient{}).specFromInspect(old, "parked"); err == nil {
			t.Errorf("%s: recreated anyway", name)
		}
	}
}

func TestOtherNetworksAreTheProjectsOwn(t *testing.T) {
	old := inspected("c", &container.HostConfig{})
	old.NetworkSettings = &container.NetworkSettings{Networks: map[string]*network.EndpointSettings{
		"excalibase-tenants": {}, "excalibase-net-proj1": {}, "bridge": {},
	}}
	if got := otherNetworks(old, "excalibase-tenants"); !slices.Equal(got, []string{"excalibase-net-proj1"}) {
		t.Fatalf("networks %v", got)
	}
}

func TestJoinsNetnsOfIsOnlyAContainerMode(t *testing.T) {
	for mode, want := range map[string]string{"container:excalibase-p-postgres": "excalibase-p-postgres", "bridge": "", "excalibase-tenants": "", "default": "", "host": ""} {
		if got := joinsNetnsOf(&container.HostConfig{NetworkMode: container.NetworkMode(mode)}); got != want {
			t.Errorf("%s: %q, want %q", mode, got, want)
		}
	}
	if joinsNetnsOf(nil) != "" {
		t.Error("no config joins nothing")
	}
}

func TestPublishedPortsKeepTheEnginesChoiceWhenNoneWasMade(t *testing.T) {
	host := &container.HostConfig{PortBindings: nat.PortMap{"5432/tcp": {{HostIP: "127.0.0.1", HostPort: ""}}}}
	settings := &container.NetworkSettings{NetworkSettingsBase: container.NetworkSettingsBase{Ports: nat.PortMap{"5432/tcp": {{HostPort: "33000"}}}}}
	got, err := publishedPorts(host, settings)
	if err != nil || got["5432"] != "33000" {
		t.Fatalf("%v %v", got, err)
	}
	if got, _ := publishedPorts(host, nil); got["5432"] != "" {
		t.Fatalf("a stopped one with no choice made keeps none: %v", got)
	}
}

func TestSetAsideContainersAreNotDatabasesToRecreate(t *testing.T) {
	for name, want := range map[string]bool{
		"excalibase-p1-postgres":                       false,
		"excalibase-p1-postgres-pre-recreate-1a2b3c4d": true,
		"excalibase-p1-postgres-pre-upgrade-17":        true,
	} {
		if got := isSetAside(name); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
