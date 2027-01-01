package handler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/scheduler"
)

// EXC-1208: a runtime removed while this server still holds a client to it is
// made again by the calls, not only after the server restarts.

// goneRuntime is a deployed function whose runtime has then been removed. A
// runtime the server makes again starts answering once its rollout is read.
func goneRuntime(t *testing.T) restartFixture {
	t.Helper()
	f := setupRestartHandler(t)
	// The real budget: a removed runtime must not be waited for.
	f.handler.runtimeWait.retry = edgefn.DefaultRuntimeRetryBudget
	f.runtime.start(t)
	if w := doJSON(f.router, http.MethodPost, testRestartBase+"/", restartFnBody("hello")); w.Code != http.StatusCreated {
		t.Fatalf("deploy: %d %s", w.Code, w.Body.String())
	}
	f.runtime.stop()
	f.runtime.restart()
	delete(f.k8s.DenoRuntimes, testRestartNS)
	f.k8s.DenoRolloutFunc = func(namespace string) (k8s.DenoRolloutState, error) {
		if !f.k8s.DenoRuntimes[namespace] {
			return k8s.DenoRuntimeAbsent, nil
		}
		f.runtime.mu.Lock()
		down := f.runtime.srv == nil
		f.runtime.mu.Unlock()
		if down {
			f.runtime.start(t)
		}
		return k8s.DenoRuntimeReady, nil
	}
	return f
}

func ensures(f restartFixture) int {
	return len(slices.DeleteFunc(slices.Clone(f.k8s.Calls), func(call string) bool {
		return !strings.HasPrefix(call, "EnsureDenoRuntime:")
	}))
}

func TestInvoke_ARemovedRuntimeIsMadeAgainByTheSameCall(t *testing.T) {
	f := goneRuntime(t)

	start := time.Now()
	if w := doJSON(f.router, http.MethodPost, testRestartBase+"/hello/invoke", map[string]any{}); w.Code != http.StatusOK {
		t.Fatalf("call to a removed runtime: %d %s", w.Code, w.Body.String())
	}
	if waited := time.Since(start); waited > 5*time.Second {
		t.Fatalf("the call waited %s for a runtime that was gone", waited)
	}
}

func TestScheduledCall_ARemovedRuntimeIsMadeAgainByTheSameCall(t *testing.T) {
	f := goneRuntime(t)

	if err := f.handler.SchedulerInvoker().Invoke(t.Context(), testRestartProject, "hello", "default", nil); err != nil {
		t.Fatalf("scheduled call to a removed runtime: %v", err)
	}
}

// A call that reached the runtime may have done its work: it is never sent again,
// whatever the cluster says about the runtime by then.
func TestInvoke_ACallThatReachedTheRuntimeIsNotSentTwice(t *testing.T) {
	f := setupRestartHandler(t)
	var received atomic.Int32
	runtime := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, testInvokePath) {
			f.runtime.serve(w, r)
			return
		}
		received.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}))
	t.Cleanup(runtime.Close)
	f.handler.SetRuntimeURLFn(func(string) string { return runtime.URL })
	if w := doJSON(f.router, http.MethodPost, testRestartBase+"/", restartFnBody("hello")); w.Code != http.StatusCreated {
		t.Fatalf("deploy: %d %s", w.Code, w.Body.String())
	}
	f.k8s.DenoRolloutFunc = func(string) (k8s.DenoRolloutState, error) { return k8s.DenoRuntimeAbsent, nil }

	w := doJSON(f.router, http.MethodPost, testRestartBase+"/hello/invoke", map[string]any{})
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("a call cut off mid-way: %d %s", w.Code, w.Body.String())
	}
	if err := f.handler.SchedulerInvoker().Invoke(t.Context(), testRestartProject, "hello", "default", nil); err == nil {
		t.Fatal("a scheduled call cut off mid-way reported success")
	}
	if got := received.Load(); got != 2 {
		t.Fatalf("the runtime received %d calls for 2 made", got)
	}
}

func TestRuntimeStatus_ARemovedRuntimeIsMadeAgain(t *testing.T) {
	f := goneRuntime(t)

	if got := runtimeStatusOf(t, f); got["status"] != "unavailable" {
		t.Fatalf("first read: %v", got)
	}
	if got := runtimeStatusOf(t, f); got["healthy"] != true {
		t.Fatalf("next read: %v, want the new runtime", got)
	}
}

// A runtime that is there and does not answer is left to the cluster.
func TestInvoke_ARuntimeThatOnlyFailsIsNotMadeAgain(t *testing.T) {
	f := goneRuntime(t)
	f.handler.clients[testRestartProject].SetRetryBudget(50 * time.Millisecond)
	f.k8s.DenoRolloutFunc = func(string) (k8s.DenoRolloutState, error) { return k8s.DenoRuntimeRollingOut, nil }
	before := ensures(f)

	for range 2 {
		if w := doJSON(f.router, http.MethodPost, testRestartBase+"/hello/invoke", map[string]any{}); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("invoke: %d %s", w.Code, w.Body.String())
		}
	}
	if after := ensures(f); after != before {
		t.Fatalf("the runtime was ensured %d more times", after-before)
	}
}

// A task whose runtime took long to make again is left to its retry: sent now it
// could still be running when the task is given to another worker.
func TestScheduledCall_NotSentWhenTooLittleTimeIsLeft(t *testing.T) {
	f := goneRuntime(t)
	rollout := f.k8s.DenoRolloutFunc
	f.k8s.DenoRolloutFunc = func(namespace string) (k8s.DenoRolloutState, error) {
		if f.k8s.DenoRuntimes[namespace] {
			time.Sleep(300 * time.Millisecond) // the new runtime is slow to roll out
		}
		return rollout(namespace)
	}
	invoker := f.handler.SchedulerInvoker()
	invoker.sendWithin = 200 * time.Millisecond

	err := invoker.Invoke(t.Context(), testRestartProject, "hello", "default", nil)
	if !errors.Is(err, errNoTimeToRun) {
		t.Fatalf("got %v, want the call left unsent", err)
	}
}

// The project is taken away while its removed runtime is made again.
func projectDeletedDuringRemake(f restartFixture) {
	rollout := f.k8s.DenoRolloutFunc
	f.k8s.DenoRolloutFunc = func(namespace string) (k8s.DenoRolloutState, error) {
		state, err := rollout(namespace)
		f.handler.instanceStore.(*inMemoryInstanceStore).insts[testRestartProject].Status = string(domain.StatusDeleting)
		return state, err
	}
}

func TestScheduledCall_AProjectDeletedDuringTheRemakeIsNotRetried(t *testing.T) {
	f := goneRuntime(t)
	projectDeletedDuringRemake(f)

	err := f.handler.SchedulerInvoker().Invoke(t.Context(), testRestartProject, "hello", "default", nil)
	if !errors.Is(err, scheduler.ErrNotServable) {
		t.Fatalf("got %v, want not servable", err)
	}
}

func TestInvoke_ARemakeThatIsRefusedIsAnsweredAsElsewhere(t *testing.T) {
	f := goneRuntime(t)
	projectDeletedDuringRemake(f)

	w := doJSON(f.router, http.MethodPost, testRestartBase+"/hello/invoke", map[string]any{})
	if w.Code != http.StatusConflict {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}

func TestInvoke_ARemakeThatFailsIsUnavailableNotAnInternalError(t *testing.T) {
	f := goneRuntime(t)
	f.k8s.EnsureDenoError = errors.New("no room for the pod")

	w := doJSON(f.router, http.MethodPost, testRestartBase+"/hello/invoke", map[string]any{})
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), msgRuntimeUnavailable) {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}

// The new runtime is empty, so the function is deployed again first: that wait counts too.
func TestScheduledCall_NotSentWhenDeployingAgainTookTooLong(t *testing.T) {
	f := goneRuntime(t)
	var calls atomic.Int32
	f.runtime.onDeploy = func() { time.Sleep(300 * time.Millisecond) }
	rollout := f.k8s.DenoRolloutFunc
	f.k8s.DenoRolloutFunc = func(namespace string) (k8s.DenoRolloutState, error) {
		calls.Add(1)
		return rollout(namespace)
	}
	invoker := f.handler.SchedulerInvoker()
	invoker.sendWithin = 200 * time.Millisecond

	err := invoker.Invoke(t.Context(), testRestartProject, "hello", "default", nil)
	if !errors.Is(err, errNoTimeToRun) || calls.Load() == 0 {
		t.Fatalf("got %v after %d rollout reads, want the call left unsent", err, calls.Load())
	}
	if !f.runtime.has(testRestartProject + "__hello") {
		t.Fatal("the test never reached the deploy it is about")
	}
}
