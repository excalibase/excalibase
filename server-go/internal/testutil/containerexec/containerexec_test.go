package containerexec

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"

	tcexec "github.com/testcontainers/testcontainers-go/exec"
)

// fakeContainer answers Exec as Docker does: the output comes in stdout/stderr
// frames, which only the Multiplexed option strips.
type fakeContainer struct {
	code   int
	stdout string
	stderr string
	err    error
	seen   []string
}

// frame writes one Docker stream frame: stream id, three zero bytes, a big-endian length, the payload.
func frame(out *bytes.Buffer, stream byte, payload string) {
	header := make([]byte, 8)
	header[0] = stream
	binary.BigEndian.PutUint32(header[4:], uint32(len(payload)))
	out.Write(header)
	out.WriteString(payload)
}

func (f *fakeContainer) Exec(_ context.Context, cmd []string, options ...tcexec.ProcessOption) (int, io.Reader, error) {
	f.seen = cmd
	var framed bytes.Buffer
	frame(&framed, 1, f.stdout)
	frame(&framed, 2, f.stderr)
	opts := tcexec.NewProcessOptions(cmd)
	opts.Reader = &framed
	for _, option := range options {
		option.Apply(opts)
	}
	return f.code, opts.Reader, f.err
}

// EXC-906: an exec whose output is not drained can report exit 0 for a command that
// failed, so every exec in a test goes through here and its output is read.
func TestRunReadsBothStreamsWithoutFraming(t *testing.T) {
	c := &fakeContainer{code: 2, stdout: "out ", stderr: "FATAL: password authentication failed"}
	code, out, err := Run(context.Background(), c, []string{"psql"})
	if err != nil || code != 2 {
		t.Fatalf("code %d err %v", code, err)
	}
	if out != "out FATAL: password authentication failed" {
		t.Fatalf("output %q still carries Docker's stream frames or lost a stream", out)
	}
}

func TestRunPassesTheCommandAndOptionsOn(t *testing.T) {
	c := &fakeContainer{}
	if _, _, err := Run(context.Background(), c, []string{"sh", "-c", "true"}, tcexec.WithEnv([]string{"A=b"})); err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.seen, " ") != "sh -c true" {
		t.Fatalf("command %v", c.seen)
	}
}

func TestRunReportsAnExecError(t *testing.T) {
	c := &fakeContainer{err: errors.New("docker gone")}
	if _, _, err := Run(context.Background(), c, []string{"x"}); err == nil {
		t.Fatal("an exec error must surface")
	}
}

func TestRunToleratesNoReader(t *testing.T) {
	code, out, err := Run(context.Background(), nilReader{}, []string{"x"})
	if err != nil || code != 0 || out != "" {
		t.Fatalf("%d %q %v", code, out, err)
	}
}

type nilReader struct{}

func (nilReader) Exec(context.Context, []string, ...tcexec.ProcessOption) (int, io.Reader, error) {
	return 0, nil, nil
}

func TestMustFailsWithTheOutput(t *testing.T) {
	failed, message := mustFailure(&fakeContainer{code: 2, stderr: "boom"}, []string{"x"})
	if !failed || !strings.Contains(message, "boom") || !strings.Contains(message, "exit 2") {
		t.Fatalf("failed=%v message=%q", failed, message)
	}
	if failed, _ := mustFailure(&fakeContainer{code: 0, stdout: "fine"}, []string{"x"}); failed {
		t.Fatal("exit 0 must pass")
	}
}
