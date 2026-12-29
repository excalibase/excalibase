package service

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil/proxyexec"
)

// EXC-1213 on a single host: the same walk over every engine call.

// engineIDs gives each container the id an engine would.
type engineIDs struct {
	ids  map[string]string
	born int
}

func newEngineIDs() *engineIDs { return &engineIDs{ids: map[string]string{}} }

func (c *engineIDs) create(name string) {
	c.born++
	c.ids[name] = fmt.Sprintf("c%d", c.born)
}

// faultyPostgresHost is a single host running a Postgres or DocumentDB project.
type faultyPostgresHost struct {
	*recordingDocker
	*faults
	containers *engineIDs
	running    map[string]bool
	// cannotStart refuses every start; removals counts what was removed.
	cannotStart bool
	removals    int
	noLogin     [2]bool
}

func (h *faultyPostgresHost) ExecInContainerStdin(ctx context.Context, id string, cmd []string, in string) (string, error) {
	out, err := h.execFaulty(ctx, id, cmd, in)
	if err != nil {
		return out, err
	}
	yes := map[bool]string{true: "t\n", false: "f\n"}
	switch in {
	case closeHBASQL:
		h.noLogin[0] = true
	case reopenHBASQL:
		h.noLogin[0] = false
	case admitHBASQL:
		h.noLogin = [2]bool{}
	case hbaOpenSQL:
		return yes[!h.noLogin[0]], err
	case hbaAdmittedSQL:
		return yes[!h.noLogin[1]], err
	}
	return out, err
}

func (h *faultyPostgresHost) CreateContainer(ctx context.Context, name, image string, env, ports map[string]string, limits provisioner.ContainerLimits) (string, error) {
	return h.CreateContainerSpec(ctx, provisioner.ContainerSpec{Name: name, Image: image, Env: env, Ports: ports, Limits: limits})
}

func (h *faultyPostgresHost) CreateContainerSpec(ctx context.Context, spec provisioner.ContainerSpec) (string, error) {
	if err := h.fail("CreateContainer " + spec.Name); err != nil {
		return "", err
	}
	h.containers.create(spec.Name)
	if spec.Name == provisioner.DatabaseContainerName("dk-1") {
		h.noLogin = [2]bool{false, true}
	}
	return h.recordingDocker.CreateContainerSpec(ctx, spec)
}

func (h *faultyPostgresHost) StartContainer(ctx context.Context, id string) error {
	if err := h.fail("StartContainer " + id); err != nil {
		return err
	}
	if h.cannotStart {
		return errRestoreCut
	}
	// The engine takes a container by its id or its name.
	for name, uid := range h.containers.ids {
		if uid == id {
			h.running[name] = true
		}
	}
	h.running[id] = true
	return h.recordingDocker.StartContainer(ctx, id)
}

func (h *faultyPostgresHost) RemoveContainer(_ context.Context, id string) error {
	err := h.fail("RemoveContainer " + id)
	if err == nil || h.carried {
		if h.containers.ids[id] != "" {
			h.removals++
			// What refused to start went with its container.
			h.cannotStart = false
		}
		delete(h.containers.ids, id)
		delete(h.running, id)
	}
	return err
}

func (h *faultyPostgresHost) ContainerState(_ context.Context, id string) (provisioner.ContainerState, error) {
	if err := h.fail("ContainerState " + id); err != nil {
		return provisioner.ContainerState{}, err
	}
	uid, found := h.containers.ids[id]
	return provisioner.ContainerState{ID: uid, Found: found, Running: h.running[id]}, nil
}

func (h *faultyPostgresHost) ContainerStatus(ctx context.Context, id string) (string, error) {
	state, err := h.ContainerState(ctx, id)
	switch {
	case err != nil:
		return "", err
	case !state.Found:
		return "not_found", nil
	}
	return "running", nil
}

func (h *faultyPostgresHost) CopyToContainer(ctx context.Context, id, dst string, content io.Reader) error {
	if err := h.fail("CopyToContainer " + id); err != nil {
		return err
	}
	return h.recordingDocker.CopyToContainer(ctx, id, dst, content)
}

func (h *faultyPostgresHost) CopyFromContainer(ctx context.Context, id, src string) (io.ReadCloser, error) {
	if err := h.fail("CopyFromContainer " + id); err != nil {
		return nil, err
	}
	if src == "/walarchive" {
		var empty bytes.Buffer
		_ = tar.NewWriter(&empty).Close()
		return io.NopCloser(&empty), nil
	}
	return h.recordingDocker.CopyFromContainer(ctx, id, src)
}

func (h *faultyPostgresHost) WaitForHealthy(ctx context.Context, id string) error {
	if err := h.fail("WaitForHealthy " + id); err != nil {
		return err
	}
	return h.recordingDocker.WaitForHealthy(ctx, id)
}

func (h *faultyPostgresHost) ExecInContainer(ctx context.Context, id string, cmd []string) (int, error) {
	proxyexec.Check(cmd)
	// A probe is asked until a deadline of minutes, so it fails only once.
	if err := h.fail("Exec " + id); err != nil && h.seen == h.at {
		return 0, err
	}
	return h.recordingDocker.ExecInContainer(ctx, id, cmd)
}

func (h *faultyPostgresHost) execFaulty(ctx context.Context, id string, cmd []string, stdin string) (string, error) {
	proxyexec.Check(cmd)
	if err := h.fail("ExecStdin " + id); err != nil {
		return "", err
	}
	return h.recordingDocker.ExecInContainerStdin(ctx, id, cmd, stdin)
}

// faultyPlans and faultyPorts put the platform's own reads in the walk.
type faultyPlans struct {
	RestorePlanSource
	*faults
}

func (p faultyPlans) RestorePlan(ctx context.Context, inst *domain.DatabaseInstance) (RestorePlan, error) {
	if err := p.fail("RestorePlan"); err != nil {
		return RestorePlan{}, err
	}
	return p.RestorePlanSource.RestorePlan(ctx, inst)
}

type faultyPorts struct {
	*heldPorts
	*faults
}

func (p faultyPorts) Allocate(ctx context.Context, projectID string) (int, error) {
	if err := p.fail("AllocatePort"); err != nil {
		return 0, err
	}
	return p.heldPorts.Allocate(ctx, projectID)
}

func (p faultyPorts) AllocateMongo(ctx context.Context, projectID string) (int, error) {
	if err := p.fail("AllocateMongoPort"); err != nil {
		return 0, err
	}
	return p.heldPorts.AllocateMongo(ctx, projectID)
}

func hostPostgresCutRestore(documentDB bool) func(*testing.T) *cutRestore {
	return func(t *testing.T) *cutRestore {
		t.Helper()
		f := newDocumentDBInPlaceFixture(t)
		// The safety backup is a real base backup, so a rollback can read it.
		f.adapter.runner.(*fakeBackupRunner).payload = minimalGzippedTar(t)
		shortHostWaits(t)
		f.adapter.SetRestoreReadyTimeout(20 * time.Millisecond)
		store := f.adapter.instances
		inst, _ := store.FindByProjectID("dk-1")
		inst.DocumentDB, inst.BackupEnabled = documentDB, boolPtr(true)
		if err := store.Update(inst); err != nil {
			t.Fatal(err)
		}
		database, gateway := provisioner.DatabaseContainerName("dk-1"), provisioner.DocumentDBGatewayName("dk-1")
		host := &faultyPostgresHost{recordingDocker: f.docker, faults: &faults{}, containers: newEngineIDs(), running: map[string]bool{database: true}}
		host.containers.create(database)
		original := host.containers.ids[database]
		if documentDB {
			host.containers.create(gateway)
			host.running[gateway] = true
		}
		host.intact = func() bool {
			return host.containers.ids[database] == original && host.running[database] &&
				(!documentDB || host.running[gateway])
		}
		f.adapter.SetDockerClient(host)
		f.adapter.SetHostPorts(faultyPorts{heldPorts: f.ports, faults: host.faults})
		f.adapter.SetRestorePlanSource(faultyPlans{RestorePlanSource: enterprisePlan(), faults: host.faults})
		world := &inPlaceWorld{instances: store}
		return &cutRestore{
			faults:  host.faults,
			present: func() bool { return host.containers.ids[database] != "" && host.running[database] },
			cluster: f.adapter, world: world,
			restorer: NewInPlaceRestore(InPlaceRestoreConfig{Projects: world, Instances: store,
				Probe: runningProbe(func() bool { return host.running[database] })}),
			request: domain.RestoreRequest{Mode: domain.RestoreModeInPlace, ConfirmReplace: true, TargetProjectID: "dk-1"},
		}
	}
}

// faultyMySQLHost is a single host running a MySQL project: a container over
// a named volume that holds the data.
type faultyMySQLHost struct {
	*hostEngine
	*faults
	containers *engineIDs
	// emptied counts the times the data volume was removed.
	emptied int
}

func (h *faultyMySQLHost) CreateContainerSpec(ctx context.Context, spec provisioner.ContainerSpec) (string, error) {
	if err := h.fail("CreateContainer " + spec.Name); err != nil {
		return "", err
	}
	h.containers.create(spec.Name)
	return h.hostEngine.CreateContainerSpec(ctx, spec)
}

func (h *faultyMySQLHost) CreateContainer(ctx context.Context, name, image string, env, ports map[string]string, limits provisioner.ContainerLimits) (string, error) {
	return h.CreateContainerSpec(ctx, provisioner.ContainerSpec{Name: name, Image: image, Env: env, Ports: ports, Limits: limits})
}

func (h *faultyMySQLHost) StartContainer(ctx context.Context, id string) error {
	if err := h.fail("StartContainer " + id); err != nil {
		return err
	}
	return h.hostEngine.StartContainer(ctx, id)
}

func (h *faultyMySQLHost) StopContainer(ctx context.Context, id string) error {
	if err := h.fail("StopContainer " + id); err != nil {
		return err
	}
	return h.hostEngine.StopContainer(ctx, id)
}

func (h *faultyMySQLHost) RemoveContainer(ctx context.Context, id string) error {
	err := h.fail("RemoveContainer " + id)
	if err == nil || h.carried {
		_ = h.hostEngine.RemoveContainer(ctx, id)
	}
	return err
}

func (h *faultyMySQLHost) RemoveVolume(ctx context.Context, name string) error {
	err := h.fail("RemoveVolume " + name)
	if err == nil || h.carried {
		h.emptied++
		if removeErr := h.hostEngine.RemoveVolume(ctx, name); removeErr != nil {
			return removeErr
		}
	}
	return err
}

func (h *faultyMySQLHost) VolumeLabels(ctx context.Context, name string) (map[string]string, error) {
	if err := h.fail("VolumeLabels " + name); err != nil {
		return nil, err
	}
	return h.hostEngine.VolumeLabels(ctx, name)
}

func (h *faultyMySQLHost) ContainerStatus(ctx context.Context, id string) (string, error) {
	if err := h.fail("ContainerStatus " + id); err != nil {
		return "", err
	}
	return h.hostEngine.ContainerStatus(ctx, id)
}

func (h *faultyMySQLHost) ContainerState(ctx context.Context, id string) (provisioner.ContainerState, error) {
	if err := h.fail("ContainerState " + id); err != nil {
		return provisioner.ContainerState{}, err
	}
	state, err := h.hostEngine.ContainerState(ctx, id)
	state.ID = h.containers.ids[id]
	return state, err
}

func (h *faultyMySQLHost) CopyToContainer(ctx context.Context, id, dst string, content io.Reader) error {
	if err := h.fail("CopyToContainer " + id); err != nil {
		return err
	}
	return h.hostEngine.CopyToContainer(ctx, id, dst, content)
}

func (h *faultyMySQLHost) ExecInContainerStdin(ctx context.Context, id string, cmd []string, stdin string) (string, error) {
	proxyexec.Check(cmd)
	if err := h.fail("ExecStdin " + id); err != nil {
		return "", err
	}
	return h.hostEngine.ExecInContainerStdin(ctx, id, cmd, stdin)
}

func hostMySQLCutRestore(t *testing.T) *cutRestore {
	t.Helper()
	f := newHostBackupFixture(t)
	shortHostWaits(t)
	if _, err := f.adapter.TriggerManual(context.Background(), f.inst); err != nil {
		t.Fatal(err)
	}
	f.tick(time.Minute)
	const container, volume = "excalibase-p1-mysql", "excalibase-vol-p1-mysql"
	f.engine.volumes[volume] = true
	host := &faultyMySQLHost{hostEngine: f.engine, faults: &faults{}, containers: newEngineIDs()}
	host.containers.create(container)
	host.intact = func() bool { return host.emptied == 0 && f.engine.volumes[volume] && f.engine.containers[container] }
	mysql := provisioner.NewDockerMySQLProvisioner(host)
	poll := provisioner.NewPoller(time.Millisecond, 50*time.Millisecond)
	mysql.SetPollers(poll, poll)
	f.adapter.docker, f.adapter.mysql = host, mysql
	f.adapter.uploader = faultyListing{S3Uploader: f.adapter.uploader, faults: host.faults}
	f.adapter.SetRestorePlanSource(faultyPlans{faults: host.faults, RestorePlanSource: &fakeRestorePlans{plan: RestorePlan{Tier: domain.Free, Config: config.TierConfig{Instances: 1, Memory: "1Gi", CPU: "1"}}}})
	world := &inPlaceWorld{instances: f.adapter.instances}
	return &cutRestore{
		faults:  host.faults,
		present: func() bool { return f.engine.containers[container] },
		cluster: f.adapter, world: world,
		restorer: NewInPlaceRestore(InPlaceRestoreConfig{Projects: world, Instances: f.adapter.instances,
			Probe: runningProbe(func() bool { return f.engine.containers[container] })}),
		request: domain.RestoreRequest{Mode: domain.RestoreModeInPlace, ConfirmReplace: true, TargetProjectID: "p1",
			BackupID: "20261011-100000"},
	}
}

func shortHostWaits(t *testing.T) {
	t.Helper()
	start, firewall, rollback := restoreStartPoller, restoreFirewallPoller, restoreRollbackFirewallPoller
	short := provisioner.NewPoller(time.Millisecond, 5*time.Millisecond)
	restoreStartPoller, restoreFirewallPoller, restoreRollbackFirewallPoller = short, short, short
	t.Cleanup(func() {
		restoreStartPoller, restoreFirewallPoller, restoreRollbackFirewallPoller = start, firewall, rollback
	})
}

// runningProbe answers a query only when the database's container runs.
type runningProbe func() bool

func (p runningProbe) Probe(context.Context, string) error {
	if !p() {
		return errRestoreCut
	}
	return nil
}

// faultyListing puts the bucket listing in the walk.
type faultyListing struct {
	S3Uploader
	*faults
}

func (l faultyListing) List(ctx context.Context, bucket, prefix string) ([]S3Object, error) {
	if err := l.fail("ListBackups"); err != nil {
		return nil, err
	}
	return l.S3Uploader.List(ctx, bucket, prefix)
}
