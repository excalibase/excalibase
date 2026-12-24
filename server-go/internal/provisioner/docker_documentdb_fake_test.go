package provisioner

import (
	"bytes"
	"context"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"io"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
	"github.com/excalibase/provisioning-poc/internal/testutil/proxyexec"
)

// fakeEngine is a Docker engine in memory where a container's id is its name,
// as the real engine accepts either. It records every call in order.
type fakeEngine struct {
	mu         sync.Mutex
	containers map[string]*fakeContainer
	specs      map[string]ContainerSpec
	calls      []string
	stdin      []string
	copied     map[string][]byte
	// engineIDs makes create return an engine id unlike the name, as a
	// real engine does, so a caller that confuses the two is caught.
	engineIDs bool
	// execCode answers an exec; nil answers 0.
	execCode func(container string, cmd []string) int
	// stdinAnswer answers an exec fed stdin; nil answers "" and no error.
	stdinAnswer func(container string, cmd []string, stdin string) (string, error)
	// failOn makes the named call ("create:<name>", "start:<name>") fail.
	failOn string
	// portBusy is how many starts still fail as a just-freed host port does.
	portBusy int
	clock    time.Time
	// volumes are the named volumes that exist; volumeLabels the labels each
	// was created with, which, as on the engine, a later create never changes.
	volumes      map[string]bool
	volumeLabels map[string]map[string]string
}

type fakeContainer struct {
	running   bool
	startedAt time.Time
}

func newFakeEngine() *fakeEngine {
	return &fakeEngine{
		containers: map[string]*fakeContainer{},
		specs:      map[string]ContainerSpec{},
		copied:     map[string][]byte{},
		volumes:    map[string]bool{},
		clock:      time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC),
	}
}

func (f *fakeEngine) record(call string) error {
	f.calls = append(f.calls, call)
	if f.failOn == call {
		return fmt.Errorf("%s failed", call)
	}
	return nil
}

func (f *fakeEngine) CreateContainer(ctx context.Context, name, image string, env, ports map[string]string, limits ContainerLimits) (string, error) {
	return f.CreateContainerSpec(ctx, ContainerSpec{Name: name, Image: image, Env: env, Ports: ports, Limits: limits})
}

func (f *fakeEngine) CreateContainerSpec(_ context.Context, spec ContainerSpec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("create:" + spec.Name); err != nil {
		return "", err
	}
	if _, taken := f.containers[spec.Name]; taken {
		return "", fmt.Errorf("container name %s is already in use", spec.Name)
	}
	if err := f.proxyAdmitsVolume(spec); err != nil {
		return "", err
	}
	f.containers[spec.Name] = &fakeContainer{}
	f.specs[spec.Name] = spec
	if f.engineIDs {
		return "4f9c2e" + spec.Name, nil
	}
	return spec.Name, nil
}

func (f *fakeEngine) StartContainer(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("start:" + id); err != nil {
		return err
	}
	if f.portBusy > 0 {
		f.portBusy--
		return fmt.Errorf("start container %s: rootlessport listen tcp 127.0.0.1:30001: bind: address already in use", id)
	}
	c, ok := f.containers[id]
	if !ok {
		return fmt.Errorf("no such container %s", id)
	}
	if !c.running {
		f.clock = f.clock.Add(time.Second)
		c.running, c.startedAt = true, f.clock
	}
	return nil
}

func (f *fakeEngine) StopContainer(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("stop:" + id); err != nil {
		return err
	}
	if c, ok := f.containers[id]; ok {
		c.running = false
	}
	return nil
}

func (f *fakeEngine) RemoveContainer(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("remove:" + id); err != nil {
		return err
	}
	delete(f.containers, id)
	return nil
}

func (f *fakeEngine) ContainerStatus(_ context.Context, id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	switch {
	case !ok:
		return containerNotFound, nil
	case c.running:
		return containerRunning, nil
	}
	return "stopped", nil
}

func (f *fakeEngine) ContainerState(_ context.Context, id string) (ContainerState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.containers[id]
	if !ok {
		return ContainerState{}, nil
	}
	return ContainerState{ID: id, Found: true, Running: c.running, StartedAt: c.startedAt}, nil
}

func (f *fakeEngine) WaitForHealthy(context.Context, string) error { return nil }

func (f *fakeEngine) ExecInContainer(_ context.Context, id string, cmd []string) (int, error) {
	proxyexec.Check(cmd)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "exec:"+id+":"+cmd[0])
	if f.execCode != nil {
		return f.execCode(id, cmd), nil
	}
	return 0, nil
}

func (f *fakeEngine) ExecInContainerStdin(_ context.Context, id string, cmd []string, stdin string) (string, error) {
	proxyexec.Check(cmd)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("stdin:" + id); err != nil {
		return "", err
	}
	f.stdin = append(f.stdin, stdin)
	var out string
	var err error
	if f.stdinAnswer != nil {
		out, err = f.stdinAnswer(id, cmd, stdin)
	}
	// A script that ran prints its end marker.
	if err == nil && strings.Contains(stdin, dbscript.Done) {
		out += dbscript.Done + "\n"
	}
	return out, err
}

func (f *fakeEngine) CopyToContainer(_ context.Context, id, dst string, content io.Reader) error {
	body, err := io.ReadAll(content)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("copy:" + id + ":" + dst); err != nil {
		return err
	}
	f.copied[id+":"+dst] = append(f.copied[id+":"+dst], body...)
	return nil
}

// CopyFromContainer hands back the tar written into a directory above src,
// whose entries the reader filters by name.
func (f *fakeEngine) CopyFromContainer(_ context.Context, id, src string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.containers[id]; ok {
		for dir := path.Dir(src); dir != "/"; dir = path.Dir(dir) {
			if body, ok := f.copied[id+":"+dir]; ok {
				return io.NopCloser(bytes.NewReader(body)), nil
			}
		}
	}
	return io.NopCloser(strings.NewReader("")), fmt.Errorf("copy from %s:%s not faked", id, src)
}

// indexOf is the position of the first call with this prefix, or -1.
func (f *fakeEngine) indexOf(prefix string) int {
	for i, call := range f.calls {
		if strings.HasPrefix(call, prefix) {
			return i
		}
	}
	return -1
}

// proxyAdmitsVolume refuses a create mounting a named volume the engine proxy
// would refuse (EXC-682): missing, unmanaged, or another's.
func (f *fakeEngine) proxyAdmitsVolume(spec ContainerSpec) error {
	if spec.DataVolumeName == "" {
		return nil
	}
	labels, ok := f.volumeLabels[spec.DataVolumeName]
	if !f.volumes[spec.DataVolumeName] || !ok {
		return fmt.Errorf("refused by the engine proxy: volume %q does not exist", spec.DataVolumeName)
	}
	if labels[excalibaseLabel] != "true" {
		return fmt.Errorf("refused by the engine proxy: volume %q is not managed", spec.DataVolumeName)
	}
	owners := engineproxy.VolumeOwners(MySQLVolumePrefix, spec.DataVolumeName, labels)
	return engineproxy.CheckVolumeOwner(spec.DataVolumeName, owners, containerLabels(spec))
}

// CreateVolume, like the engine, keeps an existing volume and its labels.
func (f *fakeEngine) CreateVolume(_ context.Context, name, projectID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "volume:"+name)
	if f.volumes[name] {
		return nil
	}
	f.volumes[name] = true
	if f.volumeLabels == nil {
		f.volumeLabels = map[string]map[string]string{}
	}
	f.volumeLabels[name] = map[string]string{excalibaseLabel: "true", projectLabel: projectID}
	return nil
}

func (f *fakeEngine) VolumeLabels(_ context.Context, name string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("inspectvolume:" + name); err != nil {
		return nil, err
	}
	if !f.volumes[name] {
		return nil, fmt.Errorf("volume %s: %w", name, ErrVolumeNotFound)
	}
	return f.volumeLabels[name], nil
}

func (f *fakeEngine) EnsureImage(_ context.Context, image string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.record("pull:" + image)
}

func (f *fakeEngine) RemoveVolume(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "rmvolume:"+name)
	delete(f.volumes, name)
	return nil
}
