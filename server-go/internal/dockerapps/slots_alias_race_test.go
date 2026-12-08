package dockerapps

import (
	"context"
	"sync"
	"testing"
	"time"
)

// meetingEngine holds a container, once disconnected, until a second caller reaches it too (or a moment
// passes), which is how two alias moves of one container overlap on a real engine.
type meetingEngine struct {
	Engine
	mu      sync.Mutex
	arrived int
	meet    chan struct{}
}

func (e *meetingEngine) NetworkDisconnect(ctx context.Context, name, ref string, force bool) error {
	err := e.Engine.NetworkDisconnect(ctx, name, ref, force)
	e.mu.Lock()
	e.arrived++
	if e.arrived == 2 {
		close(e.meet)
	}
	e.mu.Unlock()
	select {
	case <-e.meet:
	case <-time.After(300 * time.Millisecond):
	}
	return err
}

// The drain's goroutine and the sweep both move the app's name; two moves of one container must not
// interleave (disconnect, disconnect, connect, connect: the second connect finds the endpoint already there).
func TestSetAlias_TwoMovesOfOneContainerDoNotInterleave(t *testing.T) {
	h, _ := servedBlueGreen(t, slotNow.Add(15*time.Minute))
	h.rt.aliasWork.Wait()
	blue := h.containerOf("dep-1")
	alias, err := h.rt.serviceAlias("web")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := h.rt.setAlias(ctx, testProject, blue.id, alias, true); err != nil {
		t.Fatal(err)
	}
	h.rt.engine = &meetingEngine{Engine: h.rt.engine, meet: make(chan struct{})}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = h.rt.setAlias(ctx, testProject, blue.id, alias, false)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Errorf("an overlapping alias move failed: %v", err)
		}
	}
}
