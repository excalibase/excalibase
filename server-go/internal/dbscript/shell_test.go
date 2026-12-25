package dbscript

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// sh exits 0 on half a script too, even with set -eu.
func TestAShellScriptHasSucceededOnlyWhenItsLastLineRan(t *testing.T) {
	var sent string
	out, err := Shell(context.Background(), "set -eu\ntrue\n", answering("x\n"+Done+"\n", nil, &sent))
	if err != nil || out != "x\n" || !strings.HasSuffix(sent, "true\nrc=$?\necho "+Done+"\nexit $rc\n") {
		t.Fatalf("%q, %v, sent %q", out, err, sent)
	}
	if _, err := Shell(context.Background(), "set -eu\ntrue\n", answering("x\n", nil, nil)); !errors.Is(err, ErrUnfinished) {
		t.Fatalf("%v", err)
	}
}

// The scripts that print a file with no line break, and the ones that fail without set -e.
func TestTheShellWrapperKeepsTheScriptsOwnOutputAndStatus(t *testing.T) {
	local := func(ctx context.Context, script string) (string, error) {
		cmd := exec.CommandContext(ctx, "sh", "-s")
		cmd.Stdin = strings.NewReader(script)
		out, err := cmd.Output()
		return string(out), err
	}
	if out, err := Shell(context.Background(), "printf ready", local); err != nil || out != "ready" {
		t.Fatalf("%q, %v", out, err)
	}
	var exit *exec.ExitError
	if _, err := Shell(context.Background(), "set -u\nfalse", local); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("a failed last command: %v", err)
	}
}
