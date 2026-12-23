package tmpl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"time"
)

// Why a job got no answer.
var (
	// ErrSandboxUnavailable is the platform's fault: try again later.
	ErrSandboxUnavailable = errors.New("expressions cannot be evaluated right now")
	ErrTooSlow            = errors.New("the expressions took too long")
	ErrTooCostly          = errors.New("the expressions used too much memory")
)

const (
	defaultWorkerPath  = "/bin/excalibase-wfeval"
	defaultEvalTimeout = time.Second
	defaultTaskTimeout = 5 * time.Second
	defaultMemory      = 64 << 20
	defaultConcurrency = 2
	maxJobBytes        = 4 << 20
	maxReplyBytes      = 8 << 20
)

// Options of a Sandbox; zero values take the defaults.
type Options struct {
	Path        string        // of the worker binary
	EvalTimeout time.Duration // one expression
	TaskTimeout time.Duration // the whole job
	MemoryBytes int           // the child's data limit
	Concurrency int           // children at once
}

// Sandbox evaluates jobs, each in a child process of its own with a memory and a
// time limit, so an expression can only ever kill its own child.
type Sandbox struct {
	options Options
	slots   chan struct{}
}

// NewSandbox makes a sandbox.
func NewSandbox(o Options) *Sandbox {
	if o.Path == "" {
		o.Path = defaultWorkerPath
	}
	if o.EvalTimeout <= 0 {
		o.EvalTimeout = defaultEvalTimeout
	}
	if o.TaskTimeout <= 0 {
		o.TaskTimeout = defaultTaskTimeout
	}
	if o.MemoryBytes <= 0 {
		o.MemoryBytes = defaultMemory
	}
	if o.Concurrency <= 0 {
		o.Concurrency = defaultConcurrency
	}
	return &Sandbox{options: o, slots: make(chan struct{}, o.Concurrency)}
}

// Run evaluates one job.
func (s *Sandbox) Run(ctx context.Context, job Job) (Reply, error) {
	job.Scope = narrow(job.Scope, job.Items)
	encoded, err := json.Marshal(job)
	if err != nil {
		return Reply{}, fmt.Errorf("encode the job: %w", err)
	}
	if len(encoded) > maxJobBytes {
		return Reply{}, ErrTooLarge
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-ctx.Done():
		return Reply{}, unavailable(ctx.Err())
	}
	ctx, cancel := context.WithTimeout(ctx, s.options.TaskTimeout)
	defer cancel()
	cmd := s.command(ctx)
	out := &capped{limit: maxReplyBytes}
	cmd.Stdin, cmd.Stdout = bytes.NewReader(encoded), out
	if err := cmd.Start(); err != nil {
		return Reply{}, unavailable(err)
	}
	if err := cmd.Wait(); err != nil {
		return Reply{}, exitError(ctx, err)
	}
	return decodeReply(out.buffer.Bytes())
}

func unavailable(cause error) error { return fmt.Errorf("%w: %w", ErrSandboxUnavailable, cause) }

// command is the child: no environment of the server's, only the Go runtime's
// own settings.
func (s *Sandbox) command(ctx context.Context) *exec.Cmd {
	cmd := exec.CommandContext(ctx, s.options.Path, //nolint:gosec // our own binary, numbers as arguments
		strconv.Itoa(s.options.MemoryBytes),
		strconv.FormatInt(s.options.EvalTimeout.Milliseconds(), 10),
		strconv.FormatInt(s.options.TaskTimeout.Milliseconds(), 10))
	cmd.Env = []string{"GOMEMLIMIT=" + strconv.Itoa(s.options.MemoryBytes/2), "GOMAXPROCS=2"}
	cmd.WaitDelay = time.Second
	return cmd
}

// exitError says whose fault a dead child is.
func exitError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ErrTooSlow
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || ctx.Err() != nil {
		return unavailable(err)
	}
	switch exit.ExitCode() {
	case exitTooSlow:
		return ErrTooSlow
	case exitSetup:
		return fmt.Errorf("%w: the child could not set its limits", ErrSandboxUnavailable)
	}
	// The Go runtime ending for lack of memory, or the kernel killing it.
	return ErrTooCostly
}

// decodeReply keeps numbers as they were written.
func decodeReply(raw []byte) (Reply, error) {
	var reply Reply
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&reply); err != nil {
		return Reply{}, fmt.Errorf("%w: unreadable answer", ErrSandboxUnavailable)
	}
	return reply, nil
}

// capped keeps a child from filling the server's memory with its answer.
type capped struct {
	buffer bytes.Buffer
	limit  int
}

func (c *capped) Write(p []byte) (int, error) {
	if c.buffer.Len()+len(p) > c.limit {
		return 0, ErrTooLarge
	}
	return c.buffer.Write(p)
}
