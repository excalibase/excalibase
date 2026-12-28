package handler

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
)

// EXC-1290: a call that fails around a rollout leaves in the log why, for which project and which pods there
// were, so that the next one explains itself.

// runtimePodNamer is a cluster that can name a runtime's pods.
type runtimePodNamer interface {
	DenoRuntimePods(ctx context.Context, namespace string) ([]string, error)
}

// runtimeFailureReason is what became of a call that got no answer.
func runtimeFailureReason(err error) string {
	var network net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "caller gave up"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return "timeout"
	case errors.Is(err, syscall.ECONNRESET):
		return "connection reset"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "EOF"
	}
	return "other"
}

// invokeLogged is invokeDeployed that logs a failed call: no answer, or a server error while the runtime is
// being replaced (a function's own 500 is its business otherwise).
func (h *FunctionHandler) invokeLogged(ctx context.Context, client *edgefn.RuntimeClient, fn *edgefn.Function, req edgefn.InvokeRequest) (*edgefn.InvokeResponse, error) {
	resp, err := h.invokeDeployed(ctx, client, fn, req)
	var refused *edgefn.CodeRejectedError
	switch {
	// A busy runtime is no rollout fault, and reading the pods for every refused call of a burst would be its own load.
	case errors.Is(err, edgefn.ErrRuntimeBusy):
	// The answer's own line says what could not be read.
	case errors.Is(err, errLookupFailed):
	case err != nil && !errors.As(err, &refused):
		h.logFailedCall(ctx, fn.ProjectID, runtimeFailureReason(err))
	case err == nil && resp.Status >= http.StatusInternalServerError && h.runtimeRestarting(ctx, fn.ProjectID):
		h.logFailedCall(ctx, fn.ProjectID, "the runtime answered "+strconv.Itoa(resp.Status)+" during a rollout")
	}
	return resp, err
}

func (h *FunctionHandler) logFailedCall(ctx context.Context, projectID, reason string) {
	pods := "not read"
	if namer, ok := h.k8sClient.(runtimePodNamer); ok {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if named, err := namer.DenoRuntimePods(ctx, h.namespaceFor(projectID)); err == nil {
			pods = strings.Join(named, ", ")
		}
	}
	log.Printf("WARN: function call failed: %s (project %s; runtime pods: %s)", reason, safeLog(projectID), pods)
}
