package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
)

// NewReplayer wires an edgefn.Replayer to this handler: projects come from the
// function store, deploy sets are rebuilt from stored source (bundle + secrets
// + schema preamble), and runtimes are resolved without provisioning (EXC-337).
// Errors when the store cannot enumerate projects.
func (h *FunctionHandler) NewReplayer(cfg edgefn.ReplayConfig) (*edgefn.Replayer, error) {
	lister, ok := h.store.(edgefn.ProjectLister)
	if !ok {
		return nil, fmt.Errorf("function store %T cannot list projects", h.store)
	}
	cfg.Projects = lister.ProjectIDs
	cfg.Runtime = h.ReplayRuntimeFor
	cfg.Deploys = h.ReplayDeploys
	return edgefn.NewReplayer(cfg), nil
}

// ReplayDeploys rebuilds the deploy request for every function of the project
// from the store — exactly what Create sent the first time.
func (h *FunctionHandler) ReplayDeploys(ctx context.Context, projectID string) ([]edgefn.DeployRequest, error) {
	// A suspended owner's functions are not put back into a runtime that lost them (EXC-845).
	if err := h.orgGuard.CheckServingFresh(ctx, projectID); err != nil {
		return nil, err
	}
	// Nor a limited owner's (EXC-899): code is not pushed into a runtime for them.
	if err := h.containerGate.CheckProject(ctx, projectID); err != nil {
		return nil, err
	}
	list, err := h.store.List(projectID)
	if err != nil {
		return nil, fmt.Errorf("list functions: %w", err)
	}
	if len(list) == 0 {
		return []edgefn.DeployRequest{}, nil
	}
	env, err := h.deployEnv(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if h.host() != nil {
		// The code goes into the runtime the cluster has: bring it under the sandbox class first.
		if namespace := h.namespaceFor(projectID); namespace != "" {
			if err := h.ensureRuntime(ctx, projectID, namespace, h.runtimeWait.coldStart); err != nil {
				return nil, err
			}
		}
	}
	shared := h.sharedFilesFor(projectID)
	allowedHosts := h.workerEgressHosts(projectID)
	out := make([]edgefn.DeployRequest, 0, len(list))
	for _, fn := range list {
		if fn.Broken {
			continue
		}
		h.replaySeen.put(fn.RuntimeID(), h.loads.current(projectID+"/"+fn.ID))
		code, err := fn.BundleWith(shared)
		if err != nil {
			log.Printf("WARN: replay bundle %s/%s: %v", projectID, fn.ID, err)
			continue
		}
		out = append(out, deployRequestFor(fn, code, env, allowedHosts))
	}
	return out, nil
}

// ReplayRuntimeFor resolves the project's runtime client WITHOUT creating the
// runtime: a cached client, the shared client in single-runtime mode, or a
// client for the project's namespace service. A project with no namespace
// errors; an absent runtime surfaces as an unreachable Status.
func (h *FunctionHandler) ReplayRuntimeFor(ctx context.Context, projectID string) (edgefn.ReplayRuntime, error) {
	if err := h.orgGuard.CheckServing(ctx, projectID); err != nil {
		return nil, err
	}
	if client, ok := h.cachedClient(projectID); ok {
		return h.replayTarget(client), nil
	}
	if h.host() == nil {
		return nil, fmt.Errorf("no runtime client available")
	}
	namespace := h.namespaceFor(projectID)
	if namespace == "" {
		return nil, fmt.Errorf("no namespace for project %s", projectID)
	}
	return h.replayTarget(h.newProjectClient(projectID, namespace)), nil
}

// replayTarget is the runtime a replay deploys into. Each function goes in on its turn and from the record as it is
// then, not from the snapshot the replay was built from (EXC-31): a deploy or delete that happened meanwhile wins.
func (h *FunctionHandler) replayTarget(client *edgefn.RuntimeClient) edgefn.ReplayRuntime {
	return &turnReplayRuntime{RuntimeClient: client, h: h}
}

type turnReplayRuntime struct {
	*edgefn.RuntimeClient
	h *FunctionHandler
}

func (t *turnReplayRuntime) Deploy(ctx context.Context, req edgefn.DeployRequest) error {
	projectID, fnID, ok := strings.Cut(req.ID, "__")
	if !ok {
		return t.RuntimeClient.Deploy(ctx, req)
	}
	ctx, release, err := t.h.turn(ctx, projectID, fnID)
	if err != nil {
		return err
	}
	defer release()
	// A cold-start invoke or a deploy loaded it after this replay's set was built: that one is newer.
	if seen, ok := t.h.replaySeen.take(req.ID); ok && t.h.loads.current(projectID+"/"+fnID) != seen {
		return nil
	}
	fn, err := t.h.store.Get(projectID, fnID)
	if errors.Is(err, edgefn.ErrUnreadableRecord) {
		return nil
	}
	if err != nil {
		return err
	}
	if fn == nil {
		return nil // deleted since the replay was built
	}
	return t.h.deployStored(ctx, t.RuntimeClient, fn)
}

// cachedClient returns the project's cached client, or the shared client in
// single-runtime mode. The instance-store lookup stays outside the lock.
func (h *FunctionHandler) cachedClient(projectID string) (*edgefn.RuntimeClient, bool) {
	h.clientMu.Lock()
	defer h.clientMu.Unlock()
	if client, ok := h.clients[projectID]; ok {
		return client, true
	}
	if shared, ok := h.clients[sharedClientKey]; ok && h.host() == nil {
		return shared, true
	}
	return nil, false
}
