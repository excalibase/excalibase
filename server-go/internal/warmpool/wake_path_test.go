package warmpool

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// heldResume blocks the resume of the nightly backup until release is closed.
type heldResume struct {
	*fakeSteps
	mu       sync.Mutex
	asked    chan struct{}
	release  chan struct{}
	failures int
	calls    int
}

func (h *heldResume) SetBackupsSuspended(ctx context.Context, namespace, projectID string, suspended bool) error {
	if suspended {
		return h.fakeSteps.SetBackupsSuspended(ctx, namespace, projectID, suspended)
	}
	h.mu.Lock()
	h.calls++
	fail := h.calls <= h.failures
	h.mu.Unlock()
	if fail {
		return errors.New("api server busy")
	}
	if h.asked != nil {
		close(h.asked)
		<-h.release
	}
	return h.fakeSteps.SetBackupsSuspended(ctx, namespace, projectID, suspended)
}

// The nightly backup is handed back after the client is answered, and still
// under the disk's lease, so no sleep can come in between.
func TestWakeAnswersBeforeTheBackupResumesAndKeepsTheLease(t *testing.T) {
	w := newPoolWorld(t, warmSteps())
	steps := &heldResume{fakeSteps: w.steps, asked: make(chan struct{}), release: make(chan struct{})}
	w.pool.cfg.Steps = steps
	answered := make(chan error, 1)
	go func() { answered <- w.pool.Wake(context.Background(), testDatabase()) }()
	select {
	case err := <-answered:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the wake waited for the backup schedule")
	}
	<-steps.asked
	if w.leases.released != 0 {
		t.Fatal("the lease was given back before the backup was resumed")
	}
	close(steps.release)
	w.pool.WaitWatchers()
	if w.steps.suspended || w.leases.released != 1 {
		t.Fatalf("suspended %v, released %d", w.steps.suspended, w.leases.released)
	}
}

func TestAResumeOfTheBackupThatFailsIsTriedAgain(t *testing.T) {
	w := newPoolWorld(t, warmSteps())
	steps := &heldResume{fakeSteps: w.steps, failures: 2}
	w.steps.suspended = true
	w.pool.cfg.Steps = steps
	if err := w.pool.Wake(context.Background(), testDatabase()); err != nil {
		t.Fatal(err)
	}
	w.pool.WaitWatchers()
	if w.steps.suspended || steps.calls != 3 {
		t.Fatalf("suspended %v after %d tries", w.steps.suspended, steps.calls)
	}
}

// A resume has no client to answer early: it hands the backup back before it returns.
func TestWakeOnResumeResumesTheBackupBeforeItReturns(t *testing.T) {
	w := newPoolWorld(t, warmSteps())
	w.steps.suspended = true
	if err := w.pool.WakeOnResume(context.Background(), testDatabase()); err != nil {
		t.Fatal(err)
	}
	if w.steps.suspended || w.leases.released != 1 {
		t.Fatalf("suspended %v, released %d", w.steps.suspended, w.leases.released)
	}
}

// changingSteps tells the pool when the pod changes.
type changingSteps struct {
	*fakeSteps
	changes chan struct{}
	stopped bool
}

func (c *changingSteps) PodChanges(context.Context, string, string) (<-chan struct{}, func()) {
	return c.changes, func() { c.stopped = true }
}

// A wait looks again as soon as the pod changes, not at the next poll.
func TestAWaitLooksAgainWhenThePodChanges(t *testing.T) {
	w := newPoolWorld(t, awakeSteps())
	steps := &changingSteps{fakeSteps: w.steps, changes: make(chan struct{}, 1)}
	w.pool.cfg.Steps, w.pool.cfg.Timeouts.Poll = steps, time.Hour
	looks := 0
	done := make(chan error, 1)
	go func() {
		done <- w.pool.wait(context.Background(), Lease{Disk: testDatabase().Disk(), Holder: "h", Token: 1}, "a change", time.Hour, func(context.Context) (bool, error) {
			looks++
			if looks == 1 {
				steps.changes <- struct{}{}
			}
			return looks == 2, nil
		})
	}()
	select {
	case err := <-done:
		if err != nil || !steps.stopped {
			t.Fatalf("err %v, watch stopped %v", err, steps.stopped)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the change was not seen until the next poll")
	}
}

// A watch that ends leaves the poll.
func TestAWaitPollsOnAfterTheWatchEnds(t *testing.T) {
	w := newPoolWorld(t, awakeSteps())
	steps := &changingSteps{fakeSteps: w.steps, changes: make(chan struct{})}
	close(steps.changes)
	w.pool.cfg.Steps, w.pool.cfg.Timeouts.Poll = steps, 20*time.Millisecond
	looks := 0
	started := time.Now()
	err := w.pool.wait(context.Background(), Lease{Disk: testDatabase().Disk(), Holder: "h", Token: 1}, "a poll", time.Hour, func(context.Context) (bool, error) {
		looks++
		return looks == 3, nil
	})
	if err != nil || time.Since(started) < 15*time.Millisecond {
		t.Fatalf("err %v after %v: a closed watch must not spin", err, time.Since(started))
	}
}

// The kubelet's status says nothing about a size it has not read yet.
func TestAPodTheKubeletHasNotReadIsNotSettled(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Generation: 3}, Status: corev1.PodStatus{ObservedGeneration: 2}}
	if podStateOf(pod).Settled {
		t.Fatal("settled before the kubelet saw the newest spec")
	}
	pod.Status.ObservedGeneration = 3
	if !podStateOf(pod).Settled {
		t.Fatal("the kubelet saw the spec and reports no resize")
	}
}
