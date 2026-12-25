package k8s

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"
)

// localExec runs the command on this machine the way a container runtime and client-go would: a failed
// write to the caller is swallowed, and cutAfter drops the rest of a stream while still reporting success.
type localExec struct {
	cmd            []string
	stdin          bool
	cutStdoutAfter int // -1 keeps all
	dropStderr     bool
	dropExit       bool          // the runtime's status is lost: success is reported whatever the exit was
	stdoutLag      time.Duration // the output is overtaken by stderr, which is a stream of its own
}

type lossy struct {
	dst  io.Writer
	left int
	dead bool
}

func (l *lossy) Write(p []byte) (int, error) {
	n := len(p)
	if l.left >= 0 {
		if len(p) > l.left {
			p = p[:l.left]
		}
		l.left -= len(p)
	}
	if !l.dead && len(p) > 0 {
		if _, err := l.dst.Write(p); err != nil {
			l.dead = true
		}
	}
	return n, nil
}

type lagging struct {
	io.Writer
	lag time.Duration
}

func (l *lagging) Write(p []byte) (int, error) {
	time.Sleep(l.lag)
	l.lag = 0
	return l.Writer.Write(p)
}

func (e *localExec) Stream(o remotecommand.StreamOptions) error {
	return e.StreamWithContext(context.Background(), o)
}

func (e *localExec) StreamWithContext(ctx context.Context, o remotecommand.StreamOptions) error {
	cmd := osexec.CommandContext(ctx, e.cmd[0], e.cmd[1:]...)
	if e.stdin {
		// Copied by hand: as in client-go, the call does not wait for the caller's input to end.
		in, err := cmd.StdinPipe()
		if err != nil {
			return err
		}
		go func() {
			_, _ = io.Copy(in, o.Stdin)
			_ = in.Close()
		}()
	}
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.Stdout = &lagging{Writer: &lossy{dst: o.Stdout, left: e.cutStdoutAfter}, lag: e.stdoutLag}
	stderr := o.Stderr
	if e.dropStderr {
		stderr = io.Discard
	}
	cmd.Stderr = &lossy{dst: stderr, left: -1}
	err := cmd.Run()
	var exit *osexec.ExitError
	if errors.As(err, &exit) {
		if e.dropExit {
			return nil
		}
		return utilexec.CodeExitError{Err: errors.New("command terminated with non-zero exit code"), Code: exit.ExitCode()}
	}
	if errors.Is(err, osexec.ErrWaitDelay) {
		return nil
	}
	return err
}

func localClient(t *testing.T, tune func(*localExec)) *Client {
	t.Helper()
	return &Client{streamHold: 2 * time.Second, newStreamExecutor: func(_, _, _ string, cmd []string, stdin bool) (remotecommand.Executor, error) {
		e := &localExec{cmd: cmd, stdin: stdin, cutStdoutAfter: -1}
		if tune != nil {
			tune(e)
		}
		return e, nil
	}}
}

func streamOut(t *testing.T, c *Client, dst io.Writer, script string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return c.StreamExecInPod(ctx, "ns", "pod", "c", []string{"sh", "-c", script}, nil, dst)
}

func TestStreamedOutputArrivesWholeAndTheCallReturnsAtOnce(t *testing.T) {
	want := make([]byte, 5<<20)
	if _, err := rand.Read(want); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	started := time.Now()
	ctx := context.Background()
	err := localClient(t, nil).StreamExecInPod(ctx, "ns", "pod", "c", []string{"head", "-c", "5242880", "/dev/zero"}, nil, &got)
	if err != nil || got.Len() != len(want) {
		t.Fatalf("got %d bytes, %v", got.Len(), err)
	}
	if took := time.Since(started); took > time.Second {
		t.Fatalf("the pod held on after everything arrived: %s", took)
	}
}

func TestAStreamThatLosesItsTailIsAnError(t *testing.T) {
	for name, cut := range map[string]int{"nothing arrives": 0, "half": 500000, "one byte short": 999999} {
		t.Run(name, func(t *testing.T) {
			var got bytes.Buffer
			err := streamOut(t, localClient(t, func(e *localExec) { e.cutStdoutAfter = cut }), &got, "head -c 1000000 /dev/zero")
			if !errors.Is(err, ErrStreamIncomplete) {
				t.Fatalf("%d bytes of 1000000: %v", got.Len(), err)
			}
		})
	}
}

func TestAStreamWhoseReportIsLostIsAnError(t *testing.T) {
	err := streamOut(t, localClient(t, func(e *localExec) { e.dropStderr = true }), io.Discard, "echo hello")
	if !errors.Is(err, ErrStreamIncomplete) {
		t.Fatalf("no report: %v", err)
	}
}

func TestAFailedCommandKeepsItsExitCodeAndStderr(t *testing.T) {
	err := streamOut(t, localClient(t, nil), io.Discard, "echo partial; echo boom-on-stderr >&2; exit 3")
	var exit utilexec.ExitError
	if !errors.As(err, &exit) || exit.ExitStatus() != 3 {
		t.Fatalf("exit 3: %v", err)
	}
	if !strings.Contains(err.Error(), "boom-on-stderr") || strings.Contains(err.Error(), "exstream") {
		t.Fatalf("stderr of the command, without the report: %v", err)
	}
}

func TestAKilledCommandIsAnError(t *testing.T) {
	err := streamOut(t, localClient(t, nil), io.Discard, "echo partial; kill -9 $$")
	var exit utilexec.ExitError
	if !errors.As(err, &exit) || exit.ExitStatus() != 137 {
		t.Fatalf("killed: %v", err)
	}
}

func TestAMissingCommandIsAnError(t *testing.T) {
	err := streamOut(t, localClient(t, nil), io.Discard, "no-such-command-here")
	var exit utilexec.ExitError
	if !errors.As(err, &exit) || exit.ExitStatus() != 127 {
		t.Fatalf("missing: %v", err)
	}
}

type failingAfter struct {
	left int
	mu   sync.Mutex
}

var errStore = errors.New("the store refused the write")

func (f *failingAfter) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.left < len(p) {
		return 0, errStore
	}
	f.left -= len(p)
	return len(p), nil
}

func TestAFailedWriteToTheCallerIsReturnedAndDoesNotHang(t *testing.T) {
	started := time.Now()
	err := streamOut(t, localClient(t, nil), &failingAfter{left: 1000}, "head -c 1000000 /dev/zero")
	if !errors.Is(err, errStore) {
		t.Fatalf("write failure: %v", err)
	}
	if time.Since(started) > 1500*time.Millisecond {
		t.Fatal("the pod was not released")
	}
}

// A platform that never says it has everything (it lost bytes) does not keep the pod's process for ever.
func TestThePodGivesUpAfterTheHoldLimit(t *testing.T) {
	started := time.Now()
	err := streamOut(t, localClient(t, func(e *localExec) { e.cutStdoutAfter = 10 }), io.Discard, "echo 'more than ten bytes of output'")
	if !errors.Is(err, ErrStreamIncomplete) {
		t.Fatalf("cut: %v", err)
	}
	if took := time.Since(started); took < 1500*time.Millisecond || took > 8*time.Second {
		t.Fatalf("ended after %s, want about the 2s limit", took)
	}
}

func TestACancelledStreamReturnsTheContextError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	err := localClient(t, nil).StreamExecInPod(ctx, "ns", "pod", "c", []string{"sleep", "10"}, nil, io.Discard)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled: %v", err)
	}
}

func TestTheCommandsArgumentsAndEmptyInputAreUnchanged(t *testing.T) {
	var got bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := localClient(t, nil).StreamExecInPod(ctx, "ns", "pod", "c",
		[]string{"sh", "-c", `printf '[%s]' "$@"; cat`, "name", "two words", `a'b"c`, "$HOME", ""}, nil, &got)
	if err != nil || got.String() != `[two words][a'b"c][$HOME][]` {
		t.Fatalf("got %q, %v", got.String(), err)
	}
}

// A shell without the tools the wrapper needs fails; it never reads as a finished stream.
func TestAContainerWithoutTeeOrWcFails(t *testing.T) {
	c := localClient(t, func(e *localExec) { e.cmd = append([]string{"env", "PATH=/nonexistent", "/bin/sh"}, e.cmd[1:]...) })
	var got bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := c.StreamExecInPod(ctx, "ns", "pod", "c", []string{"/bin/echo", "hello"}, nil, &got)
	if err == nil {
		t.Fatalf("succeeded without tee and wc: %q", got.String())
	}
}

func TestAReportThatOvertakesTheOutputStillEndsTheExecAtOnce(t *testing.T) {
	var got bytes.Buffer
	started := time.Now()
	err := streamOut(t, localClient(t, func(e *localExec) { e.stdoutLag = 500 * time.Millisecond }), &got, "echo hello")
	if err != nil || got.String() != "hello\n" {
		t.Fatalf("got %q, %v", got.String(), err)
	}
	if took := time.Since(started); took > 1500*time.Millisecond {
		t.Fatalf("the pod was only let go by its time limit: %s", took)
	}
}

func TestAFailedCommandWhoseStatusWasLostIsStillAnError(t *testing.T) {
	err := streamOut(t, localClient(t, func(e *localExec) { e.dropExit = true }), io.Discard, "echo partial; exit 4")
	var exit utilexec.ExitError
	if !errors.As(err, &exit) || exit.ExitStatus() != 4 {
		t.Fatalf("exit 4 with a lost status: %v", err)
	}
}

// The counter counts what the copier forwarded: a copier that dies (out of memory) after the command finished
// must not turn its short count into a whole stream.
func TestACopierThatDiesIsAnError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tee"), []byte("#!/bin/sh\nhead -c 3 | /usr/bin/tee \"$@\"\nexit 137\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	c := localClient(t, func(e *localExec) { e.cmd = append([]string{"env", "PATH=" + dir + ":" + os.Getenv("PATH")}, e.cmd...) })
	var got bytes.Buffer
	if err := streamOut(t, c, &got, "echo hello"); !errors.Is(err, ErrStreamIncomplete) {
		t.Fatalf("got %q, %v", got.String(), err)
	}
}

func TestAStreamWithNoWriterIsStillRun(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := localClient(t, nil).StreamExecInPod(ctx, "ns", "pod", "c", []string{"echo", "x"}, nil, nil); err != nil {
		t.Fatal(err)
	}
}

// pathWith is a PATH that holds only the named tools.
func pathWith(t *testing.T, tools ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, tool := range tools {
		found, err := osexec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(found, filepath.Join(dir, tool)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestAnImageMissingOneToolSaysWhichAndDoesNotRun(t *testing.T) {
	all := []string{"tee", "wc", "cat", "timeout"}
	for i, missing := range all {
		t.Run(missing, func(t *testing.T) {
			path := pathWith(t, append(append([]string{"echo", "sh"}, all[:i]...), all[i+1:]...)...)
			c := localClient(t, func(e *localExec) { e.cmd = append([]string{"env", "PATH=" + path, "/bin/sh"}, e.cmd[1:]...) })
			err := streamOut(t, c, io.Discard, "echo x")
			if err == nil || !strings.Contains(err.Error(), "it has no "+missing) {
				t.Fatalf("%v", err)
			}
		})
	}
}

// Bytes lost while everything is still running: the command ended, nothing more is coming, so the pod is let go.
func TestAShortStreamFailsSoonAfterNothingMoreArrives(t *testing.T) {
	c := localClient(t, func(e *localExec) { e.cutStdoutAfter = 2 })
	c.streamHold, c.streamStall = 30*time.Second, 500*time.Millisecond
	started := time.Now()
	err := streamOut(t, c, io.Discard, "echo more than two bytes")
	if took := time.Since(started); !errors.Is(err, ErrStreamIncomplete) || took > 5*time.Second {
		t.Fatalf("after %s: %v", took, err)
	}
}

type slowFirstWrite struct {
	bytes.Buffer
	pause time.Duration
}

func (s *slowFirstWrite) Write(p []byte) (int, error) {
	time.Sleep(s.pause)
	s.pause = 0
	return s.Buffer.Write(p)
}

// A reader that sits on one write for longer than the stall limit is slow, not stalled.
func TestAReaderSlowerThanTheStallLimitStillGetsEverything(t *testing.T) {
	c := localClient(t, nil)
	c.streamStall = 200 * time.Millisecond
	got := &slowFirstWrite{pause: time.Second}
	if err := streamOut(t, c, got, "head -c 300000 /dev/zero"); err != nil || got.Len() != 300000 {
		t.Fatalf("%d bytes, %v", got.Len(), err)
	}
}

// The reason a long build step failed is the last thing it said.
func TestStderrKeepsItsLastPart(t *testing.T) {
	err := streamOut(t, localClient(t, nil), io.Discard,
		"echo first-line >&2; head -c 20000 /dev/zero | tr '\\0' x >&2; echo; echo the-reason >&2; exit 1")
	if err == nil || !strings.Contains(err.Error(), "the-reason") || strings.Contains(err.Error(), "first-line") || len(err.Error()) > 4500 {
		t.Fatalf("%.200v", err)
	}
}
