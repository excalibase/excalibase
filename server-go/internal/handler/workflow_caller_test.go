package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/workflow/engine"
)

func callJobs(t *testing.T, h *FunctionHandler, name string) (engine.CallResult, error) {
	t.Helper()
	if err := h.store.Save(&edgefn.Function{ID: "jobs", Name: "jobs", ProjectID: "proj_a", Files: []edgefn.File{{Path: "index.ts", Content: "export default () => 1"}}}); err != nil {
		t.Fatal(err)
	}
	return h.WorkflowCaller().Call(context.Background(), engine.CallRequest{ProjectID: "proj_a", Function: name,
		IdempotencyKey: "wft_1", Args: json.RawMessage(`{"n":1}`)})
}

func TestWorkflowCaller_SendsTheArgsAndTheKey(t *testing.T) {
	var calls []runtimeCall
	srv := fakeRuntime(t, http.StatusOK, &calls)
	h := invokerHandler(t, srv, "ACTIVE")
	if _, err := callJobs(t, h, "jobs"); err != nil {
		t.Fatal(err)
	}
	var envelope edgefn.InvokeRequest
	if len(calls) != 1 || calls[0].Path != "/invoke/proj_a__jobs" || json.Unmarshal([]byte(calls[0].Body), &envelope) != nil {
		t.Fatalf("%+v", calls)
	}
	if envelope.Body != `{"args":{"n":1}}` || envelope.Headers["idempotency-key"] != "wft_1" {
		t.Errorf("%+v", envelope)
	}
}

// A workflow is tenant-written: only a function the platform deployed is called.
func TestWorkflowCaller_AnUnknownFunctionIsNotCalled(t *testing.T) {
	var calls []runtimeCall
	h := invokerHandler(t, fakeRuntime(t, http.StatusOK, &calls), "ACTIVE")
	if _, err := callJobs(t, h, "never-deployed"); !errors.Is(err, engine.ErrFunctionMissing) || len(calls) != 0 {
		t.Fatal(err, calls)
	}
}

func TestWorkflowCaller_ProjectThatMayNotBeServed(t *testing.T) {
	var calls []runtimeCall
	h := invokerHandler(t, fakeRuntime(t, http.StatusOK, &calls), string(domain.StatusDeleting))
	if _, err := callJobs(t, h, "jobs"); !errors.Is(err, engine.ErrNotServable) || len(calls) != 0 {
		t.Fatal(err, calls)
	}
}

func TestWorkflowCaller_ALargeAnswerIsNotRead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(edgefn.InvokeResponse{Status: 200, Body: strings.Repeat("x", 3<<20)})
	}))
	t.Cleanup(srv.Close)
	h := invokerHandler(t, srv, "ACTIVE")
	if _, err := callJobs(t, h, "jobs"); !errors.Is(err, engine.ErrAnswerTooLarge) {
		t.Fatal(err)
	}
}
