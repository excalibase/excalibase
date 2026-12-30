package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1371: on a single host giving up on an exec does not stop the command, so
// a statement that closes or opens a database must be waited for: one that
// lands after we moved on undoes what came next.

const slowStatementTakes = 200 * time.Millisecond

// slowEngine runs the statement holding slow for a while. A caller that stops
// waiting gets its context's error, and the statement still takes effect.
type slowEngine struct {
	provisioner.DockerClient
	slow    string
	mu      sync.Mutex
	effects []string
	running sync.WaitGroup
}

func (e *slowEngine) ContainerState(context.Context, string) (provisioner.ContainerState, error) {
	return provisioner.ContainerState{Found: true, Running: true, ID: "c1"}, nil
}

func (e *slowEngine) ExecInContainerStdin(ctx context.Context, _ string, _ []string, stdin string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !strings.Contains(stdin, e.slow) {
		return slowAnswer(stdin), nil
	}
	done := make(chan struct{})
	e.running.Add(1)
	go func() {
		defer e.running.Done()
		defer close(done)
		time.Sleep(slowStatementTakes)
		e.mu.Lock()
		defer e.mu.Unlock()
		e.effects = append(e.effects, "slow")
	}()
	select {
	case <-done:
		return slowAnswer(stdin), nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (e *slowEngine) landed() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.effects)
}

func slowAnswer(stdin string) string {
	switch {
	case strings.Contains(stdin, "super_read_only = ON"):
		return "1\n"
	case strings.Contains(stdin, "read_only = OFF"):
		return "0\n"
	case strings.Contains(stdin, "PROCESSLIST"):
		return ""
	case stdin == hbaOpenSQL:
		return "t\n"
	}
	return "0\n"
}

// givenUpAfterTheFirstAnswer is a limit that runs out during the slow statement.
func givenUpAfterTheFirstAnswer(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), slowStatementTakes/4)
	t.Cleanup(cancel)
	return ctx
}

func TestAStatementThatClosesOrOpensAHostDatabaseIsWaitedFor(t *testing.T) {
	inst := &domain.DatabaseInstance{ProjectID: "p1", Namespace: "c1"}
	postgres := func(e *slowEngine) *DockerBackupAdapter {
		a := NewDockerBackupAdapter(DockerBackupAdapterConfig{})
		a.SetDockerClient(e)
		return a
	}
	mysql := func(e *slowEngine) *HostMySQLBackupAdapter {
		return &HostMySQLBackupAdapter{docker: e}
	}
	for _, way := range []struct {
		name, slow string
		run        func(context.Context, *slowEngine) error
	}{
		{"Postgres close", addRejectEdit, func(ctx context.Context, e *slowEngine) error { return postgres(e).StopWrites(ctx, inst) }},
		{"Postgres open", "COPY (SELECT 1)", func(ctx context.Context, e *slowEngine) error { return postgres(e).ResumeWrites(ctx, inst) }},
		{"MySQL close", "super_read_only = ON", func(ctx context.Context, e *slowEngine) error { return mysql(e).StopWrites(ctx, inst) }},
		{"MySQL open", "read_only = OFF", func(ctx context.Context, e *slowEngine) error { return mysql(e).ResumeWrites(ctx, inst) }},
	} {
		t.Run(way.name, func(t *testing.T) {
			engine := &slowEngine{slow: way.slow}
			err := way.run(givenUpAfterTheFirstAnswer(t), engine)
			landed := engine.landed()
			engine.running.Wait()
			if landed != engine.landed() || landed == 0 {
				t.Fatalf("returned (%v) with the statement still to land: %d of %d", err, landed, engine.landed())
			}
		})
	}
}

// fenceWatch loses the run while the old server is being fenced, and notes
// whether that cut the fence off.
type fenceWatch struct {
	*upgradeEngine
	lose func()
	cut  error
}

func (f *fenceWatch) ExecInContainerStdin(ctx context.Context, id string, cmd []string, stdin string) (string, error) {
	if strings.HasPrefix(stdin, provisioner.FenceScript()) {
		f.lose()
		f.cut = ctx.Err()
	}
	return f.upgradeEngine.ExecInContainerStdin(ctx, id, cmd, stdin)
}

// The fence shuts the old server: cut off, it could land after the actor that
// took the run over had lifted it.
func TestALostUpgradeRunDoesNotCutItsFenceOff(t *testing.T) {
	w := newDockerUpgradeWorld(t)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	watch := &fenceWatch{upgradeEngine: w.engine, lose: func() {
		cancel(fmt.Errorf("%w: no heartbeat landed", errRunTakenOver))
		w.progress.holdErr = errors.New("dial tcp: connection refused")
	}}
	w.upgrader.adapter.SetDockerClient(watch)

	outcome := w.upgrader.Convert(ctx, w.inst, w.run(), w.progress)

	if watch.cut != nil {
		t.Errorf("the fence was cut off: %v", watch.cut)
	}
	if outcome.Converted || !errors.Is(outcome.Cause, errRunTakenOver) {
		t.Errorf("outcome = %+v", outcome)
	}
}
