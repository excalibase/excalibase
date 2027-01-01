package handler

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
)

// EXC-1368: a lookup that failed is not a lookup that found nothing. A caller told
// 401 or 404 signs its user out or gives up; told 503 it tries again.

// errLookupFailed marks a platform record that could not be read.
var errLookupFailed = errors.New("a platform record could not be read")

const (
	msgNotJudged     = domain.MsgNotJudged
	lookupRetryAfter = "5"
)

// callLookupTimeout bounds the reads of a call that have no deadline of their own.
// A var so that a test of a read nobody answers does not sit it out.
var callLookupTimeout = 5 * time.Second

// findFunction is the function a call names, nil when there is none. A name no
// function can have is none, without a read.
func (h *FunctionHandler) findFunction(projectID, fnID string) (*edgefn.Function, error) {
	if edgefn.ValidateProjectID(projectID) != nil || edgefn.ValidateID(fnID) != nil {
		return nil, nil
	}
	fn, err := h.store.Get(projectID, fnID)
	if err != nil {
		return nil, fmt.Errorf("%w: function %s: %w", errLookupFailed, fnID, err)
	}
	return fn, nil
}

// calledFunction is findFunction for the trusted ways in, which say outright that
// a name is wrong or not there. It reports false once it has answered.
func (h *FunctionHandler) calledFunction(w http.ResponseWriter, projectID, fnID string) (*edgefn.Function, bool) {
	return h.namedFunction(w, projectID, fnID, false)
}

// shownFunction is calledFunction for the ways that run no code, so a record
// that cannot be read is still there to be looked at and deleted (EXC-1385).
func (h *FunctionHandler) shownFunction(w http.ResponseWriter, projectID, fnID string) (*edgefn.Function, bool) {
	return h.namedFunction(w, projectID, fnID, true)
}

func (h *FunctionHandler) namedFunction(w http.ResponseWriter, projectID, fnID string, brokenToo bool) (*edgefn.Function, bool) {
	if err := errors.Join(edgefn.ValidateProjectID(projectID), edgefn.ValidateID(fnID)); err != nil {
		httpError(w, safeError(err), http.StatusBadRequest)
		return nil, false
	}
	fn, err := h.findFunction(projectID, fnID)
	if brokenToo && errors.Is(err, edgefn.ErrUnreadableRecord) {
		return edgefn.BrokenFunction(projectID, fnID), true
	}
	if err != nil {
		writeLookupNotStarted(w, projectID, err)
		return nil, false
	}
	if fn == nil {
		httpError(w, errFunctionNotFound, http.StatusNotFound)
		return nil, false
	}
	return fn, true
}

// writeLookupNotStarted is writeLookupFailed where the call was not made and nothing was changed.
func writeLookupNotStarted(w http.ResponseWriter, projectID string, err error) {
	overbreak.NothingRan(w)
	writeLookupFailed(w, projectID, err)
}

// writeLookupFailed tells the caller to try again; only the log says what failed.
func writeLookupFailed(w http.ResponseWriter, projectID string, err error) {
	writeNotJudged(w, fmt.Errorf("function call for %s: %w", projectID, err))
}
