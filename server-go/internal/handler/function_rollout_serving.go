package handler

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1290: an update replaces the runtime's pod while the old one still answers. A call goes to that pod
// when it has all that must be in force; a deploy waits, since what it puts there goes with the pod. A new
// pod that does not become ready in time is told to staff, so no project stays on an old image unseen.

type runtimeUse int

const (
	// forDeploy puts something into the runtime that must still be there after the rollout.
	forDeploy runtimeUse = iota
	// forCall runs a function, which the next pod loads again from the store when it has to.
	forCall
)

const logRolloutUnread = "WARN: read function runtime rollout in %s: %v"

// defaultRolloutPoll is how often a watched rollout is looked at.
const defaultRolloutPoll = 10 * time.Second

// RolloutAlerter tells staff of a runtime whose new pod does not become ready, and that it did.
type RolloutAlerter interface {
	RuntimeRolloutStuck(ctx context.Context, projectID string)
	RuntimeRolledOut(ctx context.Context, projectID string)
}

// rollouts is what the handler keeps about runtimes being replaced.
type rollouts struct {
	release        k8s.ReleaseStamp
	rolloutAlerter RolloutAlerter
	// stopWatches ends the watches when closed; nil means they live as long as the process.
	stopWatches    <-chan struct{}
	rolloutPoll    time.Duration
	rolloutWatches sync.WaitGroup
	watched        sync.Map
}

// SetRuntimeRelease names the release the runtimes are set by.
func (h *FunctionHandler) SetRuntimeRelease(stamp k8s.ReleaseStamp) { h.release = stamp }

// SetRolloutAlerter wires who is told of a stuck rollout.
func (h *FunctionHandler) SetRolloutAlerter(alerter RolloutAlerter) { h.rolloutAlerter = alerter }

// ensureRuntimeFor brings the runtime to its spec for one use. settled is false when a call may go on while
// the rollout does.
func (h *FunctionHandler) ensureRuntimeFor(ctx context.Context, projectID, namespace string, use runtimeUse) (settled bool, err error) {
	if err := h.applyRuntime(ctx, projectID, namespace); err != nil {
		return false, err
	}
	state, err := h.host().Rollout(ctx, namespace)
	if err == nil && state == k8s.DenoRuntimeReady {
		return true, nil
	}
	h.watchRollout(projectID, namespace)
	if use == forCall {
		servable, err := h.host().Servable(ctx, namespace, h.denoRuntimeSpecFor(projectID))
		if err != nil {
			log.Printf("WARN: read the function runtime's pods in %s: %v", namespace, err)
		}
		if servable && err == nil {
			return false, nil
		}
	}
	return true, h.waitForRollout(ctx, namespace, h.runtimeWait.coldStart)
}

// watchRollout follows the project's rollout until it ends, one watch at a time.
func (h *FunctionHandler) watchRollout(projectID, namespace string) {
	if h.rolloutAlerter == nil {
		return
	}
	if _, watching := h.watched.LoadOrStore(projectID, true); watching {
		return
	}
	h.rolloutWatches.Add(1)
	go func() {
		defer h.rolloutWatches.Done()
		defer h.watched.Delete(projectID)
		h.followRollout(context.Background(), projectID, namespace)
	}()
}

func (h *FunctionHandler) followRollout(ctx context.Context, projectID, namespace string) {
	poll := h.rolloutPoll
	if poll <= 0 {
		poll = defaultRolloutPoll
	}
	deadline, told := time.Now().Add(h.runtimeWait.coldStart), false
	for {
		state, err := h.host().Rollout(ctx, namespace)
		switch {
		case err != nil:
			log.Printf(logRolloutUnread, namespace, err)
		case state != k8s.DenoRuntimeRollingOut:
			h.rolloutAlerter.RuntimeRolledOut(ctx, projectID)
			return
		}
		if !told && !time.Now().Before(deadline) {
			log.Printf("ERROR: the function runtime of %s did not finish rolling out", safeLog(projectID))
			h.rolloutAlerter.RuntimeRolloutStuck(ctx, projectID)
			told = true
		}
		select {
		case <-h.stopWatches:
			return
		case <-time.After(poll):
		}
	}
}
