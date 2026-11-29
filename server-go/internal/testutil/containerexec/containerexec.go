// Package containerexec runs commands in a testcontainers container and reads
// their output. A bare container.Exec whose output is not drained can report
// exit code 0 before the command has finished, so a login that was refused, or
// a command that failed, looked like a success (EXC-906). Every Exec in a test
// goes through here instead.
package containerexec

import (
	"context"
	"fmt"
	"io"
	"testing"

	tcexec "github.com/testcontainers/testcontainers-go/exec"
)

// Execer is the part of a testcontainers container that runs a command.
type Execer interface {
	Exec(ctx context.Context, cmd []string, options ...tcexec.ProcessOption) (int, io.Reader, error)
}

// Run executes argv and returns the exit code and everything the command
// wrote, stdout then stderr, without Docker's stream framing.
func Run(ctx context.Context, container Execer, argv []string, options ...tcexec.ProcessOption) (int, string, error) {
	options = append([]tcexec.ProcessOption{tcexec.Multiplexed()}, options...)
	code, reader, err := container.Exec(ctx, argv, options...)
	if err != nil {
		return code, "", err
	}
	if reader == nil {
		return code, "", nil
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		return code, string(body), fmt.Errorf("read output: %w", err)
	}
	return code, string(body), nil
}

// Must runs argv and stops the test unless it exits 0; it returns the output.
func Must(ctx context.Context, t testing.TB, container Execer, argv []string, options ...tcexec.ProcessOption) string {
	t.Helper()
	failed, message, out := must(ctx, container, argv, options...)
	if failed {
		t.Fatal(message)
	}
	return out
}

// must is Must without the testing.TB, so a test can see the failure.
func must(ctx context.Context, container Execer, argv []string, options ...tcexec.ProcessOption) (bool, string, string) {
	code, out, err := Run(ctx, container, argv, options...)
	if err != nil {
		return true, fmt.Sprintf("exec %v: %v\n%s", argv, err, out), out
	}
	if code != 0 {
		return true, fmt.Sprintf("exec %v: exit %d\n%s", argv, code, out), out
	}
	return false, "", out
}

func mustFailure(container Execer, argv []string) (bool, string) {
	failed, message, _ := must(context.Background(), container, argv)
	return failed, message
}
