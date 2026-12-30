//go:build integration

package provisioner

import (
	"context"
	"errors"
	"testing"
	"time"
)

// EXC-1284: a command that never ends does not hold its caller past the caller's own context, and one that ends
// in time is read to its end.
func TestExecInContainerStdinEndsWithItsContextOnARealEngine(t *testing.T) {
	// Through the engine proxy, as a single host's platform reaches its engine.
	direct, docker := platformEngine(t)
	id, err := docker.CreateContainerSpec(t.Context(), databaseSpec(newTestProject(t, direct)))
	if err != nil {
		t.Fatal(err)
	}
	if err := docker.StartContainer(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	out, err := docker.ExecInContainerStdin(t.Context(), id, []string{"sh", "-s"}, "sleep 3; echo done\n")
	if err != nil || out != "done\n" {
		t.Fatalf("a command that ends: %q %v", out, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	started := time.Now()
	_, err = docker.ExecInContainerStdin(ctx, id, []string{"sh", "-s"}, "sleep 40; echo done\n")
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 10*time.Second {
		t.Errorf("a command that does not end: %v after %s", err, time.Since(started))
	}
}
