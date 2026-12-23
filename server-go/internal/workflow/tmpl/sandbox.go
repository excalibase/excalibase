package tmpl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"
)

// Why a job got no answer.
var (
	// ErrSandboxUnavailable is the platform's fault: the child could not start or
	// set its limits, or there was no turn for it. Try again later.
	ErrSandboxUnavailable = errors.New("expressions cannot be evaluated right now")
	ErrTooSlow            = errors.New("the expressions took too long")
	ErrTimedOut           = errors.New("the task ran past its timeout")
	ErrTooCostly          = errors.New("the expressions used too much memory")
	ErrBadJob             = errors.New("the values cannot be passed to the expressions or back")
)

const (
	defaultWorkerPath  = "/bin/excalibase-wfeval"
	defaultEvalTimeout = time.Second
	defaultTaskTimeout = 5 * time.Second
	defaultMemory      = 64 << 20
	defaultConcurrency = 1 // the server's memory limit has room for one
	defaultMaxWait     = 10 * time.Second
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
	MaxWait     time.Duration // for a turn
}

// Sandbox evaluates jobs, each in a child process of its own with a memory and a
// time limit, so an expression can only ever kill its own child.
type Sandbox struct {
	options Options
	turns   *turns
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
	if o.MaxWait <= 0 {
		o.MaxWait = defaultMaxWait
	}
	return &Sandbox{options: o, turns: newTurns(o.Concurrency)}
}

// Ready reports whether the worker program is there to be started, for a check
// when the server starts.
func (s *Sandbox) Ready() error {
	info, err := os.Stat(s.options.Path)
	if err != nil {
		return unavailable(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return unavailable(fmt.Errorf("%s is not a program", s.options.Path))
	}
	return nil
}

// Run evaluates one job.
func (s *Sandbox) Run(ctx context.Context, job Job) (Reply, error) {
	if err := s.wait(ctx, job.Project); err != nil {
		return Reply{}, unavailable(err)
	}
	defer s.turns.release(job.Project)
	// Only the job with the turn is parsed and copied, so waiting ones cost nothing.
	encoded, err := encode(job)
	if err != nil {
		return Reply{}, err
	}
	// Both limits start here, after the wait for a turn.
	limit, tooSlow := s.options.TaskTimeout, ErrTooSlow
	if job.Timeout > 0 && job.Timeout < limit {
		limit, tooSlow = job.Timeout, ErrTimedOut
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := s.command(ctx, limit)
	out := &capped{limit: maxReplyBytes}
	cmd.Stdin, cmd.Stdout = bytes.NewReader(encoded), out
	if err := cmd.Start(); err != nil {
		return Reply{}, unavailable(err)
	}
	err = cmd.Wait()
	if out.over {
		return Reply{}, ErrTooLarge // whatever became of the child after it was cut off
	}
	if err != nil {
		if err = exitError(ctx, err); errors.Is(err, ErrTooSlow) && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = tooSlow
		}
		return Reply{}, err
	}
	return decodeReply(out.buffer.Bytes())
}

func (s *Sandbox) wait(ctx context.Context, project string) error {
	ctx, cancel := context.WithTimeout(ctx, s.options.MaxWait)
	defer cancel()
	return s.turns.acquire(ctx, project)
}

// encode writes the job for the child, with only what its templates name.
func encode(job Job) ([]byte, error) {
	size := 0
	for _, item := range job.Items {
		size += sourceBytes(item.Source)
	}
	if size > maxJobBytes {
		return nil, ErrTooLarge
	}
	job.Scope = narrow(job.Scope, job.Items)
	encoded, err := json.Marshal(job)
	if err != nil {
		return nil, ErrBadJob
	}
	if len(encoded) > maxJobBytes {
		return nil, ErrTooLarge
	}
	return encoded, nil
}

// sourceBytes is the length of the templates inside v.
func sourceBytes(v any) int {
	n := 0
	switch val := v.(type) {
	case string:
		return len(val)
	case map[string]any:
		for _, item := range val {
			n += sourceBytes(item)
		}
	case []any:
		for _, item := range val {
			n += sourceBytes(item)
		}
	}
	return n
}

func unavailable(cause error) error { return fmt.Errorf("%w: %w", ErrSandboxUnavailable, cause) }

// command is the child: no environment of the server's, only the Go runtime's
// own settings.
func (s *Sandbox) command(ctx context.Context, limit time.Duration) *exec.Cmd {
	cmd := exec.CommandContext(ctx, s.options.Path, //nolint:gosec // our own binary, numbers as arguments
		strconv.Itoa(s.options.MemoryBytes),
		strconv.FormatInt(s.options.EvalTimeout.Milliseconds(), 10),
		strconv.FormatInt(limit.Milliseconds(), 10))
	cmd.Env = []string{"GOMEMLIMIT=" + strconv.Itoa(s.options.MemoryBytes/2), "GOMAXPROCS=2"}
	cmd.WaitDelay = time.Second
	return cmd
}

// exitError says whose fault a dead child is. A child that ran and failed is the
// task's: calling it the platform's would try the same job for ever.
func exitError(ctx context.Context, err error) error {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return ErrTooSlow
	case ctx.Err() != nil:
		return unavailable(ctx.Err())
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return ErrBadJob
	}
	switch exit.ExitCode() {
	case exitTooSlow:
		return ErrTooSlow
	case exitSetup:
		return fmt.Errorf("%w: the child could not set its limits", ErrSandboxUnavailable)
	case exitBadJob:
		return ErrBadJob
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
		return Reply{}, ErrBadJob
	}
	return reply, nil
}

// capped keeps a child from filling the server's memory with its answer.
type capped struct {
	buffer bytes.Buffer
	limit  int
	over   bool
}

func (c *capped) Write(p []byte) (int, error) {
	if c.buffer.Len()+len(p) > c.limit {
		c.over = true
		return 0, ErrTooLarge
	}
	return c.buffer.Write(p)
}
