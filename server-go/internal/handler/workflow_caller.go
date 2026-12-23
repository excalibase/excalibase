package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/workflow/engine"
)

// maxWorkflowAnswer bounds what is read of a function's answer: the engine keeps
// 256 KiB of it, and JSON escaping can write one byte as six.
const maxWorkflowAnswer = 2 << 20

// WorkflowCaller calls deployed functions for the workflow engine, through the
// same resolution path as the scheduler.
type WorkflowCaller struct{ handler *FunctionHandler }

// WorkflowCaller returns the caller the workflow dispatcher uses.
func (h *FunctionHandler) WorkflowCaller() *WorkflowCaller { return &WorkflowCaller{handler: h} }

// Call runs one function of the project with args. The caller bounds the time.
func (c *WorkflowCaller) Call(ctx context.Context, r engine.CallRequest) (engine.CallResult, error) {
	var none engine.CallResult
	fn, err := c.handler.store.Get(r.ProjectID, r.Function)
	if err != nil {
		return none, fmt.Errorf("read function: %w", err)
	}
	if fn == nil {
		return none, engine.ErrFunctionMissing
	}
	client, err := c.handler.runtimeClientFor(ctx, r.ProjectID)
	if errors.Is(err, ErrProjectDeleting) || errors.Is(err, ErrProjectRestoring) || errors.Is(err, orgguard.ErrOrgSuspended) {
		return none, engine.ErrNotServable
	}
	if err != nil {
		return none, fmt.Errorf("resolve the project runtime: %w", err)
	}
	body, err := json.Marshal(scheduledInvokeBody{Args: argsOrEmpty(r.Args)})
	if err != nil {
		return none, fmt.Errorf("encode the args: %w", err)
	}
	req := edgefn.InvokeRequest{
		Method:  "POST",
		URL:     "/invoke/" + fn.RuntimeID(),
		Headers: map[string]string{hdrContentType: mimeJSON, "idempotency-key": r.IdempotencyKey},
		Body:    string(body),
	}
	resp, err := c.invoke(ctx, client, fn, req)
	if errors.Is(err, edgefn.ErrResponseTooLarge) {
		return none, engine.ErrAnswerTooLarge
	}
	if err != nil {
		return none, fmt.Errorf("invoke %s: %w", fn.RuntimeID(), err)
	}
	return engine.CallResult{Status: resp.Status, Body: resp.Body}, nil
}

// invoke calls fn and, when a restarted runtime no longer holds it, deploys it
// again and calls once more. A call that was refused did not run.
func (c *WorkflowCaller) invoke(ctx context.Context, client *edgefn.RuntimeClient, fn *edgefn.Function, req edgefn.InvokeRequest) (*edgefn.InvokeResponse, error) {
	seen := c.handler.loads.current(fn.ProjectID + "/" + fn.ID)
	resp, err := client.InvokeBounded(ctx, fn.RuntimeID(), req, maxWorkflowAnswer)
	if !errors.Is(err, edgefn.ErrFunctionNotDeployed) {
		return resp, err
	}
	if err := c.handler.redeployFunction(ctx, client, fn, seen); err != nil {
		return nil, fmt.Errorf("load %s again: %w", fn.RuntimeID(), err)
	}
	return client.InvokeBounded(ctx, fn.RuntimeID(), req, maxWorkflowAnswer)
}
