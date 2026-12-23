package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/workflow/engine"
	"github.com/excalibase/provisioning-poc/internal/workflow/model"
)

const validWorkflow = "id: daily\nname: Daily report\ntasks:\n  - id: hello\n    type: log\n    message: hi\n"

// memoryWorkflows answers only for the project a record belongs to, as the store does.
type memoryWorkflows struct {
	WorkflowStore
	workflows  map[string]model.Workflow
	revisions  map[string][]model.Revision
	executions map[string]model.Execution
	tasks      map[string][]model.TaskRun
	attempts   []model.Attempt
	history    []model.HistoryEntry
	calls      []string
	failWith   error
}

func newMemoryWorkflows() *memoryWorkflows {
	return &memoryWorkflows{workflows: map[string]model.Workflow{}, revisions: map[string][]model.Revision{},
		executions: map[string]model.Execution{}, tasks: map[string][]model.TaskRun{}}
}

func (m *memoryWorkflows) CreateWorkflow(_ context.Context, wf model.Workflow, rev model.Revision) error {
	for _, existing := range m.workflows {
		if existing.ProjectID == wf.ProjectID && existing.Slug == wf.Slug {
			return model.ErrSlugTaken
		}
	}
	wf.CurrentRevision, rev.Number = 1, 1
	m.workflows[wf.ID] = wf
	m.revisions[wf.ID] = []model.Revision{rev}
	return m.failWith
}

func (m *memoryWorkflows) GetWorkflow(_ context.Context, projectID, id string) (model.Workflow, error) {
	wf, ok := m.workflows[id]
	if !ok || wf.ProjectID != projectID {
		return model.Workflow{}, model.ErrNotFound
	}
	return wf, m.failWith
}

func (m *memoryWorkflows) ListWorkflows(_ context.Context, projectID string) ([]model.Workflow, error) {
	out := []model.Workflow{}
	for _, wf := range m.workflows {
		if wf.ProjectID == projectID {
			out = append(out, wf)
		}
	}
	return out, m.failWith
}

func (m *memoryWorkflows) AddRevision(ctx context.Context, projectID, id string, rev model.Revision, name string) (int, error) {
	wf, err := m.GetWorkflow(ctx, projectID, id)
	if err != nil {
		return 0, err
	}
	wf.CurrentRevision++
	wf.Name, rev.Number = name, wf.CurrentRevision
	m.workflows[id] = wf
	m.revisions[id] = append(m.revisions[id], rev)
	return rev.Number, nil
}

func (m *memoryWorkflows) SetWorkflowEnabled(ctx context.Context, projectID, id string, enabled bool) error {
	wf, err := m.GetWorkflow(ctx, projectID, id)
	if err == nil {
		wf.Enabled = enabled
		m.workflows[id] = wf
		m.calls = append(m.calls, "enabled="+map[bool]string{true: "true", false: "false"}[enabled])
	}
	return err
}

func (m *memoryWorkflows) DeleteWorkflow(ctx context.Context, projectID, id string) error {
	if _, err := m.GetWorkflow(ctx, projectID, id); err != nil {
		return err
	}
	delete(m.workflows, id)
	m.calls = append(m.calls, "delete")
	return nil
}

func (m *memoryWorkflows) GetRevision(ctx context.Context, projectID, id string, number int) (model.Revision, error) {
	if _, err := m.GetWorkflow(ctx, projectID, id); err != nil {
		return model.Revision{}, err
	}
	if number < 1 || number > len(m.revisions[id]) {
		return model.Revision{}, model.ErrNotFound
	}
	return m.revisions[id][number-1], nil
}

func (m *memoryWorkflows) ListRevisions(ctx context.Context, projectID, id string) ([]model.Revision, error) {
	if _, err := m.GetWorkflow(ctx, projectID, id); err != nil {
		return nil, err
	}
	return m.revisions[id], nil
}

type memoryRunner struct {
	store   *memoryWorkflows
	started []engine.StartRequest
	killed  []string
	created bool
	err     error
}

func (r *memoryRunner) Start(_ context.Context, req engine.StartRequest) (model.Execution, bool, error) {
	r.started = append(r.started, req)
	return model.Execution{ID: "wfx_1", ProjectID: req.ProjectID, WorkflowID: req.WorkflowID, State: model.ExecutionRunning}, r.created, r.err
}

func (r *memoryRunner) Kill(_ context.Context, projectID, executionID, _ string) error {
	execution, ok := r.store.executions[executionID]
	if !ok || execution.ProjectID != projectID {
		return model.ErrNotFound
	}
	r.killed = append(r.killed, executionID)
	execution.State = model.ExecutionKilled
	r.store.executions[executionID] = execution
	r.store.calls = append(r.store.calls, "kill")
	return r.err
}

type workflowAPI struct {
	store  *memoryWorkflows
	runner *memoryRunner
	router chi.Router
}

func newWorkflowAPI() *workflowAPI {
	store := newMemoryWorkflows()
	runner := &memoryRunner{store: store, created: true}
	h := NewWorkflowHandler(store, runner, nil)
	router := chi.NewRouter()
	router.Route("/{projectId}", func(r chi.Router) {
		r.Get("/workflows/", h.List)
		r.Post("/workflows/validate", h.Validate)
		r.Post("/workflows/", h.Create)
		r.Get("/workflows/{workflowId}", h.Get)
		r.Put("/workflows/{workflowId}", h.Update)
		r.Delete("/workflows/{workflowId}", h.Delete)
		r.Post("/workflows/{workflowId}/enable", h.Enable)
		r.Post("/workflows/{workflowId}/disable", h.Disable)
		r.Get("/workflows/{workflowId}/revisions", h.ListRevisions)
		r.Get("/workflows/{workflowId}/revisions/{revision}", h.GetRevision)
		r.Post("/workflows/{workflowId}/executions", h.Start)
		r.Get("/workflow-executions/", h.ListExecutions)
		r.Get("/workflow-executions/{executionId}", h.GetExecution)
		r.Get("/workflow-executions/{executionId}/logs", h.Logs)
		r.Post("/workflow-executions/{executionId}/kill", h.Kill)
	})
	return &workflowAPI{store: store, runner: runner, router: router}
}

func (a *workflowAPI) call(method, path, body string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	req = req.WithContext(custommw.WithProjectAccess(req.Context(), &custommw.ProjectAccess{Member: &domain.OrgMember{Role: domain.OrgRoleDeveloper}}))
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, req)
	return w
}

func sourceBody(source string) string {
	body, _ := json.Marshal(map[string]string{"source": source})
	return string(body)
}

func decodeInto(t *testing.T, w *httptest.ResponseRecorder, out any) {
	t.Helper()
	if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
		t.Fatalf("decode %q: %v", w.Body.String(), err)
	}
}

func wantWorkflowStatus(t *testing.T, what string, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Errorf("%s = %d %s, want %d", what, w.Code, w.Body.String(), status)
	}
}

func (a *workflowAPI) create(t *testing.T, project string) string {
	t.Helper()
	w := a.call(http.MethodPost, "/"+project+"/workflows/", sourceBody(validWorkflow))
	if w.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", w.Code, w.Body.String())
	}
	var view struct{ ID, Slug string }
	decodeInto(t, w, &view)
	return view.ID
}

func TestWorkflowCreateSavesTheCompiledRevision(t *testing.T) {
	api := newWorkflowAPI()
	id := api.create(t, "pa")
	wf := api.store.workflows[id]
	if wf.Slug != "daily" || wf.Name != "Daily report" || !wf.Enabled || !strings.HasPrefix(id, "wf_") {
		t.Errorf("workflow = %+v", wf)
	}
	rev := api.store.revisions[id][0]
	if rev.SourceYAML != validWorkflow || !strings.Contains(string(rev.Compiled), `"hello"`) || len(rev.Checksum) != 64 {
		t.Errorf("revision = %+v", rev)
	}
	wantWorkflowStatus(t, "same id again", api.call(http.MethodPost, "/pa/workflows/", sourceBody(validWorkflow)), http.StatusConflict)
}

func TestWorkflowValidateNamesTheLineAndSavesNothing(t *testing.T) {
	api := newWorkflowAPI()
	ok := api.call(http.MethodPost, "/pa/workflows/validate", sourceBody(validWorkflow))
	wantWorkflowStatus(t, "valid", ok, http.StatusOK)
	var good struct {
		Valid bool `json:"valid"`
		Tasks []struct{ Key, Type string }
	}
	decodeInto(t, ok, &good)
	if !good.Valid || len(good.Tasks) != 1 || good.Tasks[0].Key != "hello" {
		t.Errorf("valid answer = %s", ok.Body.String())
	}
	bad := api.call(http.MethodPost, "/pa/workflows/validate", sourceBody("id: daily\ntasks:\n  - id: a\n    type: shell\n"))
	wantWorkflowStatus(t, "unknown step", bad, http.StatusOK)
	var answer struct {
		Valid    bool `json:"valid"`
		Problems []struct {
			Line    int
			Message string
		} `json:"problems"`
	}
	decodeInto(t, bad, &answer)
	if answer.Valid || len(answer.Problems) == 0 || answer.Problems[0].Line == 0 {
		t.Errorf("invalid answer = %s", bad.Body.String())
	}
	created := api.call(http.MethodPost, "/pa/workflows/", sourceBody("id: daily\ntasks: []\n"))
	wantWorkflowStatus(t, "create invalid", created, http.StatusBadRequest)
	if len(api.store.workflows) != 0 {
		t.Errorf("stored %d workflows", len(api.store.workflows))
	}
}

func TestWorkflowSourceBodyIsChecked(t *testing.T) {
	api := newWorkflowAPI()
	for name, body := range map[string]string{"not json": "{", "no source": "{}"} {
		wantWorkflowStatus(t, name, api.call(http.MethodPost, "/pa/workflows/", body), http.StatusBadRequest)
	}
}

func TestWorkflowUpdateAddsARevisionAndKeepsItsID(t *testing.T) {
	api := newWorkflowAPI()
	id := api.create(t, "pa")
	changed := strings.Replace(validWorkflow, "Daily report", "Renamed", 1)
	wantWorkflowStatus(t, "update", api.call(http.MethodPut, "/pa/workflows/"+id, sourceBody(changed)), http.StatusOK)
	if api.store.workflows[id].Name != "Renamed" || len(api.store.revisions[id]) != 2 {
		t.Errorf("after update: %+v", api.store.workflows[id])
	}
	other := strings.Replace(validWorkflow, "id: daily", "id: nightly", 1)
	wantWorkflowStatus(t, "another id", api.call(http.MethodPut, "/pa/workflows/"+id, sourceBody(other)), http.StatusBadRequest)

	got := api.call(http.MethodGet, "/pa/workflows/"+id, "")
	var view struct {
		Source          string
		CurrentRevision int
	}
	decodeInto(t, got, &view)
	if view.Source != changed || view.CurrentRevision != 2 {
		t.Errorf("get = %s", got.Body.String())
	}
	revisions := api.call(http.MethodGet, "/pa/workflows/"+id+"/revisions", "")
	wantWorkflowStatus(t, "revisions", revisions, http.StatusOK)
	first := api.call(http.MethodGet, "/pa/workflows/"+id+"/revisions/1", "")
	if !strings.Contains(first.Body.String(), "Daily report") {
		t.Errorf("revision 1 = %s", first.Body.String())
	}
	wantWorkflowStatus(t, "revision text", api.call(http.MethodGet, "/pa/workflows/"+id+"/revisions/x", ""), http.StatusNotFound)
}

func TestWorkflowOfAnotherProjectIs404Everywhere(t *testing.T) {
	api := newWorkflowAPI()
	id := api.create(t, "pa")
	for name, w := range map[string]*httptest.ResponseRecorder{
		"get":       api.call(http.MethodGet, "/pb/workflows/"+id, ""),
		"update":    api.call(http.MethodPut, "/pb/workflows/"+id, sourceBody(validWorkflow)),
		"delete":    api.call(http.MethodDelete, "/pb/workflows/"+id, ""),
		"disable":   api.call(http.MethodPost, "/pb/workflows/"+id+"/disable", ""),
		"revisions": api.call(http.MethodGet, "/pb/workflows/"+id+"/revisions", ""),
		"revision":  api.call(http.MethodGet, "/pb/workflows/"+id+"/revisions/1", ""),
	} {
		wantWorkflowStatus(t, name, w, http.StatusNotFound)
	}
	if wf := api.store.workflows[id]; !wf.Enabled || len(api.store.revisions[id]) != 1 {
		t.Errorf("changed by another project: %+v", wf)
	}
}

func TestWorkflowEnableAndDisable(t *testing.T) {
	api := newWorkflowAPI()
	id := api.create(t, "pa")
	wantWorkflowStatus(t, "disable", api.call(http.MethodPost, "/pa/workflows/"+id+"/disable", ""), http.StatusOK)
	if api.store.workflows[id].Enabled {
		t.Error("still enabled")
	}
	wantWorkflowStatus(t, "enable", api.call(http.MethodPost, "/pa/workflows/"+id+"/enable", ""), http.StatusOK)
	if !api.store.workflows[id].Enabled {
		t.Error("still disabled")
	}
}

// No new run may start while the old ones are being ended, so disable comes first.
func TestWorkflowDeleteDisablesThenKillsThenDeletes(t *testing.T) {
	api := newWorkflowAPI()
	id := api.create(t, "pa")
	api.store.executions["wfx_live"] = model.Execution{ID: "wfx_live", ProjectID: "pa", WorkflowID: id, State: model.ExecutionRunning}
	api.store.executions["wfx_done"] = model.Execution{ID: "wfx_done", ProjectID: "pa", WorkflowID: id, State: model.ExecutionSuccess}
	wantWorkflowStatus(t, "delete", api.call(http.MethodDelete, "/pa/workflows/"+id, ""), http.StatusOK)
	if want := []string{"enabled=false", "kill", "delete"}; !slices.Equal(api.store.calls, want) {
		t.Errorf("calls = %v, want %v", api.store.calls, want)
	}
	if !slices.Equal(api.runner.killed, []string{"wfx_live"}) {
		t.Errorf("killed = %v", api.runner.killed)
	}
}

func TestWorkflowDeleteStopsWhenARunCannotBeEnded(t *testing.T) {
	api := newWorkflowAPI()
	id := api.create(t, "pa")
	api.store.executions["wfx_live"] = model.Execution{ID: "wfx_live", ProjectID: "pa", WorkflowID: id, State: model.ExecutionRunning}
	api.runner.err = errors.New("database gone")
	wantWorkflowStatus(t, "delete", api.call(http.MethodDelete, "/pa/workflows/"+id, ""), http.StatusInternalServerError)
	if _, kept := api.store.workflows[id]; !kept {
		t.Error("deleted although a run could not be ended")
	}
}

func TestWorkflowStoreFailureIsOpaque(t *testing.T) {
	api := newWorkflowAPI()
	api.store.failWith = errors.New("pq: secret detail")
	w := api.call(http.MethodGet, "/pa/workflows/", "")
	wantWorkflowStatus(t, "list", w, http.StatusInternalServerError)
	if strings.Contains(w.Body.String(), "secret detail") {
		t.Errorf("leaked: %s", w.Body.String())
	}
}

func TestWorkflowsWithoutAStoreAnswer503(t *testing.T) {
	h := NewWorkflowHandler(nil, nil, nil)
	router := chi.NewRouter()
	router.Get("/{projectId}/workflows/", h.List)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/pa/workflows/", nil))
	wantWorkflowStatus(t, "list", w, http.StatusServiceUnavailable)
}

func TestWorkflowsOfAProjectContainerAre404(t *testing.T) {
	api := newWorkflowAPI()
	wantWorkflowStatus(t, "container id", api.call(http.MethodGet, "/prj-abcdefghijkl/workflows/", ""), http.StatusNotFound)
}

// The run view draws the graph of the revision a run used.
func TestWorkflowRevisionCarriesItsDefinition(t *testing.T) {
	api := newWorkflowAPI()
	id := api.create(t, "pa")
	res := api.call(http.MethodGet, "/pa/workflows/"+id+"/revisions/1", "")
	wantWorkflowStatus(t, "revision", res, http.StatusOK)
	if !strings.Contains(res.Body.String(), `"definition":{`) {
		t.Errorf("revision = %s", res.Body.String())
	}
	list := api.call(http.MethodGet, "/pa/workflows/"+id+"/revisions", "")
	if strings.Contains(list.Body.String(), `"definition"`) {
		t.Errorf("the list carries definitions: %s", list.Body.String())
	}
}
