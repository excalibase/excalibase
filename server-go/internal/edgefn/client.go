package edgefn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"
)

const errCreateRequest = "create request: %w"

// DeployRequest is the payload the platform sends to /deploy on the Deno runtime.
// Code is the already-bundled JS source; Secrets are merged user + built-in env vars.
type DeployRequest struct {
	ID      string            `json:"id"`
	Code    string            `json:"code"`
	Secrets map[string]string `json:"secrets,omitempty"`
	// AllowedHosts is the project's effective outbound allowlist (EXC-348).
	// The runtime grants the worker `net` access to these hosts in addition
	// to its own ALLOWED_HOSTS env — the only way a shared (docker) runtime
	// can scope egress per project. Omitted = no extra hosts.
	AllowedHosts []string `json:"allowedHosts,omitempty"`
}

// InvokeRequest is forwarded to the runtime on /invoke/{id}. The runtime
// reconstructs a Fetch API Request from these fields and calls the user's
// default export.
type InvokeRequest struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// InvokeResponse is what the runtime returns — the user handler's Response
// serialized as status + headers + body.
type InvokeResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// LogEntry is a single captured console.* line from user code, as returned
// by GET /logs/{id} on the runtime. Timestamps are unix-ms.
type LogEntry struct {
	Level string `json:"level"`
	Msg   string `json:"msg"`
	TS    int64  `json:"ts"`
}

// RuntimeClient communicates with the shared Deno runtime over HTTP.
type RuntimeClient struct {
	baseURL     string
	secret      string
	http        *http.Client
	retryBudget time.Duration
	retryBase   time.Duration
	// unanswered is set while the last call could not connect.
	unanswered atomic.Bool
	// gone says whether the runtime no longer exists; nil when nothing can tell.
	gone func(context.Context) bool
}

// SetGoneCheck asks check at the first connection that cannot be made, so a call
// to a runtime that no longer exists does not wait out the retries.
func (c *RuntimeClient) SetGoneCheck(check func(context.Context) bool) { c.gone = check }

// Unanswered reports that the last call could not connect to the runtime, which
// is then possibly gone.
func (c *RuntimeClient) Unanswered() bool { return c.unanswered.Load() }

// NotReached reports a call whose connection was never made, so nothing of it
// arrived and it may be sent again.
func NotReached(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// do sends one request and records whether it could connect.
func (c *RuntimeClient) do(req *http.Request) (*http.Response, error) {
	resp, err := c.http.Do(req)
	c.unanswered.Store(NotReached(err))
	return resp, err
}

func NewRuntimeClient(baseURL, secret string) *RuntimeClient {
	return &RuntimeClient{
		baseURL:     baseURL,
		secret:      secret,
		http:        &http.Client{Timeout: 35 * time.Second},
		retryBudget: DefaultRuntimeRetryBudget,
		retryBase:   defaultRetryBase,
	}
}

func (c *RuntimeClient) setHeaders(req *http.Request) {
	if c.secret != "" {
		req.Header.Set("X-Runtime-Secret", c.secret)
	}
	req.Header.Set("Content-Type", "application/json")
}

// RuntimeStatus is what GET /health on the runtime reports. BootID is a random
// id minted once per runtime process, so a changed value means the runtime
// restarted and dropped every deployed function (EXC-337). Empty on runtimes
// that predate the field.
type RuntimeStatus struct {
	Healthy bool
	BootID  string
	Scripts int
}

func (c *RuntimeClient) Health(ctx context.Context) (bool, error) {
	status, err := c.Status(ctx)
	return status.Healthy, err
}

// Status fetches /health and decodes the runtime's self-report. A non-200
// answer is reported as unhealthy without error; transport failures error.
func (c *RuntimeClient) Status(ctx context.Context) (RuntimeStatus, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.baseURL+"/health", nil)
	if err != nil {
		return RuntimeStatus{}, fmt.Errorf(errCreateRequest, err)
	}
	c.setHeaders(req)
	resp, err := c.do(req)
	if err != nil {
		return RuntimeStatus{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return RuntimeStatus{}, nil
	}
	var body struct {
		BootID  string `json:"bootId"`
		Scripts int    `json:"scripts"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return RuntimeStatus{}, fmt.Errorf("decode health: %w", err)
	}
	return RuntimeStatus{Healthy: true, BootID: body.BootID, Scripts: body.Scripts}, nil
}

// Deploy registers or replaces a function in the runtime. The runtime
// instantiates a fresh Deno Worker with the supplied code + secrets env.
func (c *RuntimeClient) Deploy(ctx context.Context, deployReq DeployRequest) error {
	_, err := c.deploy(ctx, deployReq)
	return err
}

func (c *RuntimeClient) deploy(ctx context.Context, deployReq DeployRequest) (CronReport, error) {
	body, err := json.Marshal(deployReq)
	if err != nil {
		return CronReport{}, fmt.Errorf("marshal deploy body: %w", err)
	}
	resp, err := c.send(ctx, http.MethodPost, "/deploy", wholeBody(body), retryTransport)
	if err != nil {
		return CronReport{}, fmt.Errorf("deploy %s: %w", deployReq.ID, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusBadRequest {
			if reason := runtimeErrorText(b); reason != "" {
				return CronReport{}, &CodeRejectedError{ID: deployReq.ID, Reason: reason}
			}
		}
		return CronReport{}, fmt.Errorf("deploy %s: status %d: %s", deployReq.ID, resp.StatusCode, string(b))
	}
	return readCronReport(resp.Body), nil
}

// CodeRejectedError is a deploy the runtime refused because of the function's
// own code (it does not load, or has no default handler). Reason is the
// runtime's message, written for the function's author.
type CodeRejectedError struct {
	ID     string
	Reason string
}

func (e *CodeRejectedError) Error() string {
	return fmt.Sprintf("deploy %s: refused: %s", e.ID, e.Reason)
}

// runtimeErrorText reads the runtime's {"error": "..."} answer.
func runtimeErrorText(body []byte) string {
	var answer struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return ""
	}
	return answer.Error
}

// Invoke calls the function with the given Request shape and returns the
// Response shape. Caller is responsible for forwarding it to the end user.
func (c *RuntimeClient) Invoke(ctx context.Context, id string, invokeReq InvokeRequest) (*InvokeResponse, error) {
	body, err := invokeBody(invokeReq)
	if err != nil {
		return nil, fmt.Errorf("marshal invoke body: %w", err)
	}
	resp, err := c.send(ctx, http.MethodPost, "/invoke/"+url.PathEscape(id), body, retryRefused)
	if err != nil {
		return nil, fmt.Errorf("invoke %s: %w", id, err)
	}
	defer resp.Body.Close()

	// The function's own status travels inside a 200 answer, so this one is the runtime's refusal.
	if resp.StatusCode == http.StatusServiceUnavailable {
		return nil, fmt.Errorf("invoke %s: %w", id, busyRefusal(resp.Body))
	}
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if notDeployed(resp.StatusCode, b, id) {
			return nil, fmt.Errorf("invoke %s: %w", id, ErrFunctionNotDeployed)
		}
		return nil, fmt.Errorf("invoke %s: status %d: %s", id, resp.StatusCode, string(b))
	}
	var result InvokeResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("invoke %s: decode response: %w", id, err)
	}
	return &result, nil
}

// Delete takes a function out of the runtime. One that is not there is removed; any other refusal is an error.
func (c *RuntimeClient) Delete(ctx context.Context, id string) error {
	req, err := http.NewRequestWithContext(ctx, "DELETE", c.baseURL+"/delete/"+url.PathEscape(id), nil)
	if err != nil {
		return fmt.Errorf(errCreateRequest, err)
	}
	c.setHeaders(req)
	resp, err := c.do(req)
	if err != nil {
		return fmt.Errorf("delete %s: %w", id, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusMultipleChoices && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("delete %s: the runtime answered %d", id, resp.StatusCode)
	}
	return nil
}

// Logs fetches the ring buffer for a function from the runtime. If sinceMs
// is non-zero, only entries strictly newer than that timestamp are returned.
// A non-existent function id returns ErrLogsNotFound.
func (c *RuntimeClient) Logs(ctx context.Context, id string, sinceMs int64) ([]LogEntry, error) {
	endpoint := c.baseURL + "/logs/" + url.PathEscape(id)
	if sinceMs > 0 {
		endpoint += "?since=" + fmt.Sprintf("%d", sinceMs)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf(errCreateRequest, err)
	}
	c.setHeaders(req)
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrLogsNotFound
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("fetch logs: %d: %s", resp.StatusCode, string(body))
	}
	var result struct {
		Logs []LogEntry `json:"logs"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode logs: %w", err)
	}
	return result.Logs, nil
}

// ErrLogsNotFound is returned when the runtime has no record of the function
// id (either never deployed, or the runtime pod restarted and dropped it).
var ErrLogsNotFound = fmt.Errorf("function not found in runtime")

func (c *RuntimeClient) List(ctx context.Context) ([]map[string]interface{}, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.baseURL+"/scripts", nil)
	if err != nil {
		return nil, fmt.Errorf(errCreateRequest, err)
	}
	c.setHeaders(req)
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var result struct {
		Scripts []map[string]interface{} `json:"scripts"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("list scripts: decode response: %w", err)
	}
	return result.Scripts, nil
}
