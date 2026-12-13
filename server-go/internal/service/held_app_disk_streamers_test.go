package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/engineproxy"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// fakeDiskPods plays the pod that mounts the disk: the shell prints the mark only after tar exits 0.
type fakeDiskPods struct {
	out      []byte
	err      error
	exitCode int
	cut      int
	commands [][]string
	opts     k8s.DiskJobOptions
	exists   bool
}

func (f *fakeDiskPods) AppDiskExists(context.Context, string, string, apphost.AppDisk) (bool, error) {
	return f.exists, nil
}

func (f *fakeDiskPods) StreamAppDiskExec(_ context.Context, _, _ string, _ apphost.AppDisk, opts k8s.DiskJobOptions, cmd []string, dst io.Writer) error {
	f.commands, f.opts = append(f.commands, cmd), opts
	stream := string(f.out)
	if f.exitCode == 0 {
		stream += heldShellMark(cmd)
	}
	stream = stream[:max(len(stream)-f.cut, 0)]
	if _, err := io.Copy(dst, strings.NewReader(stream)); err != nil {
		return err
	}
	return f.err
}

func streamThroughPod(t *testing.T, pods *fakeDiskPods) (string, error) {
	t.Helper()
	var dst bytes.Buffer
	err := NewPodAppDiskStreamer(pods, k8s.DiskJobOptions{Image: "tools"}).StreamAppDisk(context.Background(), "ns", "app-1", apphost.AppDisk{MountPath: "/data"}, &dst)
	return dst.String(), err
}

func TestThePodStreamerHandsOverTheTarWithoutItsMark(t *testing.T) {
	pods := &fakeDiskPods{out: []byte("TARBYTES")}
	got, err := streamThroughPod(t, pods)
	if err != nil || got != "TARBYTES" {
		t.Fatalf("got %q, %v", got, err)
	}
	if pods.opts.Image != "tools" || len(pods.commands) != 1 || !strings.Contains(pods.commands[0][2], "tar") {
		t.Fatalf("tar runs in the pod the options describe: %v", pods.commands)
	}
}

func TestAStreamThatEndsWithoutTheMarkIsAFailureNotABackup(t *testing.T) {
	for name, pods := range map[string]*fakeDiskPods{
		"tar exited 1":        {out: []byte("TARBYTES"), exitCode: 1},
		"the connection drop": {out: []byte("TARBYTES"), cut: 4},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := streamThroughPod(t, pods); !errors.Is(err, errHeldBackupIncomplete) || !errors.Is(err, k8s.ErrAppDiskJob) {
				t.Fatalf("want the incomplete-stream error as a job failure that may pass, got %v", err)
			}
		})
	}
}

func TestThePodStreamerReturnsThePodsOwnError(t *testing.T) {
	if _, err := streamThroughPod(t, &fakeDiskPods{err: errors.New("pod never started")}); err == nil || !strings.Contains(err.Error(), "pod never started") {
		t.Fatal(err)
	}
}

func TestEachReadOfADiskGetsAFreshMarkInsideOneScript(t *testing.T) {
	pods := &fakeDiskPods{out: []byte("x")}
	for range 2 {
		if _, err := streamThroughPod(t, pods); err != nil {
			t.Fatal(err)
		}
	}
	if heldShellMark(pods.commands[0]) == heldShellMark(pods.commands[1]) || heldShellMark(pods.commands[0]) == "" {
		t.Fatalf("a mark an earlier stream could replay is no mark: %q", pods.commands)
	}
	if err := engineproxy.CheckExecCommand(execBody(t, pods.commands[0]), false); err != nil {
		t.Fatalf("the shell form is the one the proxy admits, tar and mark in one script: %v", err)
	}
}

func TestThePodStreamerAnswersWhetherTheDiskExists(t *testing.T) {
	streamer := NewPodAppDiskStreamer(&fakeDiskPods{exists: true}, k8s.DiskJobOptions{})
	if ok, err := streamer.AppDiskExists(context.Background(), "ns", "a", apphost.AppDisk{}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	streamer = NewPodAppDiskStreamer(&fakeDiskPods{}, k8s.DiskJobOptions{})
	if ok, _ := streamer.AppDiskExists(context.Background(), "ns", "a", apphost.AppDisk{}); ok {
		t.Fatal("no disk, no backup")
	}
}

func TestTarCheckPassesAWholeTarWhateverItsPaddingAndSize(t *testing.T) {
	big := map[string]string{"./data.db": strings.Repeat("0123456789abcdef", 1<<16)}
	for name, payload := range map[string][]byte{
		"small":         diskTar(t, heldTestFiles),
		"big":           diskTar(t, big),
		"record padded": append(diskTar(t, heldTestFiles), make([]byte, 10240)...),
	} {
		t.Run(name, func(t *testing.T) {
			var dst bytes.Buffer
			check := newTarCheck(&dst)
			if _, err := io.Copy(check, bytes.NewReader(payload)); err != nil {
				t.Fatal(err)
			}
			if err := check.finish(); err != nil || !bytes.Equal(dst.Bytes(), payload) {
				t.Fatalf("a whole tar passes through unchanged: %v", err)
			}
		})
	}
}

func TestTarCheckRefusesWhatIsNotATar(t *testing.T) {
	var dst bytes.Buffer
	check := newTarCheck(&dst)
	_, _ = io.WriteString(check, strings.Repeat("this is not a tar file at all ", 100))
	if err := check.finish(); err == nil {
		t.Fatal("garbage is not a backup")
	}
}

func TestTarCheckStopsWhenItsDestinationFails(t *testing.T) {
	check := newTarCheck(failingWriter{})
	if _, err := check.Write([]byte("abc")); err == nil {
		t.Fatal("the destination's failure comes back")
	}
	if err := check.finish(); err == nil {
		t.Fatal("and stays")
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// cappedPods writes until its destination refuses, then waits for its context, as tar does when the exec is stopped.
type cappedPods struct {
	fakeDiskPods
	canceled bool
}

func (c *cappedPods) StreamAppDiskExec(ctx context.Context, _, _ string, _ apphost.AppDisk, _ k8s.DiskJobOptions, _ []string, dst io.Writer) error {
	for range 50 {
		if _, err := dst.Write([]byte("0123456789")); err != nil {
			select {
			case <-ctx.Done():
				c.canceled = true
			case <-time.After(2 * time.Second):
			}
			return fmt.Errorf("%w: read the disk: exec: %w", k8s.ErrAppDiskJob, ctx.Err())
		}
	}
	return nil
}

func TestThePodStreamerStopsTarWhenTheSizeCapTripsAndReportsTheCap(t *testing.T) {
	pods := &cappedPods{}
	var dst bytes.Buffer
	err := NewPodAppDiskStreamer(pods, k8s.DiskJobOptions{Image: "tools"}).StreamAppDisk(context.Background(), "ns", "app-1", apphost.AppDisk{},
		&capWriter{dst: &dst, left: 25})
	if !pods.canceled || !errors.Is(err, errHeldBackupTooBig) || errors.Is(err, k8s.ErrAppDiskJob) {
		t.Fatalf("canceled %v, err %v: the cap is final, not a job fault", pods.canceled, err)
	}
}
