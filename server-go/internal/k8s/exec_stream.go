package k8s

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"
)

// Why output is counted. The container runtime reports success and closes an exec's connection as soon as the
// command exits, and drops what the reader has not taken yet; client-go then returns nil for a short stream
// (kubernetes/kubernetes#142376). So the command runs under a small shell that counts what it wrote, says so on
// stderr, and stays alive until the platform has that many bytes and closes stdin. Nothing is closed while data
// is on its way, and a count that does not match is an error.

// ErrStreamIncomplete says a command's output did not arrive whole, or could not be shown to have.
var ErrStreamIncomplete = errors.New("the command's output did not arrive whole")

// streamHoldLimit is how long the process in the pod waits, after the command has finished, for the platform to
// take what is still on its way. It only matters when the platform is gone without the exec closing; a reader
// slower than this gets an error, never a short file.
const streamHoldLimit = 30 * time.Minute

// streamStallLimit ends a stream that is still short after its command ended, once nothing has arrived for this
// long while the caller was waiting for more. A caller busy writing what it has is not counted.
const streamStallLimit = 30 * time.Second

// streamScript runs "$@" as given, with no input, and reports "<token> rc=<exit> out=<bytes>" on stderr. The token
// and the limit in seconds are its first two arguments. It needs sh, tee, wc, cat and timeout, and /dev/fd; the only
// path tee opens is a pipe the script made itself (fd 6, to wc), so it works whoever the container runs as.
const streamScript = `t=$1; limit=$2; shift 2
for tool in tee wc cat timeout; do
command -v "$tool" >/dev/null 2>&1 || { echo "this image cannot stream: it has no $tool" >&2; exit 126; }
done
exec 5>&1
report=$( { { { "$@" </dev/null 4>&- 5>&- 6>&-; echo "rc=$?" >&4; } | { tee /dev/fd/6 >&5 4>&-; echo "tee=$?" >&4; }; } 6>&1 | { echo "out=$(wc -c)" >&4; }; } 4>&1 )
printf '\n%s %s\n' "$t" "$(echo $report)" >&2
timeout "$limit" cat >/dev/null 2>&1
rc=125
for word in $report; do case $word in rc=*) rc=${word#rc=};; esac; done
exit "$rc"`

// StreamExecInPod runs a command inside a pod with stdin (when not nil)
// streamed in and stdout streamed out, for payloads too large to buffer.
// Without stdin, the output is proven whole or the call fails (ErrStreamIncomplete).
func (c *Client) StreamExecInPod(ctx context.Context, namespace, pod, container string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	if stdin != nil {
		return c.streamInput(ctx, namespace, pod, container, cmd, stdin, stdout)
	}
	if stdout == nil {
		stdout = io.Discard
	}
	token, err := streamToken()
	if err != nil {
		return err
	}
	hold := c.streamHold
	if hold == 0 {
		hold = streamHoldLimit
	}
	wrapped := append([]string{"sh", "-c", streamScript, "exstream", token, strconv.Itoa(int(hold / time.Second))}, cmd...)
	executor, err := c.streamExecutor(namespace, pod, container, wrapped, true)
	if err != nil {
		return err
	}
	ackReader, ackWriter := io.Pipe()
	defer ackReader.Close()
	stall := c.streamStall
	if stall == 0 {
		stall = streamStallLimit
	}
	check := &streamCheck{dst: stdout, token: token, release: func() { _ = ackWriter.Close() }, stall: stall}
	defer check.finish()
	err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdin: ackReader, Stdout: checkedStdout{check}, Stderr: checkedStderr{check}})
	if ctx.Err() != nil {
		// The stream's copies may still be writing: what they counted is not ours to read.
		return fmt.Errorf(execFailed, ctx.Err())
	}
	return check.result(err)
}

// streamInput is the exec with the caller's stdin, as client-go runs it.
func (c *Client) streamInput(ctx context.Context, namespace, pod, container string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	executor, err := c.streamExecutor(namespace, pod, container, cmd, true)
	if err != nil {
		return err
	}
	stderr := &cappedBuffer{limit: stderrKept}
	err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdin: stdin, Stdout: stdout, Stderr: stderr})
	if ctx.Err() != nil {
		// The stream's copies may still be writing: the buffer is not ours yet.
		return fmt.Errorf(execFailed, ctx.Err())
	}
	if err != nil {
		return fmt.Errorf(execFailedSaying, err, stderr.String())
	}
	return nil
}

func (c *Client) streamExecutor(namespace, pod, container string, cmd []string, stdin bool) (remotecommand.Executor, error) {
	if c.newStreamExecutor != nil {
		return c.newStreamExecutor(namespace, pod, container, cmd, stdin)
	}
	return c.executor(namespace, pod, container, cmd, stdin)
}

func streamToken() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("make an exec stream token: %w", err)
	}
	return "exstream-" + hex.EncodeToString(raw), nil
}

const (
	stderrKept       = 4096
	execFailed       = "exec: %w"
	execFailedSaying = "exec: %w (stderr: %s)"
)

// streamCheck counts what arrived against what the pod says it wrote. Stdout and stderr are copied by
// separate goroutines, so everything here is behind mu; dst is written by the stdout one alone.
type streamCheck struct {
	dst     io.Writer
	token   string
	release func()
	stall   time.Duration

	mu       sync.Mutex
	received int64
	writeErr error
	stderr   []byte // the last part of what the command itself said
	line     []byte // the unfinished tail of stderr, in which the report is looked for
	report   *streamReport
	writing  bool        // dst is being written: no data can arrive meanwhile
	idle     *time.Timer // runs while the stream is short and nothing is being written
}

type streamReport struct {
	exit   int
	bytes  int64
	copier int // the exit code of the tee that fed both the platform and the counter
}

type checkedStdout struct{ *streamCheck }

func (c checkedStdout) Write(p []byte) (int, error) {
	c.setWriting(true)
	n, err := c.dst.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writing = false
	c.received += int64(n)
	if err != nil {
		if c.writeErr == nil {
			c.writeErr = err
		}
		// Nothing more is wanted: let the pod's process go.
		c.release()
		return n, err
	}
	c.releaseWhenWhole()
	return n, nil
}

type checkedStderr struct{ *streamCheck }

func (c checkedStderr) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.line = append(c.line, p...)
	for {
		end := strings.IndexByte(string(c.line), '\n')
		if end < 0 {
			break
		}
		c.takeLine(string(c.line[:end+1]))
		c.line = c.line[end+1:]
	}
	// A very long line is not the report; pass it on and keep only what could still start one.
	if len(c.line) > stderrKept {
		c.keep(c.line[:len(c.line)-len(c.token)])
		c.line = c.line[len(c.line)-len(c.token):]
	}
	c.releaseWhenWhole()
	return len(p), nil
}

func (c *streamCheck) takeLine(line string) {
	before, fields, found := strings.Cut(line, c.token+" ")
	if !found {
		c.keep([]byte(line))
		return
	}
	c.keep([]byte(before))
	report := streamReport{exit: -1, bytes: -1, copier: -1}
	for _, field := range strings.Fields(fields) {
		name, value, _ := strings.Cut(field, "=")
		number, err := strconv.ParseInt(value, 10, 64)
		switch {
		case err != nil:
		case name == "rc":
			report.exit = int(number)
		case name == "out":
			report.bytes = number
		case name == "tee":
			report.copier = int(number)
		}
	}
	if report.exit >= 0 && report.bytes >= 0 && report.copier >= 0 {
		c.report = &report
	}
}

func (c *streamCheck) keep(p []byte) {
	c.stderr = append(c.stderr, p...)
	if over := len(c.stderr) - stderrKept; over > 0 {
		c.stderr = c.stderr[over:]
	}
}

// releaseWhenWhole closes the pod's stdin once everything it wrote is here, or starts the stall clock while some
// is missing. Callers hold mu.
func (c *streamCheck) releaseWhenWhole() {
	if c.report == nil || c.writing {
		return
	}
	switch {
	case c.received >= c.report.bytes || c.report.copier != 0:
		c.release()
	case c.idle == nil:
		c.idle = time.AfterFunc(c.stall, c.release)
	default:
		c.idle.Reset(c.stall)
	}
}

func (c *streamCheck) setWriting(writing bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writing = writing
	if c.idle != nil {
		c.idle.Stop()
	}
}

// finish ends the exec's stdin and the stall clock.
func (c *streamCheck) finish() {
	c.setWriting(true)
	c.release()
}

// result is the call's answer once the exec has ended with streamErr.
func (c *streamCheck) result(streamErr error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.keep(c.line)
	said := strings.TrimSpace(string(c.stderr))
	switch {
	case c.writeErr != nil:
		return fmt.Errorf("exec: write the output: %w", c.writeErr)
	case streamErr != nil:
		return fmt.Errorf(execFailedSaying, streamErr, said)
	case c.report == nil:
		return fmt.Errorf("exec: %w: the pod's count never arrived (stderr: %s)", ErrStreamIncomplete, said)
	case c.report.exit != 0:
		return fmt.Errorf(execFailedSaying, utilexec.CodeExitError{Code: c.report.exit,
			Err: fmt.Errorf("command terminated with exit code %d", c.report.exit)}, said)
	case c.report.copier != 0:
		return fmt.Errorf("exec: %w: the copy in the pod failed (exit %d, stderr: %s)", ErrStreamIncomplete, c.report.copier, said)
	case c.report.bytes != c.received:
		return fmt.Errorf("exec: %w: %d of %d bytes (stderr: %s)", ErrStreamIncomplete, c.received, c.report.bytes, said)
	}
	return nil
}
