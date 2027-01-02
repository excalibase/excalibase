package handler

import (
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
)

// runtimeCrashBody is what the runtime answers for a function that threw.
const runtimeCrashBody = `{"error":"internal error"}`

// writeCallAnswer writes what the function answered, or that its project is paused.
func (h *FunctionHandler) writeCallAnswer(w http.ResponseWriter, projectID string, caller callerAuth, resp *edgefn.InvokeResponse) {
	if !h.writePausedCrash(w, projectID, caller, resp) {
		writeRuntimeResponse(w, projectID, resp)
	}
}

// writePausedCrash answers for a function that threw while its project is paused, which is nearly always the
// database it could not reach. Only a caller who proved to belong to the project is told; a function that did
// answer is never touched, since one that needs no database goes on working. It has no Retry-After: the
// function ran, so nobody is asked to send the call again.
func (h *FunctionHandler) writePausedCrash(w http.ResponseWriter, projectID string, caller callerAuth, resp *edgefn.InvokeResponse) bool {
	if caller == authUnverified || resp.Status != http.StatusInternalServerError || resp.Body != runtimeCrashBody {
		return false
	}
	inst, err := h.instanceFor(projectID)
	if err != nil || inst.Status != string(domain.StatusPaused) {
		return false
	}
	w.Header().Set(hdrContentType, mimeJSON)
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`{"error":"the project is paused","code":"project_paused"}`))
	return true
}
