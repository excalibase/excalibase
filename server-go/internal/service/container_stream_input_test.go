package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/testutil/proxyexec"
)

// inputDockerSDK is a daemon that echoes how its exec was made: what it was asked to attach and what was written to it.
type inputDockerSDK struct {
	options    container.ExecOptions
	stdin      bytes.Buffer
	closedSend bool
	stdout     string
	exitCode   int
	noWriter   bool
}

func (f *inputDockerSDK) ContainerExecCreate(_ context.Context, _ string, options container.ExecOptions) (container.ExecCreateResponse, error) {
	proxyexec.Check(options.Cmd)
	f.options = options
	return container.ExecCreateResponse{ID: "exec-in"}, nil
}

func (f *inputDockerSDK) ContainerExecAttach(context.Context, string, container.ExecStartOptions) (dockerHijackedResponse, error) {
	resp := dockerHijackedResponse{Reader: bytes.NewReader(encodeStream(1, []byte(f.stdout))), Closer: io.NopCloser(strings.NewReader(""))}
	if !f.noWriter {
		resp.Writer = &f.stdin
		resp.CloseWrite = func() error { f.closedSend = true; return nil }
	}
	return resp, nil
}

func (f *inputDockerSDK) ContainerExecInspect(context.Context, string) (container.ExecInspect, error) {
	return container.ExecInspect{ExitCode: f.exitCode}, nil
}

func TestAnExecWithInputSendsStdinThenClosesItAndReadsTheOutput(t *testing.T) {
	sdk := &inputDockerSDK{stdout: "the-mark"}
	streamer := &DockerStreamer{sdk: sdk}
	var out bytes.Buffer
	if err := streamer.StreamExecInput(context.Background(), "ctr", []string{"sh", "-c", "x"}, strings.NewReader("DUMPBYTES"), &out); err != nil {
		t.Fatal(err)
	}
	if !sdk.options.AttachStdin || sdk.stdin.String() != "DUMPBYTES" || !sdk.closedSend || out.String() != "the-mark" {
		t.Fatalf("stdin attached=%v sent=%q closed=%v out=%q", sdk.options.AttachStdin, sdk.stdin.String(), sdk.closedSend, out.String())
	}
}

// The control: the plain exec still attaches no stdin.
func TestAPlainStreamedExecStillAttachesNoStdin(t *testing.T) {
	sdk := &inputDockerSDK{stdout: "x"}
	if err := (&DockerStreamer{sdk: sdk}).StreamExec(context.Background(), "ctr", []string{"psql"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if sdk.options.AttachStdin {
		t.Fatal("a dump exec reads nothing")
	}
}

func TestAnExecWithInputFailsWhenTheDaemonGivesNoWayToWriteOrTheCommandFails(t *testing.T) {
	var out bytes.Buffer
	noWriter := &inputDockerSDK{noWriter: true}
	if err := (&DockerStreamer{sdk: noWriter}).StreamExecInput(context.Background(), "c", []string{"psql"}, strings.NewReader("a"), &out); err == nil {
		t.Error("an attach with no stdin side must fail, not drop the dump")
	}
	failing := &inputDockerSDK{exitCode: 3}
	err := (&DockerStreamer{sdk: failing}).StreamExecInput(context.Background(), "c", []string{"psql"}, strings.NewReader("a"), &out)
	if err == nil || !strings.Contains(err.Error(), "exited 3") {
		t.Errorf("a failing command is an error: %v", err)
	}
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, errors.New("object store gone") }

func TestAnExecWithInputSurfacesAFailingSource(t *testing.T) {
	sdk := &inputDockerSDK{stdout: "the-mark"}
	err := (&DockerStreamer{sdk: sdk}).StreamExecInput(context.Background(), "c", []string{"psql"}, brokenReader{}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "object store gone") {
		t.Fatalf("a source that breaks must fail the load: %v", err)
	}
}
