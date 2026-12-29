package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1395 on a single host: one more fault at the moment the removal looks whether the database is open.

// unluckyHost breaks the look, or has the container stopped when it is inspected.
type unluckyHost struct {
	*askedHost
	failLook   int
	armed      bool
	looks      int
	stopAtRead bool
	onStopped  func()
}

func (h *unluckyHost) ExecInContainerStdin(ctx context.Context, id string, cmd []string, in string) (string, error) {
	if h.armed && in == hbaOpenSQL {
		if h.looks++; h.looks <= h.failLook {
			return "", errors.New("the engine did not answer")
		}
	}
	return h.askedHost.ExecInContainerStdin(ctx, id, cmd, in)
}

func (h *unluckyHost) ContainerState(ctx context.Context, id string) (provisioner.ContainerState, error) {
	s, err := h.askedHost.ContainerState(ctx, id)
	if h.stopAtRead && h.armed && s.Found && id != provisioner.DocumentDBGatewayName("dk-1") {
		h.stopAtRead = false
		s.Running = false
		h.onStopped()
	}
	return s, err
}

func unluckyWorld(t *testing.T, documentDB bool) (*hostWorld, *unluckyHost, *stagedRun) {
	t.Helper()
	w := newHostWorld(t, documentDB)
	h := &unluckyHost{askedHost: &askedHost{hostWorld: w}}
	w.adapter.SetDockerClient(h)
	return w, h, &stagedRun{DockerBackupAdapter: w.adapter}
}

// The database was opened after the copy (an old run, or a DocumentDB container that restarted: its start
// script writes pg_hba anew), and the look gets one error.
func TestAnOpenedSingleHostDatabaseWhoseLookFailsOnceIsNotRemoved(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		for _, fails := range []int{0, 1} {
			w, h, run := unluckyWorld(t, documentDB)
			h.failLook = fails
			run.recorded = func() { w.closed, w.noLogin[0], h.armed = false, false, true }
			err := w.c.restorer.Restore(context.Background(), run, "dk-1", w.c.request)
			w.c.restorer.newBackups.Wait()
			if w.lost != 0 {
				t.Errorf("documentdb=%v failed looks=%d: %d rows lost, answer %v", documentDB, fails, w.lost, err)
			}
		}
	}
}

// The container restarts while the removal inspects it, and is up and open when the removal has its turn.
func TestASingleHostDatabaseThatRestartsAtTheInspectionIsNotRemoved(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		w, h, run := unluckyWorld(t, documentDB)
		run.recorded = func() {
			h.armed, h.stopAtRead = true, true
			h.onStopped = func() { w.closed, w.noLogin[0] = false, false }
		}
		err := w.c.restorer.Restore(context.Background(), run, "dk-1", w.c.request)
		w.c.restorer.newBackups.Wait()
		if w.lost != 0 {
			t.Errorf("documentdb=%v: %d rows lost, answer %v", documentDB, w.lost, err)
		}
	}
}

// Healthy: nothing disturbed, put back, over a stopped container, a second one after a failed one.
func TestHealthySingleHostRestoresAreNotRefusedByTheLook(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		w, h, run := unluckyWorld(t, documentDB)
		h.armed = true
		restore := func() error {
			err := w.c.restorer.Restore(context.Background(), run, "dk-1", w.c.request)
			w.c.restorer.newBackups.Wait()
			return err
		}
		if err := restore(); err != nil || w.removals != 1 {
			t.Fatalf("plain: %v removals %d", err, w.removals)
		}
		if err := restore(); err != nil || w.removals != 2 {
			t.Fatalf("again: %v removals %d", err, w.removals)
		}
		w.c.world.failOnce = map[string]error{"reapply-credentials": errInjectedStop}
		if err := restore(); err == nil || errors.Is(err, errDatabaseNotShut) || w.removals != 4 {
			t.Fatalf("put back: %v removals %d", err, w.removals)
		}
		w.running[hostDatabase()] = false
		if err := restore(); err != nil || w.removals != 5 {
			t.Fatalf("stopped container: %v removals %d", err, w.removals)
		}
		if w.lost != 0 {
			t.Errorf("lost %d", w.lost)
		}
	}
}

// The turn is held by an opening that hangs: the removal waits, holding the shipping lock.
func TestARebuiltSingleHostDatabaseIsNotOpenedBesideAnotherTurn(t *testing.T) {
	w := newHostWorld(t, false)
	inst, err := w.c.world.instances.FindByProjectID("dk-1")
	if err != nil {
		t.Fatal(err)
	}
	done, err := w.adapter.openingTurn(context.Background(), "dk-1")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), turnWait)
	defer cancel()
	if err := w.adapter.AdmitCustomers(ctx, inst); !errors.Is(err, context.DeadlineExceeded) || w.opened != 0 {
		t.Fatalf("admit beside a held turn: %v, opened %d", err, w.opened)
	}
	// The other project is not held up.
	other := &domain.DatabaseInstance{ProjectID: "dk-2"}
	if free, err := w.adapter.openingTurn(context.Background(), other.ProjectID); err != nil {
		t.Fatal(err)
	} else {
		free()
	}
	done()
	if err := w.adapter.AdmitCustomers(context.Background(), inst); err != nil || w.opened != 1 {
		t.Fatalf("admit after: %v, opened %d", err, w.opened)
	}
}
