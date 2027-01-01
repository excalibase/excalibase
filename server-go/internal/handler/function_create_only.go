package handler

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
)

const codeFunctionExists = "function_exists"

// createOnly is a caller that asks for a new function and none to be replaced (If-None-Match: *, EXC-1547). It is
// judged within the function's turn, so of two such callers at the same moment, on one server or two, one creates.
func createOnly(r *http.Request) bool { return r.Header.Get(hdrIfNoneMatch) == "*" }

// replacedBy is the version a deploy of the function replaces; ok is false once the request was answered.
func (h *FunctionHandler) replacedBy(w http.ResponseWriter, r *http.Request, projectID, fnID string) (previous *edgefn.Function, replaces, ok bool) {
	// A failed redeploy must leave the version the runtime still serves.
	// A record that cannot be read is deployed over, with no version to go back to.
	previous, err := h.store.Get(projectID, fnID)
	if err != nil && !errors.Is(err, edgefn.ErrUnreadableRecord) {
		writeLookupNotStarted(w, projectID, err)
		return nil, false, false
	}
	replaces = previous != nil || err != nil
	if replaces && createOnly(r) {
		writeFunctionExists(w, fnID)
		return nil, true, false
	}
	return previous, replaces, true
}

func writeFunctionExists(w http.ResponseWriter, id string) {
	writeCodedError(w, http.StatusPreconditionFailed, codeFunctionExists,
		fmt.Sprintf("a function with the ID %q exists already; nothing was changed", id))
}

const outcomeCreated = "created"

// functionDeployed is the stored function and what the deploy did: "created", or "replaced" the code that was there.
type functionDeployed struct {
	edgefn.Function
	Outcome string `json:"outcome"`
}

func deployedFunction(fn edgefn.Function, replaces bool) functionDeployed {
	if replaces {
		return functionDeployed{fn, "replaced"}
	}
	return functionDeployed{fn, outcomeCreated}
}
