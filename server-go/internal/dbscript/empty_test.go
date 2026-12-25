package dbscript

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// A script whose input was closed before a byte of it arrived: the shell runs nothing and exits 0.
func TestAScriptThatArrivedEmptyIsNotFinished(t *testing.T) {
	empty := func(ctx context.Context, _ string) (string, error) {
		cmd := exec.CommandContext(ctx, "sh", "-s")
		cmd.Stdin = strings.NewReader("")
		out, err := cmd.Output()
		return string(out), err
	}
	for name, run := range map[string]func() (string, error){
		"psql":  func() (string, error) { return Psql(context.Background(), "SELECT 1", empty) },
		"mysql": func() (string, error) { return MySQL(context.Background(), "SELECT 1", empty) },
		"sh":    func() (string, error) { return Shell(context.Background(), "true", empty) },
	} {
		if _, err := run(); !errors.Is(err, ErrUnfinished) {
			t.Errorf("%s: an empty script was accepted: %v", name, err)
		}
	}
}
