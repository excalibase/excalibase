package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
)

func (h *FunctionHandler) pushAllFunctions(r *http.Request, projectID string) error {
	list, err := h.store.List(projectID)
	if err != nil {
		return fmt.Errorf("list functions: %w", err)
	}
	if len(list) == 0 {
		return nil
	}
	client, err := h.runtimeClientFor(r.Context(), projectID)
	if err != nil {
		return fmt.Errorf("runtime client: %w", err)
	}
	var failures []error
	for _, listed := range list {
		if err := h.pushStored(r.Context(), client, listed); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// pushStored deploys fn as the store holds it once its turn comes: a deploy in flight finishes first, and the
// record, the project's secrets and its egress are all read after that, so a redeploy that waited never ships
// older ones than a change made while it waited, and a rotated secret is never put back (EXC-31). A function
// deleted meanwhile has nothing to push; any other failed read is an error, not "applied".
func (h *FunctionHandler) pushStored(ctx context.Context, client *edgefn.RuntimeClient, listed *edgefn.Function) error {
	release, err := h.turn(ctx, listed.ProjectID, listed.ID)
	if err != nil {
		return fmt.Errorf("deploy %s: %w", listed.RuntimeID(), err)
	}
	defer release()
	fn, err := h.store.Get(listed.ProjectID, listed.ID)
	if err != nil {
		return fmt.Errorf("read %s: %w", listed.RuntimeID(), err)
	}
	if fn == nil {
		return nil
	}
	if err := h.deployStored(ctx, client, fn); err != nil {
		return fmt.Errorf("deploy %s: %w", fn.RuntimeID(), err)
	}
	return nil
}

// deployStored sends fn to the runtime as a deploy does, with the secrets, egress and shared files as they are now.
// The caller holds the function's turn.
func (h *FunctionHandler) deployStored(ctx context.Context, client *edgefn.RuntimeClient, fn *edgefn.Function) error {
	env, err := h.deployEnv(ctx, fn.ProjectID)
	if err != nil {
		return fmt.Errorf("build env: %w", err)
	}
	code, err := fn.BundleWith(h.sharedFilesFor(fn.ProjectID))
	if err != nil {
		return fmt.Errorf("bundle %s: %w", fn.ID, err)
	}
	return client.Deploy(ctx, deployRequestFor(fn, code, env, h.workerEgressHosts(fn.ProjectID)))
}

// restoreRuntime puts the runtime back on the version the store holds after a deploy it accepted could not be
// recorded: a first deploy is removed, a redeploy sends the previous version again. It is best effort and logged; if
// it fails too, the next replay (which deploys from the store) makes the runtime agree.
func (h *FunctionHandler) restoreRuntime(ctx context.Context, client *edgefn.RuntimeClient, projectID, fnID string, previous *edgefn.Function) {
	ctx = context.WithoutCancel(ctx)
	if previous == nil {
		if err := client.Delete(ctx, projectID+"__"+fnID); err != nil {
			log.Printf("WARN: remove %s/%s from the runtime: %v", projectID, fnID, err)
		}
		return
	}
	if err := h.deployStored(ctx, client, previous); err != nil {
		log.Printf("WARN: put %s/%s back in the runtime: %v", projectID, fnID, err)
	}
}
