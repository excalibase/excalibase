package handler

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

type rolloutAlerts struct {
	mu              sync.Mutex
	stuck, resolved []string
}

func (a *rolloutAlerts) RuntimeRolloutStuck(_ context.Context, projectID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stuck = append(a.stuck, projectID)
}

func (a *rolloutAlerts) RuntimeRolledOut(_ context.Context, projectID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.resolved = append(a.resolved, projectID)
}

func (a *rolloutAlerts) seen() (stuck, resolved []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string{}, a.stuck...), append([]string{}, a.resolved...)
}

// servingCluster is a cluster whose ready pod has all that must be in force.
type servingCluster struct{ *k8s.MockClient }

func (servingCluster) DenoRuntimeServable(context.Context, string, k8s.DenoRuntimeSpec) (bool, error) {
	return true, nil
}

// updatedPlatform is a provisioning that has just restarted over a runtime with one function, whose new pod
// does not become ready until finish is closed.
func updatedPlatform(t *testing.T, servable bool) (restartFixture, *rolloutAlerts, chan struct{}) {
	t.Helper()
	f := setupRestartHandler(t)
	f.runtime.start(t)
	if w := doJSON(f.router, http.MethodPost, testRestartBase+"/", restartFnBody("hello")); w.Code != http.StatusCreated {
		t.Fatalf("deploy: %d %s", w.Code, w.Body.String())
	}
	finish := make(chan struct{})
	f.k8s.DenoRolloutFunc = func(string) (k8s.DenoRolloutState, error) {
		select {
		case <-finish:
			return k8s.DenoRuntimeReady, nil
		default:
			return k8s.DenoRuntimeRollingOut, nil
		}
	}
	if servable {
		f.handler.k8sClient = servingCluster{f.k8s}
	}
	f.handler.clients = map[string]*edgefn.RuntimeClient{}
	f.handler.runtimeWait.coldStart = 200 * time.Millisecond
	f.handler.rolloutPoll = 10 * time.Millisecond
	alerts := &rolloutAlerts{}
	f.handler.SetRolloutAlerter(alerts)
	stop := make(chan struct{})
	f.handler.stopWatches = stop
	t.Cleanup(func() { close(stop); f.handler.rolloutWatches.Wait() })
	return f, alerts, finish
}

func invokeHello(f restartFixture) int {
	return doJSON(f.router, http.MethodPost, testRestartBase+"/hello/invoke", map[string]any{}).Code
}

// EXC-1290: after an update a call goes to the pod that is ready, when it has all that must be in force.
func TestACallIsServedByTheReadyPodWhileTheNewOneStarts(t *testing.T) {
	f, _, _ := updatedPlatform(t, true)
	f.handler.runtimeWait.coldStart = 10 * time.Second
	start := time.Now()
	if code := invokeHello(f); code != http.StatusOK {
		t.Fatalf("invoke: %d", code)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("the call waited %s for the rollout", took)
	}
}

func TestACallWaitsWhenTheReadyPodLacksSomething(t *testing.T) {
	f, _, _ := updatedPlatform(t, false)
	if code := invokeHello(f); code != http.StatusServiceUnavailable {
		t.Fatalf("invoke: %d, want 503 once the wait is over", code)
	}
}

// A deploy into the old pod is lost with it, so it waits even after calls were served from that pod.
func TestADeployStillWaitsAfterCallsWereServedByTheOldPod(t *testing.T) {
	f, _, _ := updatedPlatform(t, true)
	if code := invokeHello(f); code != http.StatusOK {
		t.Fatalf("invoke: %d", code)
	}
	w := doJSON(f.router, http.MethodPost, testRestartBase+"/", restartFnBody("second"))
	if w.Code != http.StatusServiceUnavailable || f.runtime.has(testRestartProject+"__second") {
		t.Fatalf("deploy during a rollout: %d %s", w.Code, w.Body.String())
	}
}

// A new pod that never becomes ready is told to staff once, by project, and calls keep being served.
func TestAStuckRolloutAlertsStaffAndCallsGoOn(t *testing.T) {
	f, alerts, finish := updatedPlatform(t, true)
	for range 3 {
		if code := invokeHello(f); code != http.StatusOK {
			t.Fatalf("invoke: %d", code)
		}
	}
	eventually(t, func() bool { stuck, _ := alerts.seen(); return len(stuck) > 0 })
	if code := invokeHello(f); code != http.StatusOK {
		t.Fatalf("invoke after the alert: %d", code)
	}
	if stuck, resolved := alerts.seen(); len(stuck) != 1 || stuck[0] != testRestartProject || len(resolved) != 0 {
		t.Fatalf("stuck %v resolved %v", stuck, resolved)
	}
	close(finish)
	eventually(t, func() bool { _, resolved := alerts.seen(); return len(resolved) == 1 })
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("not seen within 5s")
		}
	}
}
