package warmpool

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// fakeRoom answers the room check and notes when the server's turn is taken
// and given back, in the steps' log.
type fakeRoom struct {
	steps *fakeSteps
	err   error
	asked []PodState
}

func (r *fakeRoom) Reserve(_ context.Context, _ Database, pod PodState) (func(), error) {
	r.asked = append(r.asked, pod)
	if r.err != nil {
		return nil, r.err
	}
	r.steps.note("room")
	return func() { r.steps.note("room released") }, nil
}

func withRoom(w *poolWorld, err error) *fakeRoom {
	room := &fakeRoom{steps: w.steps, err: err}
	w.pool.cfg.Room = room
	return room
}

// No room: the wake writes nothing at all, so an awake database keeps its size
// and the caller can ask again.
func TestWakeWithoutRoomChangesNothing(t *testing.T) {
	for name, steps := range map[string]*fakeSteps{"warm": warmSteps(), "cold": {fenced: true, hibernated: true}} {
		w := newPoolWorld(t, steps)
		withRoom(w, ErrNoRoom)
		if err := w.pool.Wake(context.Background(), testDatabase()); !errors.Is(err, ErrNoRoom) {
			t.Fatalf("%s: %v", name, err)
		}
		if got := w.actions(); len(got) != 0 {
			t.Fatalf("%s: wrote %v without room", name, got)
		}
		if len(w.woken) != 0 {
			t.Fatalf("%s: after-wake ran", name)
		}
	}
}

// The server's turn is held from the check until the kubelet applied the sold
// size, then given back before the slow part (Postgres starting).
func TestWakeHoldsTheServersTurnUntilTheSizeIsApplied(t *testing.T) {
	w := newPoolWorld(t, warmSteps())
	room := withRoom(w, nil)
	if err := w.pool.Wake(context.Background(), testDatabase()); err != nil {
		t.Fatal(err)
	}
	w.pool.WaitWatchers() // the backup resumes after the answer
	want := []string{"room", "attach", "resize sold", "room released", "attach", "stamp", "unfence", "resume backups"}
	if got := w.actions(); !slices.Equal(got, want) {
		t.Fatalf("steps %v, want %v", got, want)
	}
	if len(room.asked) != 1 || !room.asked[0].Exists || room.asked[0].Requested != warmSize {
		t.Fatalf("the check was not given the warm pod: %+v", room.asked)
	}
}

// A cold database is checked for its whole size before hibernation is lifted.
func TestWakeChecksTheRoomBeforeACold(t *testing.T) {
	w := newPoolWorld(t, &fakeSteps{fenced: true, hibernated: true})
	room := withRoom(w, nil)
	if err := w.pool.Wake(context.Background(), testDatabase()); err != nil {
		t.Fatal(err)
	}
	if indexOf(t, w.actions(), "room") > indexOf(t, w.actions(), "unhibernate") || room.asked[0].Exists {
		t.Fatalf("steps %v, asked %+v", w.actions(), room.asked)
	}
}

// A wake that fails after the check gives the turn back.
func TestWakeGivesTheTurnBackWhenItFails(t *testing.T) {
	steps := warmSteps()
	steps.infeasible = true
	w := newPoolWorld(t, steps)
	withRoom(w, nil)
	if err := w.pool.Wake(context.Background(), testDatabase()); !errors.Is(err, ErrResizeInfeasible) {
		t.Fatal(err)
	}
	if !slices.Contains(w.actions(), "room released") {
		t.Fatalf("the turn was kept: %v", w.actions())
	}
}
