package dockerapps

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/excalibase/provisioning-poc/internal/k8s"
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
func TestReconcileAliases_TwoRunsOfOneAppDoNotInterleave(t *testing.T) {
	h, _ := servedBlueGreen(t, slotNow.Add(15*time.Minute))
	h.rt.aliasWork.Wait()
	alias, err := h.rt.serviceAlias("web")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := h.rt.setAlias(ctx, testProject, h.containerOf("dep-1").id, alias, true); err != nil {
		t.Fatal(err)
	}
	h.rt.engine = &meetingEngine{Engine: h.rt.engine, meet: make(chan struct{})}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = h.rt.reconcileAliases(ctx, testProject, slotTestApp, time.Now().Add(time.Hour))
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Errorf("an overlapping alias move failed: %v", err)
		}
	}
}

// pausingEngine runs during once, just before the first container is taken off its network.
type pausingEngine struct {
	Engine
	once   sync.Once
	during func()
}

func (e *pausingEngine) NetworkDisconnect(ctx context.Context, name, ref string, force bool) error {
	e.once.Do(e.during)
	return e.Engine.NetworkDisconnect(ctx, name, ref, force)
}

// The sweep has decided the old copy loses the app's name; a switch back lands before it is taken off.
func TestReconcileAliases_ASwitchBackMeanwhileKeepsTheNameOnWhatServes(t *testing.T) {
	until := time.Now().Add(48 * time.Hour)
	h := newHarness(t, func(o *Options) { o.AliasDrain = time.Hour })
	h.rollout(freeApp(), "dep-1")
	ctx := context.Background()
	if err := h.rt.FlipAppSlot(ctx, testDB, h.startSlot("dep-2", k8s.SlotGreen), k8s.SlotGreen, until); err != nil {
		t.Fatal(err)
	}
	back := slotWorkload(t, "dep-1", k8s.SlotBlue)
	switched := make(chan error, 1)
	h.rt.engine = &pausingEngine{Engine: h.rt.engine, during: func() {
		go func() { switched <- h.rt.FlipAppSlot(ctx, testDB, back, k8s.SlotBlue, until) }()
		select {
		case err := <-switched:
			switched <- err
		case <-time.After(300 * time.Millisecond):
		}
	}}
	if err := h.rt.reconcileAliases(ctx, testProject, slotTestApp, time.Now().Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := <-switched; err != nil {
		t.Fatal(err)
	}
	if !h.routedTo("dep-1") || !slices.Contains(h.aliasHolders(), "dep-1") {
		t.Fatalf("dep-1 serves but the app's name is on %v", h.aliasHolders())
	}
}

// A deploy that started after the sweep read the app owns its copies' names.
func TestReconcileAliases_LeavesAnAppThatIsDeploying(t *testing.T) {
	h, _ := servedBlueGreen(t, time.Now().Add(48*time.Hour))
	h.rt.aliasWork.Wait()
	alias, _ := h.rt.serviceAlias("web")
	ctx := context.Background()
	if err := h.rt.setAlias(ctx, testProject, h.containerOf("dep-1").id, alias, true); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.updateRecord(testProject, slotTestApp, func(record *appRecord) error {
		record.Pending = &pendingDeploy{Deploy: "dep-1"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.reconcileAliases(ctx, testProject, slotTestApp, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(h.aliasHolders(), "dep-1") {
		t.Fatal("the name was taken off a copy being deployed")
	}
}

// One app whose container hangs holds its own lock only, and a flip waiting on it ends with its caller.
func TestAliasLock_IsPerAppAndEndsWithTheCaller(t *testing.T) {
	h, _ := servedBlueGreen(t, time.Now().Add(48*time.Hour))
	h.rt.aliasWork.Wait()
	release, err := h.rt.lockAliases(context.Background(), testProject, slotTestApp)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	other, err := h.rt.lockAliases(ctx, testProject, "another-app")
	if err != nil {
		t.Fatalf("another app waits on this one: %v", err)
	}
	other()
	err = h.rt.FlipAppSlot(ctx, testDB, slotWorkload(t, "dep-1", k8s.SlotBlue), k8s.SlotBlue, time.Now().Add(time.Hour))
	if !errors.Is(err, context.DeadlineExceeded) || !h.routedTo("dep-2") {
		t.Fatalf("flip past a held lock: %v", err)
	}
}

// cutEngine ends the caller during the disconnect, and refuses calls whose context has ended, as a real engine's client does.
type cutEngine struct {
	Engine
	cut func()
	// failure is what the disconnect answers although the container was taken off.
	failure error
}

func (e *cutEngine) NetworkDisconnect(ctx context.Context, name, ref string, force bool) error {
	err := e.Engine.NetworkDisconnect(ctx, name, ref, force)
	e.cut()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.Join(err, e.failure)
}

func (e *cutEngine) NetworkConnect(ctx context.Context, name, ref string, settings *network.EndpointSettings) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return e.Engine.NetworkConnect(ctx, name, ref, settings)
}

func (e *cutEngine) ContainerInspect(ctx context.Context, ref string) (container.InspectResponse, error) {
	if ctx.Err() != nil {
		return container.InspectResponse{}, ctx.Err()
	}
	return e.Engine.ContainerInspect(ctx, ref)
}

func TestSetAlias_ACallerThatEndsMidMoveLeavesTheContainerOnItsNetwork(t *testing.T) {
	for name, failure := range map[string]error{"disconnected": nil, "disconnected, but the answer was lost": errors.New("EOF")} {
		t.Run(name, func(t *testing.T) {
			h, _ := servedBlueGreen(t, time.Now().Add(48*time.Hour))
			h.rt.aliasWork.Wait()
			alias, err := h.rt.serviceAlias("web")
			if err != nil {
				t.Fatal(err)
			}
			id := h.containerOf("dep-2").id
			ctx, cancel := context.WithCancel(context.Background())
			h.rt.engine = &cutEngine{Engine: h.rt.engine, cut: cancel, failure: failure}
			if err := h.rt.setAlias(ctx, testProject, id, alias, false); err != nil {
				t.Errorf("the move was finished, so it is no error: %v", err)
			}
			if !slices.Contains(h.containerOf("dep-2").networks, testNet) {
				t.Fatal("the container was left off its project's network")
			}
		})
	}
}

// A caller that has already ended starts no move.
func TestSetAlias_AnEndedCallerTakesNothingOffTheNetwork(t *testing.T) {
	h, _ := servedBlueGreen(t, time.Now().Add(48*time.Hour))
	h.rt.aliasWork.Wait()
	alias, _ := h.rt.serviceAlias("web")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.rt.setAlias(ctx, testProject, h.containerOf("dep-2").id, alias, false); !errors.Is(err, context.Canceled) {
		t.Errorf("err %v, want canceled", err)
	}
	h.wantAliasOn("after a move that never started", "dep-2")
}
