package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func shortExitWait(t *testing.T) {
	old := streamExitWait
	streamExitWait = 300 * time.Millisecond
	t.Cleanup(func() { streamExitWait = old })
}

func TestAStreamedExecRefusesOutputItCannotProveWhole(t *testing.T) {
	lost := errors.New("connection lost")
	half := io.MultiReader(bytes.NewReader(encodeStream(1, []byte("half a dump"))), iotest.ErrReader(lost))
	for name, c := range map[string]struct {
		sdk  *brokenDockerSDK
		want string
	}{
		"the exec is not created":      {&brokenDockerSDK{fakeDockerSDK: fakeDockerSDK{createErr: lost}}, "exec create: connection lost"},
		"the attach fails":             {&brokenDockerSDK{fakeDockerSDK: fakeDockerSDK{attachErr: lost}}, "exec attach: connection lost"},
		"the output breaks halfway":    {&brokenDockerSDK{output: half}, "exec output: connection lost"},
		"the exit code cannot be read": {&brokenDockerSDK{inspectErr: lost}, "exec inspect: connection lost"},
		"the command exits with an error": {&brokenDockerSDK{fakeDockerSDK: fakeDockerSDK{stderr: []byte("no space left"), exitCode: 2}},
			"exited 2: no space left"},
	} {
		t.Run(name, func(t *testing.T) {
			err := (&DockerStreamer{sdk: c.sdk}).StreamExec(context.Background(), "c1", []string{"bash", "-c", "x"}, io.Discard)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("answered %v, want %q", err, c.want)
			}
		})
	}
}

func TestAStreamedExecGivesUpOnACommandThatNeverReportsItsExit(t *testing.T) {
	shortExitWait(t)
	// The deadline only ends the test if the limit is lost.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := (&DockerStreamer{sdk: &brokenDockerSDK{running: true}}).StreamExec(ctx, "c1", []string{"bash", "-c", "x"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "did not report its exit within 300ms") {
		t.Fatalf("answered %v", err)
	}
}

func TestAStreamedExecStopsWaitingForTheExitWhenTheCallerGivesUp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := (&DockerStreamer{sdk: &brokenDockerSDK{running: true}}).StreamExec(ctx, "c1", []string{"bash", "-c", "x"}, io.Discard)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("answered %v", err)
	}
}

func TestDockerRunnerGivesUpOnABaseBackupThatNeverReportsItsExit(t *testing.T) {
	shortExitWait(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := (&DockerBackupRunner{sdk: &brokenDockerSDK{running: true}}).BasebackupTo(ctx, &domain.DatabaseInstance{ProjectID: "p1", Namespace: "c1"}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "did not exit within 300ms") {
		t.Fatalf("answered %v", err)
	}
}

func TestDockerRunnerStopsWaitingForTheExitWhenTheCallerGivesUp(t *testing.T) {
	shortExitWait(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := (&DockerBackupRunner{sdk: &brokenDockerSDK{running: true}}).BasebackupTo(ctx, &domain.DatabaseInstance{ProjectID: "p1", Namespace: "c1"}, &bytes.Buffer{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("answered %v", err)
	}
}

// lateExitSDK reports the command as running at the first look and as ended well at the next.
type lateExitSDK struct {
	fakeDockerSDK
	looks int
}

func (l *lateExitSDK) ContainerExecInspect(context.Context, string) (container.ExecInspect, error) {
	l.looks++
	return container.ExecInspect{Running: l.looks == 1}, nil
}

func TestAWholeBackupWhoseExitComesLateIsTaken(t *testing.T) {
	whole := func() *lateExitSDK { return &lateExitSDK{fakeDockerSDK: fakeDockerSDK{stdout: []byte("whole")}} }
	var dump, base bytes.Buffer
	if err := (&DockerStreamer{sdk: whole()}).StreamExec(context.Background(), "c1", []string{"bash", "-c", "x"}, &dump); err != nil || dump.String() != "whole" {
		t.Errorf("stream: %q, %v", dump.String(), err)
	}
	inst := &domain.DatabaseInstance{ProjectID: "p1", Namespace: "c1"}
	if err := (&DockerBackupRunner{sdk: whole()}).BasebackupTo(context.Background(), inst, &base); err != nil || base.String() != "whole" {
		t.Errorf("base backup: %q, %v", base.String(), err)
	}
}
