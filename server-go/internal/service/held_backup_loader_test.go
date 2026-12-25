package service

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil/proxyexec"
)

// stdinPods records the stdin a command in a pod was given.
type stdinPods struct {
	*k8s.MockClient
	pod, container, stdin string
}

func (r *stdinPods) StreamExecInPod(_ context.Context, _, pod, container string, _ []string, in io.Reader, out io.Writer) error {
	r.pod, r.container = pod, container
	body, err := io.ReadAll(in)
	r.stdin = string(body)
	io.WriteString(out, "loaded")
	return err
}

func TestAPodLoadFeedsTheObjectToTheCommandInThePrimary(t *testing.T) {
	inst := heldTestInstance(domain.ModeK8s)
	inst.Infra = domain.NewInfraNames(heldTestDatabase)
	pods := &stdinPods{MockClient: k8s.NewMockClient()}
	pods.CRDs[inst.Namespace+"/"+inst.Infra.PostgresCluster()] = postgresClusterReporting(inst, inst.Infra.PostgresPod(2))
	var out strings.Builder
	if err := NewPodDumpStreamer(pods).LoadDump(context.Background(), inst, []string{"psql"}, strings.NewReader("THE DUMP"), &out); err != nil {
		t.Fatal(err)
	}
	if pods.stdin != "THE DUMP" || pods.pod != inst.Infra.PostgresPod(2) || out.String() != "loaded" {
		t.Fatalf("stdin %q in %s, out %q", pods.stdin, pods.pod, out.String())
	}
}

// inputStreamer is a single host's container exec that takes stdin.
type inputStreamer struct {
	container, stdin string
}

func (s *inputStreamer) StreamExec(_ context.Context, _ string, cmd []string, _ io.Writer) error {
	proxyexec.Check(cmd)
	return nil
}

func (s *inputStreamer) StreamExecInput(_ context.Context, target string, _ []string, in io.Reader, out io.Writer) error {
	body, _ := io.ReadAll(in)
	s.container, s.stdin = target, string(body)
	io.WriteString(out, "loaded")
	return nil
}

func TestAContainerLoadFeedsTheObjectToTheDatabaseContainer(t *testing.T) {
	inst := heldTestInstance(domain.ModeDocker)
	inst.Namespace = "ctr-1"
	streamer := &inputStreamer{}
	var out strings.Builder
	if err := NewContainerDumpStreamer(streamer).LoadDump(context.Background(), inst, []string{"psql"}, strings.NewReader("D"), &out); err != nil {
		t.Fatal(err)
	}
	if streamer.container != "ctr-1" || streamer.stdin != "D" || out.String() != "loaded" {
		t.Fatalf("%+v %q", streamer, out.String())
	}
}

func TestAContainerLoadWithAStreamerThatTakesNoInputFailsAndNeverDropsTheObject(t *testing.T) {
	inst := heldTestInstance(domain.ModeDocker)
	inst.Namespace = "ctr-1"
	if err := NewContainerDumpStreamer(&fakeStreamer{}).LoadDump(context.Background(), inst, []string{"psql"}, strings.NewReader("D"), io.Discard); err == nil {
		t.Fatal("a streamer that cannot take stdin must fail the load")
	}
	inst.Namespace = ""
	if err := NewContainerDumpStreamer(&inputStreamer{}).LoadDump(context.Background(), inst, []string{"psql"}, strings.NewReader("D"), io.Discard); err == nil {
		t.Fatal("a database that records no container cannot be loaded")
	}
}
