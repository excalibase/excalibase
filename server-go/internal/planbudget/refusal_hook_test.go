package planbudget

import (
	"context"
	"sync"
	"testing"
)

type refused struct {
	orgs       []string
	dimensions []string
}

func (r *refused) hook(_ context.Context, orgID string, refusal *Refusal) {
	r.orgs = append(r.orgs, orgID)
	r.dimensions = append(r.dimensions, refusal.Dimension)
}

func TestARefusedStepTellsTheRefusalHookWhichOrgWasStopped(t *testing.T) {
	db, _ := openScript(t, okLock, tierIs("FREE"), databases(runningDatabase("p1")), apps())
	gate := gateOn()
	seen := &refused{}
	gate.SetRefusalHook(seen.hook)
	if err := gate.Admit(context.Background(), db, "org-1", grows(Size{CPUMilli: 501})); err == nil {
		t.Fatal("501m over what is left must be refused")
	}
	if len(seen.orgs) != 1 || seen.orgs[0] != "org-1" || seen.dimensions[0] != "CPU" {
		t.Fatalf("the hook hears of the refusal once, with its org and dimension: %v %v", seen.orgs, seen.dimensions)
	}
}

func TestAnAdmittedStepNeverCallsTheRefusalHook(t *testing.T) {
	db, _ := openScript(t, okLock, tierIs("FREE"), databases(runningDatabase("p1")), apps())
	gate := gateOn()
	seen := &refused{}
	gate.SetRefusalHook(seen.hook)
	if err := gate.Admit(context.Background(), db, "org-1", grows(Size{CPUMilli: 500})); err != nil {
		t.Fatal(err)
	}
	if len(seen.orgs) != 0 {
		t.Fatalf("a step that fits is not a refusal: %v", seen.orgs)
	}
}

// The hook is wired while the first steps may already be asking the gate; run with -race.
func TestWiringTheRefusalHookWhileStepsAreBeingRefusedIsRaceFree(t *testing.T) {
	gate := gateOn()
	refusal := &Refusal{Dimension: "CPU"}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		gate.SetRefusalHook(func(context.Context, string, *Refusal) {})
	}()
	go func() {
		defer wg.Done()
		for range 1000 {
			_ = gate.report(context.Background(), "org-1", refusal)
		}
	}()
	wg.Wait()
}
