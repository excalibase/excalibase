package service

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil/proxyexec"
)

// execArchive is a container whose exec writes output and then ends with err.
type execArchive struct {
	output []byte
	err    error
}

func (e execArchive) StreamExec(_ context.Context, _ string, cmd []string, dst io.Writer) error {
	proxyexec.Check(cmd)
	if _, err := dst.Write(e.output); err != nil {
		return err
	}
	return e.err
}

// bigSegment spans several tar blocks, so a cut stream ends inside it.
var bigSegment = bytes.Repeat([]byte("w"), 4096)

// EXC-1232: shipping reads through an exec; the engine's archive call, which
// holds the container's lock until its last byte is read, is never used.
func TestShippingWALNeverUsesTheEnginesArchiveCall(t *testing.T) {
	adapter, store, _, uploader, _ := setupDockerAdapter(t)
	dc := &fakeDockerClientForAdapter{failOn: "copyFrom", walArchive: map[string][]byte{segment: []byte("w")}}
	adapter.SetDockerClient(dc)
	adapter.SetStreamer(execArchive{output: walArchiveTar(dc.walArchive)})
	inst, _ := store.FindByProjectID("dk-1")
	if err := adapter.ShipWAL(context.Background(), inst); err != nil {
		t.Fatalf("ShipWAL: %v", err)
	}
	if len(uploader.objects) != 1 {
		t.Fatalf("shipped %v", uploader.objects)
	}
}

// A segment whose bytes did not all arrive is neither stored nor removed.
func TestShipWALKeepsASegmentTheStreamCutShort(t *testing.T) {
	adapter, store, _, uploader, _ := setupDockerAdapter(t)
	dc := &fakeDockerClientForAdapter{walArchive: map[string][]byte{segment: bigSegment}}
	adapter.SetDockerClient(dc)
	adapter.SetStreamer(execArchive{output: walArchiveTar(dc.walArchive)[:1600]})
	inst, _ := store.FindByProjectID("dk-1")
	if err := adapter.ShipWAL(context.Background(), inst); err == nil {
		t.Fatal("a cut stream reported success")
	}
	if len(uploader.objects) != 0 || len(dc.walArchive) != 1 {
		t.Fatalf("stored %d, left %d", len(uploader.objects), len(dc.walArchive))
	}
}

// tar writes its closing blocks and then exits non-zero when it could not read a
// file: what arrived is shipped, and the pass still fails.
func TestShipWALReportsAnExecThatFailedAfterTheArchiveEnded(t *testing.T) {
	adapter, store, _, uploader, _ := setupDockerAdapter(t)
	dc := &fakeDockerClientForAdapter{walArchive: map[string][]byte{segment: []byte("w")}}
	adapter.SetDockerClient(dc)
	failed := errors.New("exited 2: cannot open")
	adapter.SetStreamer(execArchive{output: walArchiveTar(dc.walArchive), err: failed})
	inst, _ := store.FindByProjectID("dk-1")
	err := adapter.ShipWAL(context.Background(), inst)
	if !errors.Is(err, failed) {
		t.Fatalf("err = %v", err)
	}
	if len(uploader.objects) != 1 || len(dc.walArchive) != 0 {
		t.Fatalf("stored %d, left %d", len(uploader.objects), len(dc.walArchive))
	}
}

// A shipment whose caller gave up does not wait for a silent daemon.
func TestContainerTarEndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	release := make(chan struct{})
	defer close(release)
	stream := containerTar(ctx, silentExec(release), "ctr", "true")
	defer stream.Close()
	cancel()
	if _, err := tar.NewReader(stream).Next(); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

type silentExec chan struct{}

func (s silentExec) StreamExec(_ context.Context, _ string, cmd []string, _ io.Writer) error {
	proxyexec.Check(cmd)
	<-s
	return nil
}

// haltedDocker is an engine whose containers read as state.
type haltedDocker struct {
	*fakeDockerClientForAdapter
	state provisioner.ContainerState
}

func (h haltedDocker) ContainerState(context.Context, string) (provisioner.ContainerState, error) {
	return h.state, nil
}

// A container that takes no exec is read by the engine's archive call, so its closed files still leave it.
func TestShippingWALReadsAHaltedContainerThroughTheEngine(t *testing.T) {
	for name, state := range map[string]provisioner.ContainerState{
		"stopped":            {Found: true},
		"paused, restarting": {Found: true, Running: true, NoExec: true},
	} {
		t.Run(name, func(t *testing.T) {
			adapter, store, _, uploader, _ := setupDockerAdapter(t)
			dc := &fakeDockerClientForAdapter{walArchive: map[string][]byte{segment: []byte("w")}}
			adapter.SetDockerClient(haltedDocker{fakeDockerClientForAdapter: dc, state: state})
			adapter.SetStreamer(execArchive{err: errors.New("container is not running")})
			inst, _ := store.FindByProjectID("dk-1")
			if err := adapter.ShipWAL(context.Background(), inst); err != nil {
				t.Fatalf("ShipWAL: %v", err)
			}
			if len(uploader.objects) != 1 {
				t.Fatalf("shipped %v", uploader.objects)
			}
		})
	}
}

// engineFiles reads /walarchive out of whichever fake engine the adapter was given, as tar in an exec would.
type engineFiles struct{ adapter *DockerBackupAdapter }

func (e engineFiles) StreamExec(ctx context.Context, container string, cmd []string, dst io.Writer) error {
	proxyexec.Check(cmd)
	archive, err := e.adapter.docker.CopyFromContainer(ctx, container, walArchivePath)
	if err != nil {
		return err
	}
	defer archive.Close()
	_, err = io.Copy(dst, archive)
	return err
}

// walArchiveTar is /walarchive as an archive of it reads.
func walArchiveTar(files map[string][]byte) []byte {
	var raw bytes.Buffer
	writer := tar.NewWriter(&raw)
	_ = writer.WriteHeader(&tar.Header{Name: "walarchive/", Typeflag: tar.TypeDir, Mode: 0o700})
	for name, body := range files {
		_ = writer.WriteHeader(&tar.Header{Name: "walarchive/" + name, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(body))})
		_, _ = writer.Write(body)
	}
	_ = writer.Close()
	return raw.Bytes()
}
