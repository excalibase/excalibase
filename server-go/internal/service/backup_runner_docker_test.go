package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/proxyexec"
)

// A manual backup is asked for now: a spread checkpoint makes pg_basebackup
// wait out checkpoint_completion_target first, minutes on a DocumentDB
// database whose background worker keeps pages dirty.
func TestDockerRunnerTakesTheBaseBackupWithAFastCheckpoint(t *testing.T) {
	fake := &fakeDockerSDK{stdout: []byte("tar")}
	runner := &DockerBackupRunner{sdk: fake}
	var dst bytes.Buffer
	if err := runner.BasebackupTo(context.Background(), &domain.DatabaseInstance{ProjectID: "p1", Namespace: "c1"}, &dst); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(fake.cmdSeen, "--checkpoint=fast") || fake.cmdSeen[0] != "pg_basebackup" {
		t.Fatalf("cmd %v", fake.cmdSeen)
	}
}

// The tar of a pg_basebackup that failed halfway is incomplete: it must never pass for a backup.
func TestDockerRunnerRefusesABaseBackupThatExitsWithAnError(t *testing.T) {
	runner := &DockerBackupRunner{sdk: &fakeDockerSDK{stdout: []byte("half a tar"), stderr: []byte("no space left"), exitCode: 1}}
	err := runner.BasebackupTo(context.Background(), &domain.DatabaseInstance{ProjectID: "p1", Namespace: "c1"}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "pg_basebackup exited 1") {
		t.Fatalf("a failed base backup answered %v", err)
	}
}

func TestDockerRunnerRefusesABaseBackupItCannotRead(t *testing.T) {
	lost := errors.New("connection lost")
	runner := &DockerBackupRunner{sdk: &fakeDockerSDK{attachErr: lost}}
	err := runner.BasebackupTo(context.Background(), &domain.DatabaseInstance{ProjectID: "p1", Namespace: "c1"}, &bytes.Buffer{})
	if !errors.Is(err, lost) {
		t.Fatalf("an unread base backup answered %v", err)
	}
}

// fakeDockerSDK lets us drive the runner without a real daemon.
type fakeDockerSDK struct {
	createCalls int
	cmdSeen     []string
	envSeen     []string
	stdout      []byte
	stderr      []byte
	exitCode    int
	createErr   error
	attachErr   error
}

func (f *fakeDockerSDK) ContainerExecCreate(_ context.Context, _ string, opts container.ExecOptions) (container.ExecCreateResponse, error) {
	proxyexec.Check(opts.Cmd)
	f.createCalls++
	f.cmdSeen = opts.Cmd
	f.envSeen = opts.Env
	if f.createErr != nil {
		return container.ExecCreateResponse{}, f.createErr
	}
	return container.ExecCreateResponse{ID: "exec-1"}, nil
}

func (f *fakeDockerSDK) ContainerExecAttach(_ context.Context, _ string, _ container.ExecStartOptions) (dockerHijackedResponse, error) {
	if f.attachErr != nil {
		return dockerHijackedResponse{}, f.attachErr
	}
	// Encode in Docker stream format: 1 byte stream type, 3 zero bytes,
	// 4-byte big-endian length, then the payload.
	out := encodeStream(1, f.stdout)
	errStream := encodeStream(2, f.stderr)
	return dockerHijackedResponse{
		Reader: io.MultiReader(bytes.NewReader(out), bytes.NewReader(errStream)),
		Closer: io.NopCloser(nil),
	}, nil
}

func (f *fakeDockerSDK) ContainerExecInspect(_ context.Context, _ string) (container.ExecInspect, error) {
	return container.ExecInspect{
		Running:  false,
		ExitCode: f.exitCode,
	}, nil
}

func encodeStream(streamType byte, payload []byte) []byte {
	header := []byte{streamType, 0, 0, 0, 0, 0, 0, 0}
	n := len(payload)
	header[4] = byte(n >> 24)
	header[5] = byte(n >> 16)
	header[6] = byte(n >> 8)
	header[7] = byte(n)
	return append(header, payload...)
}
