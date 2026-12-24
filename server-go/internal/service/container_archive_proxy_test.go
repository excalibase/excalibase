package service

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
	"github.com/excalibase/provisioning-poc/internal/testutil/proxyexec"
)

// recordingExec keeps the commands run through it.
type recordingExec struct {
	cmds [][]string
	next ContainerStreamer
}

func (r *recordingExec) StreamExec(ctx context.Context, container string, cmd []string, dst io.Writer) error {
	proxyexec.Check(cmd)
	r.cmds = append(r.cmds, cmd)
	return r.next.StreamExec(ctx, container, cmd, dst)
}

func assertProxyAdmits(t *testing.T, cmds [][]string) {
	t.Helper()
	if len(cmds) == 0 {
		t.Fatal("nothing was run")
	}
	for _, cmd := range cmds {
		body, err := json.Marshal(map[string]any{"Cmd": cmd, "AttachStdout": true, "AttachStderr": true})
		if err != nil {
			t.Fatal(err)
		}
		if err := engineproxy.CheckExecCommand(body, false); err != nil {
			t.Errorf("the engine proxy refuses %q: %v", cmd, err)
		}
	}
}

// EXC-1232: a single host reaches its engine through the proxy, so what shipping
// runs has to be a command the proxy admits.
func TestTheEngineProxyAdmitsWhatShippingWALRuns(t *testing.T) {
	adapter, store, _, _, _ := setupDockerAdapter(t)
	dc := &fakeDockerClientForAdapter{walArchive: map[string][]byte{segment: []byte("w")}}
	adapter.SetDockerClient(dc)
	exec := &recordingExec{next: execArchive{output: walArchiveTar(dc.walArchive)}}
	adapter.SetStreamer(exec)
	inst, _ := store.FindByProjectID("dk-1")
	if err := adapter.ShipWAL(context.Background(), inst); err != nil {
		t.Fatalf("ShipWAL: %v", err)
	}
	assertProxyAdmits(t, exec.cmds)
}

func TestTheEngineProxyAdmitsWhatShippingABinlogRuns(t *testing.T) {
	exec := &recordingExec{next: execArchive{output: walArchiveTar(map[string][]byte{"binlog.000001": []byte("b")})}}
	adapter := NewHostMySQLBackupAdapter(HostMySQLBackupAdapterConfig{
		Docker: &fakeDockerClientForAdapter{}, Streamer: exec, Uploader: newFakeS3Uploader(), Bucket: "b"})
	if _, err := adapter.shipBinlog(context.Background(), "ctr", "binlog.000001", "k"); err != nil {
		t.Fatalf("shipBinlog: %v", err)
	}
	assertProxyAdmits(t, exec.cmds)
}

// The file name goes into a script, so only a name mysqld gives is taken.
func TestShippingABinlogRefusesAnotherName(t *testing.T) {
	for _, name := range []string{"binlog.000001'; rm -rf /; '", "../binlog.000001", "binlog.+1", "binlog.", "other.000001"} {
		exec := &recordingExec{next: execArchive{}}
		adapter := NewHostMySQLBackupAdapter(HostMySQLBackupAdapterConfig{
			Docker: &fakeDockerClientForAdapter{}, Streamer: exec, Uploader: newFakeS3Uploader(), Bucket: "b"})
		if _, err := adapter.shipBinlog(context.Background(), "ctr", name, "k"); err == nil || len(exec.cmds) != 0 {
			t.Errorf("%q: err %v, ran %q", name, err, exec.cmds)
		}
	}
}
