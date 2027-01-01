package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/go-chi/chi/v5"
)

// EXC-569: a secret or allowlist change can replace the project's runtime
// pod. Calls in that window wait for the new pod instead of failing, and a
// caller is told the runtime is restarting, never where it lives.

// runtimeWait bounds how long a call waits on the project's runtime.
type runtimeWait struct {
	// coldStart covers creating the runtime: image pull and first start.
	coldStart time.Duration
	// rollout covers replacing the pod of a runtime that already serves.
	rollout time.Duration
	poll    time.Duration
	// retry is how long one runtime call waits for a refused connection.
	retry time.Duration
}

func defaultRuntimeWait() runtimeWait {
	return runtimeWait{
		coldStart: 120 * time.Second,
		rollout:   edgefn.DefaultRuntimeRetryBudget,
		poll:      time.Second,
		retry:     edgefn.DefaultRuntimeRetryBudget,
	}
}

const (
	msgRuntimeRestarting   = "the function runtime is restarting; try again in a few seconds"
	msgRuntimeUnavailable  = "the function runtime is unavailable"
	msgRuntimeDidNotAnswer = "the function runtime did not answer"
	runtimeRetryAfter      = "5"
	busyRetryAfter         = "1"
	msgRuntimeBusy         = "the function runtime is busy and did not run this call; try again in a moment"
	circleOfCalls          = edgefn.CircleOfCalls + ": check that no call leads back to its caller"
	msgNoFreeWorker        = "the function runtime had no free worker and did not run this call. " + circleOfCalls +
		"; if none does, try again in a moment"
	runtimeStatusRestart     = "restarting"
	runtimeStatusStarting    = "starting"
	runtimeStatusUnavailable = "unavailable"
	runtimeHealthyKey        = "healthy"
)

// errRuntimeNotRolledOut: the runtime did not finish rolling out in time.
var errRuntimeNotRolledOut = errors.New("function runtime did not finish rolling out")

// waitForRollout polls until the runtime runs its current spec on an
// available pod, or the budget runs out.
func (h *FunctionHandler) waitForRollout(ctx context.Context, namespace string, budget time.Duration) error {
	host := h.host()
	if host == nil {
		return nil
	}
	deadline := time.Now().Add(budget)
	for {
		state, err := host.Rollout(ctx, namespace)
		if err == nil && state == k8s.DenoRuntimeReady {
			return nil
		}
		if err != nil {
			log.Printf(logRolloutUnread, namespace, err)
		}
		if time.Now().Add(h.runtimeWait.poll).After(deadline) {
			return fmt.Errorf("%w: %s still %v after %s", errRuntimeNotRolledOut, namespace, state, budget)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(h.runtimeWait.poll):
		}
	}
}

// runtimeRollout is where the project's runtime stands. Only a per-project
// runtime has a rollout; ok is false for any other, or when it cannot be read.
func (h *FunctionHandler) runtimeRollout(ctx context.Context, projectID string) (state k8s.DenoRolloutState, ok bool) {
	host := h.host()
	if host == nil {
		return 0, false
	}
	namespace := h.namespaceFor(projectID)
	if namespace == "" {
		return 0, false
	}
	state, err := host.Rollout(ctx, namespace)
	if err != nil {
		log.Printf(logRolloutUnread, namespace, err)
		return 0, false
	}
	return state, true
}

// runtimeRestarting reports whether the runtime is replacing its pod right now.
func (h *FunctionHandler) runtimeRestarting(ctx context.Context, projectID string) bool {
	state, ok := h.runtimeRollout(ctx, projectID)
	return ok && state == k8s.DenoRuntimeRollingOut
}

// projectBeingSetUp reports a project whose provisioning has not finished. A
// row that cannot be read is not reported as one.
func (h *FunctionHandler) projectBeingSetUp(projectID string) bool {
	if h.instanceStore == nil {
		return false
	}
	inst, err := h.instanceStore.FindByProjectID(projectID)
	return err == nil && inst != nil && inst.Status == domain.StatusProvisioning
}

// newProjectClient builds a client for the project's in-namespace runtime
// service, authenticated with the project-derived secret (SEC-C5).
func (h *FunctionHandler) newProjectClient(projectID, namespace string) *edgefn.RuntimeClient {
	client := edgefn.NewRuntimeClient(h.runtimeURL(namespace), edgefn.DeriveRuntimeSecret(h.runtimeSecret, projectID))
	client.SetRetryBudget(h.runtimeWait.retry)
	client.SetGoneCheck(func(ctx context.Context) bool {
		state, known := h.runtimeRollout(ctx, projectID)
		return known && state == k8s.DenoRuntimeAbsent
	})
	return client
}

// runtimeRemoved reports a cached client whose runtime no longer exists, so that it
// is made again (EXC-1208). The cluster is asked only after a call got no answer. A
// runtime that exists, or that cannot be read, keeps its client.
func (h *FunctionHandler) runtimeRemoved(ctx context.Context, projectID string, client *edgefn.RuntimeClient) bool {
	if !client.Unanswered() {
		return false
	}
	state, known := h.runtimeRollout(ctx, projectID)
	return known && state == k8s.DenoRuntimeAbsent
}

// statusReadStarts reports whether a status read that follows creates the project's runtime: there is none, and
// this replica holds no client that would be used as it is, or one whose calls get no answer.
func (h *FunctionHandler) statusReadStarts(projectID string, state k8s.DenoRolloutState, known bool) bool {
	h.clientMu.Lock()
	defer h.clientMu.Unlock()
	client, cached := h.clients[projectID]
	return known && state == k8s.DenoRuntimeAbsent && (!cached || client.Unanswered())
}

func (h *FunctionHandler) noteRuntimeStart(projectID string) {
	h.clientMu.Lock()
	defer h.clientMu.Unlock()
	if h.runtimeStarts == nil {
		h.runtimeStarts = map[string]time.Time{}
	}
	h.runtimeStarts[projectID] = time.Now()
}

func (h *FunctionHandler) endRuntimeStart(projectID string) {
	h.clientMu.Lock()
	defer h.clientMu.Unlock()
	delete(h.runtimeStarts, projectID)
}

// runtimeStarting reports a runtime that exists, was started less than a cold start ago and has not answered yet.
func (h *FunctionHandler) runtimeStarting(projectID string, state k8s.DenoRolloutState, known bool) bool {
	h.clientMu.Lock()
	defer h.clientMu.Unlock()
	started, ok := h.runtimeStarts[projectID]
	return ok && known && state != k8s.DenoRuntimeAbsent && time.Since(started) < h.runtimeWait.coldStart
}

// RuntimeStatus reports whether the project's runtime is reachable, and
// "restarting" while its pod is being replaced (EXC-569).
func (h *FunctionHandler) RuntimeStatus(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, projectParam)
	// A project still being set up has no runtime to judge yet (EXC-1035).
	if h.projectBeingSetUp(projectID) {
		writeRuntimeStatus(w, runtimeStatusStarting, false)
		return
	}
	state, known := h.runtimeRollout(r.Context(), projectID)
	starting := h.runtimeStarting(projectID, state, known)
	if known && state == k8s.DenoRuntimeRollingOut {
		status := runtimeStatusRestart
		if starting {
			status = runtimeStatusStarting
		}
		writeRuntimeStatus(w, status, false)
		return
	}
	status, healthy := h.probeRuntime(r.Context(), projectID, state, known, starting)
	writeRuntimeStatus(w, status, healthy)
}

// probeRuntime asks the runtime for its health, starting it when there is none.
func (h *FunctionHandler) probeRuntime(ctx context.Context, projectID string, state k8s.DenoRolloutState, known, starting bool) (string, bool) {
	creates := h.statusReadStarts(projectID, state, known)
	client, err := h.runtimeClientFor(ctx, projectID)
	// Created, also when it did not roll out in time.
	if creates && (err == nil || errors.Is(err, errRuntimeNotRolledOut)) {
		h.noteRuntimeStart(projectID)
		starting = true
	}
	if err != nil {
		// The next read finds it still rolling out, so this one says the same.
		if errors.Is(err, errRuntimeNotRolledOut) {
			return runtimeStatusRestart, false
		}
		return runtimeStatusUnavailable, false
	}
	healthy, err := client.Health(ctx)
	if err == nil && healthy {
		h.endRuntimeStart(projectID)
		return "healthy", true
	}
	if starting {
		return runtimeStatusStarting, false
	}
	return runtimeStatusUnavailable, false
}

func writeRuntimeStatus(w http.ResponseWriter, status string, healthy bool) {
	writeJSON(w, map[string]interface{}{statusKey: status, runtimeHealthyKey: healthy})
}

// writeRuntimeFailure answers a call the runtime could not take for a
// reason of the runtime's own: restarting (503, retry), or the connection
// failing. It reports false for anything else, which the caller answers.
// The detail, with the runtime's address, goes to the log only.
func writeRuntimeFailure(w http.ResponseWriter, action string, err error) bool {
	var remake *remakeError
	if errors.As(err, &remake) {
		writeRuntimeUnavailable(w, action, remake.err)
		return true
	}
	switch {
	case errors.Is(err, ErrSandboxUnavailable):
		httpError(w, msgSandboxUnavailable, http.StatusServiceUnavailable)
	case errors.Is(err, ErrProjectDeleting):
		httpError(w, "project is being deleted", http.StatusConflict)
	case errors.Is(err, ErrProjectRestoring):
		httpError(w, "project is being restored", http.StatusConflict)
	case isStartRefusal(err):
		writeStartRefusal(w, err)
	case errors.Is(err, edgefn.ErrRuntimeBusy):
		log.Printf("WARN: %s: %v", action, err)
		w.Header().Set(headerRetryAfter, busyRetryAfter)
		message := msgRuntimeBusy
		if errors.Is(err, edgefn.ErrNoFreeWorker) {
			message = msgNoFreeWorker
		}
		httpError(w, message, http.StatusServiceUnavailable)
	case errors.Is(err, edgefn.ErrRuntimeUnreachable), errors.Is(err, errRuntimeNotRolledOut):
		log.Printf("ERROR: %s: %v", action, err)
		w.Header().Set("Retry-After", runtimeRetryAfter)
		httpError(w, msgRuntimeRestarting, http.StatusServiceUnavailable)
	case errors.Is(err, edgefn.ErrRuntimeTransport):
		log.Printf("ERROR: %s: %v", action, err)
		httpError(w, msgRuntimeDidNotAnswer, http.StatusBadGateway)
	default:
		return false
	}
	return true
}

// writeRuntimeUnavailable answers a runtime that could not be resolved.
func writeRuntimeUnavailable(w http.ResponseWriter, action string, err error) {
	if writePlanBudgetRefusal(w, err) {
		return
	}
	if writeRuntimeFailure(w, action, err) {
		return
	}
	log.Printf("ERROR: %s: %v", action, err)
	w.Header().Set(headerRetryAfter, lookupRetryAfter)
	httpError(w, msgRuntimeUnavailable, http.StatusServiceUnavailable)
}

const (
	msgSecretsUnavailable = "function secrets are temporarily unavailable; try again"
	msgRedeployFailed     = "your change was saved, but the functions could not be redeployed to pick it up; try again"
)

// writeSecretsUnavailable answers a vault failure with a 503 that names no
// vault address; the cause goes to the log. Nothing the caller sent is logged.
func writeSecretsUnavailable(w http.ResponseWriter, err error) {
	log.Printf("ERROR: function secrets unavailable: %v", err)
	httpError(w, msgSecretsUnavailable, http.StatusServiceUnavailable)
}

// writeSecretsBusy answers a change to a project's secrets or shared variables that another change kept waiting.
// Nothing was written, and the same request goes through once the other one ends.
func writeSecretsBusy(w http.ResponseWriter, message string) {
	w.Header().Set(headerRetryAfter, lookupRetryAfter)
	httpError(w, message, http.StatusServiceUnavailable)
}

// writeSecretWriteFailure separates a vault failure and a busy project (503)
// from a secret the store refused (400, its message is meant for the customer).
func writeSecretWriteFailure(w http.ResponseWriter, err error) {
	if errors.Is(err, edgefn.ErrSecretsBusy) {
		writeSecretsBusy(w, edgefn.ErrSecretsBusy.Error())
		return
	}
	if errors.Is(err, edgefn.ErrSecretsUnavailable) {
		writeSecretsUnavailable(w, err)
		return
	}
	httpError(w, safeError(err), http.StatusBadRequest)
}

// writeRedeployFailure tells the caller the change is stored but the running
// functions did not take it, instead of answering as if they had.
func writeRedeployFailure(w http.ResponseWriter, projectID string, err error) {
	log.Printf("ERROR: redeploy functions of %s: %v", projectID, err)
	httpError(w, msgRedeployFailed, http.StatusBadGateway)
}

// remakeError is a runtime that was gone and could not be made again. It is answered as any other failure to get one.
type remakeError struct{ err error }

func (e *remakeError) Error() string { return "make the function runtime again: " + e.err.Error() }

func (e *remakeError) Unwrap() error { return e.err }

// invokeRuntime sends one call. When no connection could be made and the runtime is gone, it is made again and the call
// sent once more (EXC-1208), if beforeResend (nil: always) still allows it. A call that may have reached the runtime is
// never sent twice. It returns the client to go on with.
func (h *FunctionHandler) invokeRuntime(ctx context.Context, projectID string, client *edgefn.RuntimeClient, runtimeID string,
	req edgefn.InvokeRequest, beforeResend func() error) (*edgefn.InvokeResponse, *edgefn.RuntimeClient, error) {
	resp, err := client.Invoke(ctx, runtimeID, req)
	if !edgefn.NotReached(err) || !h.runtimeRemoved(ctx, projectID, client) {
		return resp, client, err
	}
	log.Printf("the function runtime of %s is gone; making it again", safeLog(projectID))
	fresh, err := h.runtimeClientFor(ctx, projectID)
	if err != nil {
		return nil, client, &remakeError{err}
	}
	if beforeResend != nil {
		if err := beforeResend(); err != nil {
			return nil, fresh, err
		}
	}
	resp, err = fresh.Invoke(ctx, runtimeID, req)
	return resp, fresh, err
}

// invokeDeployed invokes fn and, when the runtime no longer holds it (a
// restarted pod before the periodic replay reaches it), deploys it again
// from the store and invokes once more. A load another invoke just made is used
// instead of loading again; if the runtime lost that one too (it restarted again),
// the second miss loads it for certain.
func (h *FunctionHandler) invokeDeployed(ctx context.Context, client *edgefn.RuntimeClient, fn *edgefn.Function, req edgefn.InvokeRequest) (*edgefn.InvokeResponse, error) {
	key := fn.ProjectID + "/" + fn.ID
	seen := h.loads.current(key)
	resp, client, err := h.invokeRuntime(ctx, fn.ProjectID, client, fn.RuntimeID(), req, nil)
	for attempt := 0; errors.Is(err, edgefn.ErrFunctionNotDeployed) && attempt < 2; attempt++ {
		log.Printf("function %s is not in its runtime; deploying it again", fn.RuntimeID())
		if err := h.redeployFunction(ctx, client, fn, seen); err != nil {
			return nil, fmt.Errorf("redeploy %s: %w", fn.RuntimeID(), err)
		}
		seen = h.loads.current(key)
		resp, err = client.Invoke(ctx, fn.RuntimeID(), req)
	}
	return resp, err
}

// redeployFunction sends the stored function to the runtime as replay does: stored source, the project's secrets and
// its egress, behind any change of the function in flight and read after it (EXC-31). seen is the load count from before
// the invoke that found the function missing: if it moved, someone loaded it meanwhile and this one does not. When the
// lease table cannot be reached the load goes ahead under this replica's own queue, as it did before the turn existed.
func (h *FunctionHandler) redeployFunction(ctx context.Context, client *edgefn.RuntimeClient, listed *edgefn.Function, seen uint64) error {
	if err := h.containerGate.CheckProject(ctx, listed.ProjectID); err != nil {
		return err
	}
	turnCtx, release, err := h.turn(ctx, listed.ProjectID, listed.ID)
	if errors.Is(err, ErrTurnUnavailable) {
		log.Printf("WARN: %v: loading %s under this replica's queue alone", err, listed.RuntimeID())
		turnCtx, release, err = h.turnOnThisReplica(ctx, listed.ProjectID, listed.ID)
	}
	if err != nil {
		return err
	}
	defer release()
	ctx = turnCtx
	// Another invoke, a replay or a deploy loaded the function while this one waited: use that one. A secret changed
	// meanwhile is not lost by this, because the change redeploys the functions itself, on its own turn.
	if h.loads.current(listed.ProjectID+"/"+listed.ID) != seen {
		return nil
	}
	fn, err := h.findFunction(listed.ProjectID, listed.ID)
	if err != nil {
		return err
	}
	if fn == nil {
		return edgefn.ErrFunctionNotDeployed
	}
	return h.deployStored(ctx, client, fn)
}
