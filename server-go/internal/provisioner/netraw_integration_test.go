//go:build integration

package provisioner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/docker/go-connections/nat"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-683 on a real engine: a tenant database made before NET_RAW was dropped is found, and recreated on the
// same data, same host port and same networks, without NET_RAW; a stopped one stays stopped; a failure puts
// everything back.

type legacyHarness struct {
	t       *testing.T
	dc      *RealDockerClient
	netName string
	project string
}

// harnessLabel keeps these containers out of sight of an Excalibase installed on the same engine: its engine
// proxy starts every exited container marked as managed that it did not stop itself, the one set aside here
// included, which then takes the published port back before the replacement can (EXC-1233).
const harnessLabel = "excalibase.it-netraw"

func newLegacyHarness(t *testing.T) *legacyHarness {
	t.Helper()
	managed := excalibaseLabel
	excalibaseLabel = harnessLabel
	t.Cleanup(func() { excalibaseLabel = managed }) // registered first, so it runs after the removal below
	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000_000)
	h := &legacyHarness{t: t, netName: "it-netraw-net-" + suffix, project: "itnr" + suffix}
	probe := requireDocker(t)
	created, err := probe.c.NetworkCreate(context.Background(), h.netName, network.CreateOptions{Driver: "bridge"})
	if err != nil {
		t.Fatalf("create network: %v", err)
	}
	_ = created
	probe.Close()
	dc, err := NewRealDockerClient(DockerClientOptions{Network: h.netName})
	if err != nil {
		t.Fatalf("docker: %v", err)
	}
	h.dc = dc
	t.Cleanup(func() {
		ctx := context.Background()
		list, _ := dc.managedContainers(ctx)
		for _, one := range list {
			if one.Config.Labels[projectLabel] == h.project {
				_ = dc.RemoveContainer(ctx, one.ID)
			}
		}
		_ = dc.c.NetworkRemove(ctx, h.netName)
		dc.Close()
	})
	return h
}

func (h *legacyHarness) dbName() string { return "excalibase-" + h.project + "-postgres" }

// postgresPort is the port the legacy database publishes.
const postgresPort = nat.Port("5432/tcp")

// legacyDatabase creates a Postgres container as provisioning did before NET_RAW was dropped, and starts it.
func (h *legacyHarness) legacyDatabase() string {
	h.t.Helper()
	ctx := context.Background()
	if err := h.dc.ensureImage(ctx, testimages.Postgres17); err != nil {
		h.t.Fatalf("image: %v", err)
	}
	created, err := h.dc.c.ContainerCreate(ctx, &container.Config{
		Image: testimages.Postgres17, Env: []string{"POSTGRES_PASSWORD=pw", "POSTGRES_DB=app"},
		Labels:       map[string]string{excalibaseLabel: "true", projectLabel: h.project},
		ExposedPorts: nat.PortSet{postgresPort: {}},
	}, &container.HostConfig{
		PortBindings:  nat.PortMap{postgresPort: {{HostIP: "127.0.0.1", HostPort: freeHostPort(h.t)}}},
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
		Resources:     container.Resources{Memory: 512 << 20, MemorySwap: 512 << 20},
	}, networkingConfig(h.netName), nil, h.dbName())
	if err != nil {
		h.t.Fatalf("create legacy database: %v", err)
	}
	if err := h.dc.StartContainer(ctx, created.ID); err != nil {
		h.t.Fatalf("start: %v", err)
	}
	h.waitPostgres(created.ID)
	return created.ID
}

func (h *legacyHarness) waitPostgres(id string) {
	h.t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		// The official image restarts Postgres once after initialising; two answers in a row mean it is the final one.
		if h.exec(id, "pg_isready", "-U", "postgres") == nil {
			time.Sleep(2 * time.Second)
			if h.exec(id, "pg_isready", "-U", "postgres") == nil {
				return
			}
		}
		time.Sleep(time.Second)
	}
	h.t.Fatalf("postgres in %s never answered", id)
}

func (h *legacyHarness) exec(id string, cmd ...string) error {
	_, err := h.execOut(id, cmd...)
	return err
}

func (h *legacyHarness) execOut(id string, cmd ...string) (string, error) {
	ctx := context.Background()
	created, err := h.dc.c.ContainerExecCreate(ctx, id, container.ExecOptions{Cmd: cmd, AttachStdout: true, AttachStderr: true})
	if err != nil {
		return "", err
	}
	attached, err := h.dc.c.ContainerExecAttach(ctx, created.ID, container.ExecAttachOptions{})
	if err != nil {
		return "", err
	}
	defer attached.Close()
	var out, errOut bytes.Buffer
	_, _ = stdcopy.StdCopy(&out, &errOut, attached.Reader)
	inspected, err := h.dc.c.ContainerExecInspect(ctx, created.ID)
	if err != nil {
		return "", err
	}
	if inspected.ExitCode != 0 {
		return out.String(), fmt.Errorf("exit %d: %s%s", inspected.ExitCode, out.String(), errOut.String())
	}
	return strings.TrimSpace(out.String()), nil
}

func (h *legacyHarness) sql(id, statement string) string {
	h.t.Helper()
	out, err := h.execOut(id, "psql", "-U", "postgres", "-d", "app", "-tA", "-c", statement)
	if err != nil {
		h.t.Fatalf("psql %q: %v", statement, err)
	}
	return out
}

func (h *legacyHarness) inspect(name string) container.InspectResponse {
	h.t.Helper()
	found, err := h.dc.c.ContainerInspect(context.Background(), name)
	if err != nil {
		h.t.Fatalf("inspect %s: %v", name, err)
	}
	return found
}

func (h *legacyHarness) leftovers() []string {
	h.t.Helper()
	all, err := h.dc.managedContainers(context.Background())
	if err != nil {
		h.t.Fatal(err)
	}
	var names []string
	for _, one := range all {
		if one.Config.Labels[projectLabel] == h.project {
			names = append(names, containerName(one))
		}
	}
	return names
}

func TestRecreateWithoutNetRawKeepsTheDataOnARealEngine(t *testing.T) {
	h := newLegacyHarness(t)
	ctx := context.Background()
	oldID := h.legacyDatabase()
	h.sql(oldID, "create table survivors (id int primary key, note text)")
	h.sql(oldID, "insert into survivors values (1, 'before'), (2, 'also before')")
	if err := h.exec(oldID, "sh", "-c", "mkdir -p "+WALArchiveDir+" && echo segment > "+WALArchiveDir+"/000000010000000000000001"); err != nil {
		t.Fatalf("seed the WAL archive: %v", err)
	}
	before := h.inspect(h.dbName())
	if before.Config.Labels["excalibase.managed"] != "" {
		t.Fatal("an Excalibase on this engine would adopt this database and start it again mid-recreate")
	}
	// The positive control for the kernel check after the recreate: a field that always read zero would pass it.
	if !h.kernelAllowsNetRaw(oldID) {
		t.Fatal("the legacy container's bounding set lacks CAP_NET_RAW: the check after the recreate would prove nothing")
	}
	listed, err := h.dc.ContainersWithNetRaw(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !containsNamed(listed, h.dbName()) {
		t.Fatalf("a database holding NET_RAW was not listed: %v", listed)
	}
	if err := h.dc.RecreateWithoutNetRaw(ctx, h.dbName()); err != nil {
		t.Fatalf("recreate: %v", err)
	}
	after := h.inspect(h.dbName())
	h.requireSameSettings(before, after, oldID)
	h.requireDataKept(after.ID)
	if got := h.leftovers(); len(got) != 1 {
		t.Fatalf("containers left behind: %v", got)
	}
	again, err := h.dc.ContainersWithNetRaw(ctx)
	if err != nil || containsNamed(again, h.dbName()) {
		t.Fatalf("still listed after the recreate: %v %v", again, err)
	}
	// Idempotent: asking again changes nothing.
	if err := h.dc.RecreateWithoutNetRaw(ctx, h.dbName()); err != nil || h.inspect(h.dbName()).ID != after.ID {
		t.Fatalf("a second recreate replaced it again: %v", err)
	}
}

// requireSameSettings checks the replacement runs, has dropped NET_RAW and kept the port, volume and network.
func (h *legacyHarness) requireSameSettings(before, after container.InspectResponse, oldID string) {
	h.t.Helper()
	if after.ID == oldID {
		h.t.Fatal("the container was not replaced")
	}
	if !after.State.Running {
		h.t.Fatal("a running database is not running after the recreate")
	}
	if holdsNetRaw(after.HostConfig) {
		h.t.Fatalf("the replacement still holds NET_RAW: drop %v", after.HostConfig.CapDrop)
	}
	// The kernel's view, not only Docker's settings (the caller checked the legacy container as a positive control).
	if h.kernelAllowsNetRaw(after.ID) {
		h.t.Fatal("the replacement's bounding set still holds CAP_NET_RAW")
	}
	if want, got := before.NetworkSettings.Ports["5432/tcp"][0].HostPort, after.NetworkSettings.Ports["5432/tcp"][0].HostPort; got != want {
		h.t.Fatalf("host port %s became %s", want, got)
	}
	if len(after.Mounts) != 1 || after.Mounts[0].Name != before.Mounts[0].Name {
		h.t.Fatalf("the data volume changed: %v -> %v", before.Mounts[0].Name, after.Mounts)
	}
	if _, joined := after.NetworkSettings.Networks[h.netName]; !joined {
		h.t.Fatal("the replacement left the tenants network")
	}
}

// requireDataKept checks the rows, the unshipped WAL segment and that the replacement takes writes.
func (h *legacyHarness) requireDataKept(id string) {
	h.t.Helper()
	if got := h.sql(id, "select string_agg(note, ',' order by id) from survivors"); got != "before,also before" {
		h.t.Fatalf("data after the recreate: %q", got)
	}
	if err := h.exec(id, "grep", "-q", "segment", WALArchiveDir+"/000000010000000000000001"); err != nil {
		h.t.Fatalf("a WAL segment not yet shipped did not reach the replacement: %v", err)
	}
	h.sql(id, "insert into survivors values (3, 'after')")
	if got := h.sql(id, "select count(*) from survivors"); got != "3" {
		h.t.Fatalf("the replacement does not take writes: %q", got)
	}
}

func TestRecreateWithoutNetRawKeepsAStoppedDatabaseStopped(t *testing.T) {
	h := newLegacyHarness(t)
	ctx := context.Background()
	oldID := h.legacyDatabase()
	h.sql(oldID, "create table kept (v text)")
	h.sql(oldID, "insert into kept values ('while stopped')")
	if err := h.dc.StopContainer(ctx, oldID); err != nil {
		t.Fatal(err)
	}
	if err := h.dc.RecreateWithoutNetRaw(ctx, h.dbName()); err != nil {
		t.Fatalf("recreate: %v", err)
	}
	after := h.inspect(h.dbName())
	if after.State.Running {
		t.Fatal("a stopped database was started")
	}
	if holdsNetRaw(after.HostConfig) {
		t.Fatal("the replacement still holds NET_RAW")
	}
	if err := h.dc.StartContainer(ctx, after.ID); err != nil {
		t.Fatal(err)
	}
	h.waitPostgres(after.ID)
	if got := h.sql(after.ID, "select v from kept"); got != "while stopped" {
		t.Fatalf("data after the recreate: %q", got)
	}
}

func TestRecreateWithoutNetRawPutsEverythingBackWhenTheReplacementDoesNotServe(t *testing.T) {
	h := newLegacyHarness(t)
	ctx := context.Background()
	oldID := h.legacyDatabase()
	h.sql(oldID, "create table intact (v text)")
	h.sql(oldID, "insert into intact values ('still here')")
	readyOverride = func(context.Context, string, string) error { return errors.New("the replacement does not answer") }
	t.Cleanup(func() { readyOverride = nil })

	err := h.dc.RecreateWithoutNetRaw(ctx, h.dbName())
	if err == nil || !strings.Contains(err.Error(), "undone") {
		t.Fatalf("a failed recreate said %v", err)
	}
	back := h.inspect(h.dbName())
	if back.ID != oldID || !back.State.Running {
		t.Fatalf("the original is not back and running: id %s running %v", back.ID, back.State.Running)
	}
	if got := h.leftovers(); len(got) != 1 || got[0] != h.dbName() {
		t.Fatalf("containers left behind: %v", got)
	}
	h.waitPostgres(oldID)
	if got := h.sql(oldID, "select v from intact"); got != "still here" {
		t.Fatalf("data after the rollback: %q", got)
	}
}

func TestRecreateWithoutNetRawReplacesWhatRunsInTheDatabasesNetwork(t *testing.T) {
	h := newLegacyHarness(t)
	ctx := context.Background()
	oldID := h.legacyDatabase()
	// A stand-in gateway: listens on the gateway's port so the recreate's readiness check has something to find.
	listen := fmt.Sprintf(`use IO::Socket::INET; my $s = IO::Socket::INET->new(Listen => 5, LocalPort => %d, ReuseAddr => 1) or die; sleep 100000 while 1`, config.DocumentDBGatewayPort)
	gateway := "excalibase-" + h.project + "-documentdb"
	created, err := h.dc.c.ContainerCreate(ctx, &container.Config{
		Image: testimages.Postgres17, Entrypoint: []string{"perl", "-e", listen}, Labels: map[string]string{excalibaseLabel: "true", projectLabel: h.project},
	}, &container.HostConfig{NetworkMode: container.NetworkMode("container:" + h.dbName())}, nil, nil, gateway)
	if err != nil {
		t.Fatalf("create the gateway: %v", err)
	}
	if err := h.dc.StartContainer(ctx, created.ID); err != nil {
		t.Fatal(err)
	}
	listed, err := h.dc.ContainersWithNetRaw(ctx)
	if err != nil || !containsNamed(listed, gateway) {
		t.Fatalf("a container in a tenant database's namespace was not listed: %v %v", listed, err)
	}
	if err := h.dc.RecreateWithoutNetRaw(ctx, h.dbName()); err != nil {
		t.Fatalf("recreate: %v", err)
	}
	db, gw := h.inspect(h.dbName()), h.inspect(gateway)
	if !gw.State.Running || holdsNetRaw(gw.HostConfig) || joinsNetnsOf(gw.HostConfig) != db.ID {
		t.Fatalf("the gateway: running %v netns %q drop %v", gw.State.Running, joinsNetnsOf(gw.HostConfig), gw.HostConfig.CapDrop)
	}
	if db.ID == oldID {
		t.Fatal("the database was not replaced")
	}
	dbAddress, err := h.execOut(db.ID, "hostname", "-i")
	if err != nil {
		t.Fatal(err)
	}
	if gwAddress, err := h.execOut(gw.ID, "hostname", "-i"); err != nil || gwAddress != dbAddress {
		t.Fatalf("the gateway is not in the new database's namespace: %q vs %q (%v)", gwAddress, dbAddress, err)
	}
	if got := h.leftovers(); len(got) != 2 {
		t.Fatalf("containers left behind: %v", got)
	}
}

// freeHostPort is a port nothing listens on, held explicitly as provisioning holds a project's.
func freeHostPort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
}

func containsNamed(list []NetRawContainer, name string) bool {
	for _, one := range list {
		if one.Name == name {
			return true
		}
	}
	return false
}

// kernelAllowsNetRaw reads the bounding set of PID 1: what the container was given and nothing in it can exceed.
// Not the effective set: the official postgres image's PID 1 runs as an unprivileged user, whose is empty anyway.
func (h *legacyHarness) kernelAllowsNetRaw(id string) bool {
	h.t.Helper()
	bounding, err := h.execOut(id, "sh", "-c", `awk '/^CapBnd/ {print $2}' /proc/1/status`)
	if err != nil {
		h.t.Fatalf("read capabilities: %v", err)
	}
	bits, err := strconv.ParseUint(strings.TrimSpace(bounding), 16, 64)
	if err != nil {
		h.t.Fatalf("capabilities %q: %v", bounding, err)
	}
	return bits&(1<<13) != 0 // CAP_NET_RAW
}
