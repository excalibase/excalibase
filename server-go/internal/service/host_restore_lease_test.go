package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1395 on a single host: one platform process, but its recovery pass takes a lease the run lost.

// turnWait is how long the pass of these tests waits for its turn to open a database.
const turnWait = 50 * time.Millisecond

// hostWorld is a single host whose customers write whenever the database lets them in.
type hostWorld struct {
	*faultyPostgresHost
	c       *cutRestore
	adapter *DockerBackupAdapter
	// rows are in the database that stands, copied of them in a copy; lost went with a removal, in no copy.
	rows, copied, lost, removals, created, opened int
	closed, shut                                  bool
	before                                        func(call string)
	calls                                         []string
	passErrs                                      []error
}

func newHostWorld(t *testing.T, documentDB bool) *hostWorld {
	t.Helper()
	c := hostPostgresCutRestore(documentDB)(t)
	c.restorer.after = immediately
	a := c.cluster.(*DockerBackupAdapter)
	w := &hostWorld{faultyPostgresHost: a.docker.(*faultyPostgresHost), c: c, adapter: a}
	a.SetDockerClient(w)
	return w
}

func hostDatabase() string { return provisioner.DatabaseContainerName("dk-1") }

func (w *hostWorld) standing() bool { return w.containers.ids[hostDatabase()] != "" }

func (w *hostWorld) on(call string) {
	if w.standing() && w.running[hostDatabase()] && !w.closed && !w.shut {
		w.rows++
	}
	w.calls = append(w.calls, call)
	if w.before != nil {
		w.before(call)
	}
}

func (w *hostWorld) ContainerState(ctx context.Context, id string) (provisioner.ContainerState, error) {
	w.on("state")
	return w.faultyPostgresHost.ContainerState(ctx, id)
}

func (w *hostWorld) CopyFromContainer(ctx context.Context, id, src string) (io.ReadCloser, error) {
	w.on("copy from")
	return w.faultyPostgresHost.CopyFromContainer(ctx, id, src)
}

func (w *hostWorld) CreateContainerSpec(ctx context.Context, spec provisioner.ContainerSpec) (string, error) {
	w.on("create " + spec.Name)
	if spec.Name == hostDatabase() {
		w.created++
		w.shut, w.closed = true, false
	}
	return w.faultyPostgresHost.CreateContainerSpec(ctx, spec)
}

func (w *hostWorld) CreateContainer(ctx context.Context, name, image string, env, ports map[string]string, limits provisioner.ContainerLimits) (string, error) {
	return w.CreateContainerSpec(ctx, provisioner.ContainerSpec{Name: name, Image: image, Env: env, Ports: ports, Limits: limits})
}

func (w *hostWorld) RemoveContainer(ctx context.Context, id string) error {
	w.on("remove " + id)
	stood := w.standing()
	err := w.faultyPostgresHost.RemoveContainer(ctx, id)
	if stood && !w.standing() {
		w.removals++
		w.lost += w.rows - w.copied
		w.rows, w.copied = 0, 0
	}
	return err
}

func (w *hostWorld) ExecInContainerStdin(ctx context.Context, id string, cmd []string, stdin string) (string, error) {
	w.on("exec")
	out, err := w.faultyPostgresHost.ExecInContainerStdin(ctx, id, cmd, stdin)
	if err != nil {
		return out, err
	}
	switch stdin {
	case closeHBASQL:
		w.closed, w.copied = true, w.rows
	case reopenHBASQL:
		w.closed = false
	case admitHBASQL:
		w.shut = false
		w.opened++
	}
	return out, nil
}

// reopen is what the pass asks the adapter to do, with a time limit of its own.
func (w *hostWorld) reopen(ctx context.Context, inst *domain.DatabaseInstance) error {
	ctx, cancel := context.WithTimeout(ctx, turnWait)
	defer cancel()
	err := w.adapter.ResumeWrites(ctx, inst)
	w.passErrs = append(w.passErrs, err)
	return err
}

// pass is the recovery pass of the same process, taking the lease the run lost.
func (w *hostWorld) pass() {
	w.c.world.loseLease()
	s := recoveryOf(w.c.world, w.c.world)
	s.SetRestoreWriteResumer(w.reopen)
	s.RecoverInterruptedInPlaceRestores(context.Background())
}

func (w *hostWorld) restore() error {
	err := w.c.restorer.Restore(context.Background(), w.adapter, "dk-1", w.c.request)
	// The first backup of a rebuilt database goes on after the answer.
	w.c.restorer.newBackups.Wait()
	return err
}

// once runs do before the first call of that name.
func (w *hostWorld) once(name string, do func()) {
	done := false
	w.before = func(call string) {
		if !done && call == name {
			done = true
			do()
		}
	}
}

func TestASingleHostRunWhoseLeaseIsGoneRemovesNothing(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		w := newHostWorld(t, documentDB)
		original := w.containers.ids[hostDatabase()]
		w.once("copy from", w.c.world.loseLease)

		err := w.restore()

		if !errors.Is(err, errRunLost) || w.removals != 0 || w.containers.ids[hostDatabase()] != original {
			t.Errorf("documentdb=%v: removed %d, answer %v", documentDB, w.removals, err)
		}
		gateway := provisioner.DocumentDBGatewayName("dk-1")
		if documentDB && w.containers.ids[gateway] == "" {
			t.Error("the gateway was removed by a run that had lost its project")
		}
	}
}

// A first restore, and one whose copy from before is put back, which removes a database a second time.
func TestASingleHostPassAtAnyCallOfARestoreLosesNoRow(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		for _, removals := range []int{1, 2} {
			walkHostRun(t, fmt.Sprintf("documentdb=%v removals=%d", documentDB, removals), removals, func() *hostWorld {
				w := newHostWorld(t, documentDB)
				if removals == 2 {
					w.c.world.failOnce = map[string]error{"reapply-credentials": errInjectedStop}
				}
				return w
			})
		}
	}
}

// walkHostRun has the pass run at each engine call of a restore in turn.
func walkHostRun(t *testing.T, name string, removals int, build func() *hostWorld) {
	t.Helper()
	clean := build()
	err := clean.restore()
	if (err == nil) != (removals == 1) || clean.removals != removals || clean.lost != 0 || clean.opened != 1 {
		t.Fatalf("%s: undisturbed: %v, removed %d, lost %d, opened %d", name, err, clean.removals, clean.lost, clean.opened)
	}
	for k := 1; k <= len(clean.calls); k++ {
		w := build()
		w.atCall(k, w.pass)
		if err := w.restore(); w.lost != 0 {
			t.Errorf("%s: pass at %d %q: %d confirmed rows lost, answer %v", name, k, clean.calls[k-1], w.lost, err)
		}
	}
}

// atCall runs do before the k-th engine call, and not again from inside it.
func (w *hostWorld) atCall(k int, do func()) {
	seen, busy := 0, false
	w.before = func(string) {
		if seen++; seen == k && !busy {
			busy = true
			do()
			busy = false
		}
	}
}

func TestTheReopenWaitsWhileASingleHostDatabaseIsRemoved(t *testing.T) {
	w := newHostWorld(t, false)
	inst, err := w.c.world.instances.FindByProjectID("dk-1")
	if err != nil {
		t.Fatal(err)
	}
	var during error
	w.once("remove "+hostDatabase(), func() { during = w.reopen(context.Background(), inst) })

	if err := w.restore(); err != nil || w.removals != 1 || w.lost != 0 {
		t.Fatalf("removed %d, lost %d: %v", w.removals, w.lost, err)
	}

	if !errors.Is(during, context.DeadlineExceeded) {
		t.Fatalf("a reopen during the removal answered %v", during)
	}
	if err := w.reopen(context.Background(), inst); err != nil {
		t.Errorf("a reopen after the removal: %v", err)
	}
}

func TestASingleHostLeaseLostAfterTheRemovalCreatesAndOpensNothing(t *testing.T) {
	for _, at := range []string{"remove " + hostDatabase(), "create " + hostDatabase()} {
		w := newHostWorld(t, false)
		w.once(at, w.c.world.loseLease)

		err := w.restore()

		created := map[bool]int{true: 1, false: 0}[at == "create "+hostDatabase()]
		if !errors.Is(err, errRunLost) || w.created != created || w.opened != 0 {
			t.Errorf("lost at %q: created %d, opened %d, answer %v", at, w.created, w.opened, err)
		}
	}
}

func TestASecondSingleHostRestoreAfterALostLeaseRuns(t *testing.T) {
	w := newHostWorld(t, false)
	w.once("copy from", w.pass)
	if err := w.restore(); err == nil || w.removals != 0 {
		t.Fatalf("removed %d, answer %v", w.removals, err)
	}
	w.before = nil

	err := w.restore()

	if err != nil || w.removals != 1 || w.lost != 0 || w.opened != 1 {
		t.Fatalf("%s", fmt.Sprintf("removed %d, lost %d, opened %d: %v", w.removals, w.lost, w.opened, err))
	}
}
