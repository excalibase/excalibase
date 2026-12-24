package handler

import (
	"context"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
)

// runtimeClientFor returns (creating if needed) a RuntimeClient for the given
// project. In per-project mode it points at the in-namespace deno-runtime
// service; in shared mode it returns the single client supplied at construction.
func (h *FunctionHandler) runtimeClientFor(ctx context.Context, projectID string) (*edgefn.RuntimeClient, error) {
	return h.runtimeClient(ctx, projectID, forDeploy)
}

func (h *FunctionHandler) runtimeClient(ctx context.Context, projectID string, use runtimeUse) (*edgefn.RuntimeClient, error) {
	if err := h.requireSandbox(ctx); err != nil {
		return nil, err
	}
	// Serving, not only starting: a client cached before the suspension, and
	// the shared runtime of a single host, would otherwise keep running a
	// suspended owner's functions (EXC-845).
	running, err := h.orgGuard.CheckRunning(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if client, err := h.clientAtHand(ctx, projectID, running); client != nil || err != nil {
		return client, err
	}

	// Per-project path — need namespace and to ensure the runtime exists.
	if h.host() == nil {
		return nil, fmt.Errorf("no runtime client available")
	}
	// Serving an org in good standing starts its runtime when there is none
	// (after a restart). The creator rule of EXC-843 is for deploys, which
	// check it themselves: a suspended member who merely created the project
	// must not take its functions and cron down.
	inst, err := h.instanceFor(projectID)
	if err != nil {
		return nil, err
	}
	namespace := inst.Namespace
	if namespace == "" {
		return nil, fmt.Errorf("no namespace for project %s", projectID)
	}
	// The runtime is a service of its own against the plan's budget (EXC-901):
	// admitted the first time a project needs one, before the pod is created.
	if h.runtimeBudget != nil {
		if err := h.runtimeBudget.EnsureFunctionsRuntime(ctx, projectID); err != nil {
			return nil, err
		}
	}
	// EnsureDenoRuntime may have just created the runtime or rolled its pod
	// (EXC-569). Until the rollout finishes, the pod answering can be the old
	// one, and whatever is deployed to it goes with it.
	settled, err := h.ensureRuntimeFor(ctx, projectID, namespace, use)
	if err != nil {
		return nil, err
	}
	// Not kept while the old pod serves: a deploy must still wait for the new one.
	if !settled {
		return h.newProjectClient(projectID, namespace), nil
	}

	h.clientMu.Lock()
	client := h.newProjectClient(projectID, namespace)
	h.clients[projectID] = client
	h.clientMu.Unlock()
	return client, nil
}

// clientAtHand is the client a call can use without bringing a runtime up: the cached one, or the shared
// runtime of a single host. Nil when the project's runtime has to be ensured.
func (h *FunctionHandler) clientAtHand(ctx context.Context, projectID string, running bool) (*edgefn.RuntimeClient, error) {
	h.clientMu.Lock()
	if !running {
		// Torn down by another pod (EXC-916): the cold path below reads the row and refuses.
		delete(h.clients, projectID)
	}
	cached, isCached := h.clients[projectID]
	shared, hasShared := h.clients[sharedClientKey]
	h.clientMu.Unlock()
	if isCached && !h.runtimeRemoved(ctx, projectID, cached) {
		return cached, nil
	}
	if hasShared && h.host() == nil {
		// Shared-runtime (docker) mode. Nothing here had looked at the
		// project, so a project the platform must not serve kept running its
		// functions. The cost is one indexed read by primary key per call,
		// and it lands where invoke volume is lowest: this branch is only
		// taken in single-tenant docker deployments, while the per-project
		// k8s branch below already reads the row.
		if _, err := h.instanceFor(projectID); err != nil {
			return nil, err
		}
		return shared, nil
	}
	return nil, nil
}
