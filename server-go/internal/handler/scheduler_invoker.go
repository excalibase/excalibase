package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/scheduler"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/lib/pq"
)

// schedulerInvokeTimeout bounds one scheduled dispatch; the scheduler owns
// the number because the claim lease must outlast it.
const schedulerInvokeTimeout = scheduler.InvokeTimeout

// RuntimeInvoker dispatches a scheduled task to the project's Deno runtime.
// It is the production implementation of scheduler.Invoker and deliberately
// reuses the handler's own resolution path: the same client cache, the same
// per-project runtime credential, and the same refusal to serve a project a
// teardown or an unconfirmed restore owns.
type RuntimeInvoker struct {
	handler *FunctionHandler
	timeout time.Duration
	// sendWithin is how far into the timeout a call may still be sent: the rest
	// must hold a whole run, or the task is retried while the function still runs.
	sendWithin time.Duration
}

// runtimeRunLimit is how long the runtime lets one call run.
const runtimeRunLimit = 30 * time.Second

// errNoTimeToRun leaves a task to its retry: the runtime took too long to get.
var errNoTimeToRun = errors.New("not sent: too little time left to run the function")

// SchedulerInvoker returns the invoker the function scheduler dispatches
// through. It holds the handler, not a copy of its wiring, so a runtime
// client evicted by a project's teardown is re-resolved here too.
func (h *FunctionHandler) SchedulerInvoker() *RuntimeInvoker {
	return &RuntimeInvoker{handler: h, timeout: schedulerInvokeTimeout,
		sendWithin: schedulerInvokeTimeout - runtimeRunLimit}
}

// scheduledInvokeBody is the request body shape the runtime reads for a
// v2 export: `{args, txnRefId?, runDepth?}`. A scheduled task is always a
// top-level call, so it carries args alone.
type scheduledInvokeBody struct {
	Args json.RawMessage `json:"args"`
}

// Invoke runs one scheduled task. A project that may not be served is
// reported as scheduler.ErrNotServable so the worker closes the task
// instead of spending its retries; every other failure is returned as-is
// and the worker's retry policy decides.
func (i *RuntimeInvoker) Invoke(
	ctx context.Context,
	projectID, moduleName, exportName string,
	args json.RawMessage,
) error {
	ctx, cancel := context.WithTimeout(ctx, i.timeout)
	defer cancel()
	started := time.Now()
	inTime := func() error {
		if time.Since(started) > i.sendWithin {
			return errNoTimeToRun
		}
		return nil
	}

	client, err := i.handler.runtimeClient(ctx, projectID, forCall)
	if err != nil {
		return fmt.Errorf("resolve runtime for %s: %w", projectID, notServable(err))
	}

	runtimeID := projectID + "__" + moduleName
	body, err := json.Marshal(scheduledInvokeBody{Args: argsOrEmpty(args)})
	if err != nil {
		return fmt.Errorf("marshal args for %s.%s: %w", moduleName, exportName, err)
	}
	req := edgefn.InvokeRequest{
		Method:  "POST",
		URL:     "/invoke/" + runtimeID,
		Headers: map[string]string{"content-type": "application/json"},
		Body:    string(body),
	}
	seen := i.handler.loads.current(projectID + "/" + moduleName)
	if err := inTime(); err != nil {
		return fmt.Errorf("invoke %s.%s: %w", moduleName, exportName, err)
	}
	resp, client, err := i.handler.invokeRuntime(ctx, projectID, client, runtimeID, req, inTime)
	if errors.Is(err, edgefn.ErrFunctionNotDeployed) {
		resp, err = i.invokeStored(ctx, client, lostFunction{projectID, moduleName, seen}, req, err, inTime)
	}
	return scheduledOutcome(moduleName+"."+exportName, resp, err)
}

// scheduledOutcome is what a scheduled call failed with. The scheduler writes it to the task's last_error, the log
// of a cron call, so a circle of calls is named there too, and by no inner name (EXC-1318).
func scheduledOutcome(task string, resp *edgefn.InvokeResponse, err error) error {
	switch {
	case errors.Is(err, edgefn.ErrNoFreeWorker):
		return fmt.Errorf("invoke %s: %w. %s", task, edgefn.ErrNoFreeWorker, circleOfCalls)
	case err != nil:
		return fmt.Errorf("invoke %s: %w", task, notServable(err))
	case resp.Status < 400:
		return nil
	// The function's own call was refused, and it handed that answer on or threw it.
	case strings.Contains(resp.Body, edgefn.CircleOfCalls):
		return fmt.Errorf("invoke %s: function returned %d. %s", task, resp.Status, circleOfCalls)
	}
	return fmt.Errorf("invoke %s: function returned %d", task, resp.Status)
}

// notServable marks an error that says the project may not be served, which closes the task instead of retrying it.
func notServable(err error) error {
	if errors.Is(err, errLookupFailed) || errors.Is(err, orgguard.ErrCheckUnavailable) {
		return errors.Join(scheduler.ErrNotJudged, err)
	}
	if errors.Is(err, ErrProjectDeleting) || errors.Is(err, ErrProjectRestoring) || errors.Is(err, orgguard.ErrOrgSuspended) {
		return fmt.Errorf("%w: %v", scheduler.ErrNotServable, err)
	}
	return err
}

// lostFunction names a function a runtime does not hold; seen is its load count from before the call that found out.
type lostFunction struct {
	projectID, moduleName string
	seen                  uint64
}

// invokeStored deploys a function a restarted runtime lost and invokes it
// again. A function the store no longer holds keeps the runtime's answer.
func (i *RuntimeInvoker) invokeStored(ctx context.Context, client *edgefn.RuntimeClient, lost lostFunction, req edgefn.InvokeRequest, notDeployed error, inTime func() error) (*edgefn.InvokeResponse, error) {
	if i.handler.store == nil {
		return nil, notDeployed
	}
	fn, err := i.handler.findFunction(lost.projectID, lost.moduleName)
	if err != nil {
		return nil, err
	}
	if fn == nil {
		return nil, notDeployed
	}
	if err := i.handler.redeployFunction(ctx, client, fn, lost.seen); err != nil {
		return nil, fmt.Errorf("redeploy %s: %w", fn.RuntimeID(), err)
	}
	// Deploying again takes time of its own: an empty runtime is the usual case after it was made again.
	if err := inTime(); err != nil {
		return nil, err
	}
	return client.Invoke(ctx, fn.RuntimeID(), req)
}

// argsOrEmpty keeps the body valid JSON for a task stored without args.
func argsOrEmpty(args json.RawMessage) json.RawMessage {
	if len(args) == 0 {
		return json.RawMessage(`{}`)
	}
	return args
}

// storeRegistry answers the sweep's "did the platform deploy this?" from the
// function store — the same record the invoke routes resolve against.
type storeRegistry struct{ store edgefn.Store }

func (r storeRegistry) HasFunction(projectID, moduleName string) (bool, error) {
	if r.store == nil {
		return false, errors.New("no function store configured")
	}
	if edgefn.ValidateID(moduleName) != nil {
		return false, nil
	}
	fn, err := r.store.Get(projectID, moduleName)
	if err != nil {
		return false, registryError(err)
	}
	return fn != nil, nil
}

// registryError marks a failed read the platform did answer as one record's own.
// A decoding error can quote the record, so only the database's words go with it.
func registryError(err error) error {
	if storage.IsUnavailable(err) {
		return err
	}
	var refused *pq.Error
	if errors.As(err, &refused) {
		return fmt.Errorf("%w, the database says: %w", scheduler.ErrRecordUnreadable, refused)
	}
	return scheduler.ErrRecordUnreadable
}

// SchedulerFunctions returns the registry the sweep checks a claimed row's
// module name against. Rows are tenant-written; only a module the platform
// deployed for that project may run.
func (h *FunctionHandler) SchedulerFunctions() scheduler.FunctionChecker {
	return storeRegistry{store: h.store}
}
