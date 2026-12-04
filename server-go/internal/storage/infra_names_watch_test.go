package storage

import (
	"sync"
	"testing"
)

type recordingObserver struct {
	mu      sync.Mutex
	missing []string
	present []string
}

func (r *recordingObserver) Missing(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.missing = append(r.missing, id)
}

func (r *recordingObserver) Present(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.present = append(r.present, id)
}

func TestWatchReplaysWhatWasFoundBeforeTheObserverArrived(t *testing.T) {
	var watch InfraNamesWatch
	watch.Missing("proj-a")
	watch.Missing("proj-b")
	watch.Present("proj-b")
	late := &recordingObserver{}
	watch.Observe(late)

	if len(late.missing) != 1 || late.missing[0] != "proj-a" {
		t.Errorf("replayed %v, want only proj-a (proj-b came back before the observer)", late.missing)
	}
}

func TestWatchPassesLaterFindingsStraightOn(t *testing.T) {
	var watch InfraNamesWatch
	live := &recordingObserver{}
	watch.Observe(live)
	watch.Missing("proj-a")
	watch.Present("proj-a")

	if len(live.missing) != 1 || len(live.present) != 1 {
		t.Errorf("missing %v present %v, want one each", live.missing, live.present)
	}
}
