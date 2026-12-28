package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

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
// deleted meanwhile has nothing to push. One whose record cannot be read is taken out of the runtime: its loaded copy
// holds the old secrets and hosts, and other functions could go on calling it. Any other failed read is an error, not "applied".
func (h *FunctionHandler) pushStored(ctx context.Context, client *edgefn.RuntimeClient, listed *edgefn.Function) error {
	ctx, release, err := h.turn(ctx, listed.ProjectID, listed.ID)
	if err != nil {
		return fmt.Errorf("deploy %s: %w", listed.RuntimeID(), err)
	}
	defer release()
	fn, err := h.store.Get(listed.ProjectID, listed.ID)
	if errors.Is(err, edgefn.ErrUnreadableRecord) {
		return client.Delete(ctx, listed.RuntimeID())
	}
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
	if err := client.Deploy(ctx, deployRequestFor(fn, code, env, h.workerEgressHosts(fn.ProjectID))); err != nil {
		return err
	}
	h.loads.loaded(fn.ProjectID + "/" + fn.ID)
	return nil
}

// restoreRuntime makes the runtime hold what the store holds after a deploy it may have accepted was not kept: nothing
// removes the function, a version sends that one again. It is best effort and logged; if it fails too, the next replay
// (which deploys from the store) makes the runtime agree.
func (h *FunctionHandler) restoreRuntime(ctx context.Context, client *edgefn.RuntimeClient, projectID, fnID string, stored *edgefn.Function) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), turnRestore)
	defer cancel()
	if stored == nil {
		if err := client.Delete(ctx, projectID+"__"+fnID); err != nil {
			log.Printf("WARN: remove %s/%s from the runtime: %v", projectID, fnID, err)
		}
		return
	}
	if err := h.deployStored(ctx, client, stored); err != nil {
		log.Printf("WARN: put %s/%s back in the runtime: %v", projectID, fnID, err)
	}
}

// deployThenStore sends fn to the runtime and, once it said yes, stores the record (EXC-31). It answers the caller and
// returns false when either failed, with the cron sync undone and the runtime on the stored version.
func (h *FunctionHandler) deployThenStore(w http.ResponseWriter, r *http.Request, client *edgefn.RuntimeClient, fn *edgefn.Function, request edgefn.DeployRequest, previous *edgefn.Function, sync *cronSync) bool {
	projectID := fn.ProjectID
	report, deployErr := client.DeployReporting(r.Context(), request)
	if deployErr != nil {
		// The deploy didn't land, so the cron sync is undone too. The store was not touched.
		sync.drop()
		var refused *edgefn.CodeRejectedError
		if errors.As(deployErr, &refused) {
			httpError(w, refused.Reason, http.StatusBadRequest)
			return false
		}
		// Anything but a plain refusal may still have been accepted (the answer was lost, or the caller went away):
		// the caller is told no, so the runtime goes back to the stored version before the turn is given up.
		h.restoreRuntime(r.Context(), client, projectID, fn.ID, previous)
		if !writeRuntimeFailure(w, "deploy "+fn.RuntimeID(), deployErr) {
			writePublicError(w, deployErr, http.StatusBadGateway)
		}
		return false
	}
	if !h.adoptReportedCrons(w, r, fn, previous, request.Code, report, sync) {
		// The runtime already holds the new code: put it back on the version that stays.
		h.restoreRuntime(r.Context(), client, projectID, fn.ID, previous)
		return false
	}
	h.loads.loaded(projectID + "/" + fn.ID)
	// The runtime said yes: now the record, on the turn's context, so a caller who has gone changes nothing here. If the
	// save fails the store is read back to see what it holds, and the runtime is made to match that, not assumed to
	// be `previous`.
	if saveErr := h.store.Save(fn); saveErr != nil {
		stored, landed := h.afterFailedSave(r.Context(), fn, previous)
		if !landed {
			log.Printf("function %s/%s: store after deploy: %v", projectID, fn.ID, saveErr)
			sync.drop()
			h.restoreRuntime(r.Context(), client, projectID, fn.ID, stored)
			httpError(w, "the function loaded but could not be saved, so it was not put live; try again", http.StatusInternalServerError)
			return false
		}
	}
	return true
}

// afterFailedSave reads the store after a save answered with an error. landed says the record is in fact the new one
// (the answer was lost, not the write); otherwise stored is what the store holds, or previous when it cannot be read.
func (h *FunctionHandler) afterFailedSave(ctx context.Context, fn, previous *edgefn.Function) (stored *edgefn.Function, landed bool) {
	current, err := h.store.Get(fn.ProjectID, fn.ID)
	if err != nil {
		log.Printf("WARN: read back %s/%s after a failed save: %v", fn.ProjectID, fn.ID, err)
		return previous, false
	}
	if current != nil && sameDeployedFunction(current, fn) {
		return current, true
	}
	return current, false
}

// deployEnv merges the project's user secrets over the platform builtins.
// A secrets failure is an error: deploy, replay and redeploy must not ship a
// function without its secrets.
func (h *FunctionHandler) deployEnv(ctx context.Context, projectID string) (map[string]string, error) {
	return h.mergeSecrets(projectID, h.builtinEnv(ctx, projectID))
}

func (h *FunctionHandler) mergeSecrets(projectID string, builtins map[string]string) (map[string]string, error) {
	if h.secrets == nil {
		return builtins, nil
	}
	return h.secrets.BuildEnvForDeploy(projectID, builtins)
}

// sameDeployedFunction says whether a and b are the same function as far as a caller can set it: the files, the
// description, the schedule, routes, schema, warm setting and the rest. What a save or the runtime fills in (version,
// timestamps, the metadata the runtime reports back) is left out.
func sameDeployedFunction(a, b *edgefn.Function) bool {
	return bytes.Equal(comparableForm(a), comparableForm(b))
}

func comparableForm(fn *edgefn.Function) []byte {
	copied := *fn
	copied.Version = 0
	copied.CreatedAt = time.Time{}
	copied.UpdatedAt = time.Time{}
	copied.ExportMetadata = nil
	copied.IsInternal = false
	encoded, err := json.Marshal(copied)
	if err != nil {
		return nil
	}
	return encoded
}
