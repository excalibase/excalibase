package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
)

// fakeStore keeps runs in memory with the rules the SQL store has to keep: one
// lock per store, claims that lease, changes that apply whole or not at all.
type fakeStore struct {
	mu        sync.Mutex
	now       func() time.Time
	workflows map[string]model.Workflow
	revisions map[string]model.Revision
	execs     map[string]*model.Execution
	tasks     map[string][]model.TaskRun
	attempts  map[string][]model.Attempt
	history   []string
	logs      []string
	nextToken int
	restarts  map[string]int
}

func newFakeStore(now func() time.Time) *fakeStore {
	return &fakeStore{now: now, restarts: map[string]int{}, workflows: map[string]model.Workflow{}, revisions: map[string]model.Revision{},
		execs: map[string]*model.Execution{}, tasks: map[string][]model.TaskRun{}, attempts: map[string][]model.Attempt{}}
}

func revKey(workflowID string, n int) string { return fmt.Sprintf("%s/%d", workflowID, n) }

func (f *fakeStore) save(projectID, id string, compiled []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.workflows[id] = model.Workflow{ID: id, ProjectID: projectID, Enabled: true, CurrentRevision: 1}
	f.revisions[revKey(id, 1)] = model.Revision{ProjectID: projectID, WorkflowID: id, Number: 1, Compiled: compiled}
}

func (f *fakeStore) GetWorkflow(_ context.Context, projectID, id string) (model.Workflow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	wf, ok := f.workflows[id]
	if !ok || wf.ProjectID != projectID {
		return model.Workflow{}, model.ErrNotFound
	}
	return wf, nil
}

func (f *fakeStore) GetRevision(_ context.Context, projectID, workflowID string, n int) (model.Revision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rev, ok := f.revisions[revKey(workflowID, n)]
	if !ok || rev.ProjectID != projectID {
		return model.Revision{}, model.ErrNotFound
	}
	return rev, nil
}

func (f *fakeStore) active(workflowID string) []model.ActiveExecution {
	var out []model.ActiveExecution
	for _, e := range f.execs {
		if e.WorkflowID == workflowID && !e.State.Terminal() {
			out = append(out, model.ActiveExecution{ID: e.ID, State: e.State, CreatedAt: e.CreatedAt})
		}
	}
	slices.SortFunc(out, func(a, b model.ActiveExecution) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out
}

func (f *fakeStore) StartExecution(_ context.Context, n model.NewExecution,
	admit func([]model.ActiveExecution) model.Admission,
) (model.Execution, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	exec := n.Execution
	for _, e := range f.execs {
		if exec.IdempotencyKey != "" && e.WorkflowID == exec.WorkflowID && e.IdempotencyKey == exec.IdempotencyKey {
			return *e, false, nil
		}
	}
	admission := admit(f.active(exec.WorkflowID))
	if admission.Reject {
		return model.Execution{}, false, model.ErrConcurrencyLimit
	}
	if admission.Queue {
		exec.State = model.ExecutionQueued
	}
	f.execs[exec.ID] = &exec
	f.tasks[exec.ID] = slices.Clone(n.Tasks)
	return exec, true, nil
}

func (f *fakeStore) PromoteQueued(_ context.Context, _, workflowID string, pick func([]model.ActiveExecution) []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range pick(f.active(workflowID)) {
		f.execs[id].State = model.ExecutionRunning
	}
	return nil
}

func (f *fakeStore) ClaimTasks(_ context.Context, r model.ClaimRequest) ([]model.Claim, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []model.Claim
	perProject := map[string]int{}
	ids := make([]string, 0, len(f.tasks))
	for id := range f.tasks {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if f.execs[id].State != model.ExecutionRunning {
			continue
		}
		for i := range f.tasks[id] {
			t := &f.tasks[id][i]
			if t.State != "QUEUED" || t.AvailableAt.After(r.Now) || len(out) >= r.Limit || perProject[t.ProjectID] >= r.PerProject {
				continue
			}
			perProject[t.ProjectID]++
			prior := t.Reason
			f.nextToken++
			expires := r.Now.Add(r.Lease)
			t.State, t.Reason, t.Attempts = "RUNNING", "", t.Attempts+1
			t.LeaseToken, t.LeaseExpiresAt = fmt.Sprintf("lease-%d", f.nextToken), &expires
			f.attempts[t.ID] = append(f.attempts[t.ID], model.Attempt{TaskRunID: t.ID, Number: t.Attempts, State: "RUNNING"})
			out = append(out, model.Claim{Task: *t, PriorReason: prior})
		}
	}
	return out, nil
}

func (f *fakeStore) Heartbeat(_ context.Context, _, taskRunID, token string, lease time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, tasks := range f.tasks {
		for i := range tasks {
			if tasks[i].ID == taskRunID && tasks[i].State == "RUNNING" && tasks[i].LeaseToken == token {
				expires := f.now().Add(lease)
				tasks[i].LeaseExpiresAt = &expires
				return nil
			}
		}
	}
	return model.ErrLeaseLost
}

func (f *fakeStore) Decide(_ context.Context, projectID, executionID string, fn func(model.Snapshot) (model.Changes, error)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	exec, ok := f.execs[executionID]
	if !ok || exec.ProjectID != projectID {
		return model.ErrNotFound
	}
	ch, err := fn(model.Snapshot{Execution: *exec, Revision: f.revisions[revKey(exec.WorkflowID, exec.Revision)],
		Tasks: slices.Clone(f.tasks[executionID])})
	if err != nil {
		return err
	}
	for _, c := range ch.Tasks {
		f.applyTask(executionID, c)
	}
	if ch.ExecutionState != "" {
		exec.State = ch.ExecutionState
		f.history = append(f.history, "run "+string(ch.ExecutionState)+" by "+ch.Actor)
		if ch.ExecutionState.Terminal() {
			at := f.now()
			exec.EndedAt = &at
		}
	}
	if ch.ExecutionError != "" {
		exec.ErrorSummary = ch.ExecutionError
	}
	return nil
}

func (f *fakeStore) applyTask(executionID string, c model.TaskChange) {
	for i := range f.tasks[executionID] {
		t := &f.tasks[executionID][i]
		if t.ID != c.ID {
			continue
		}
		t.State, t.Reason, t.Error = c.State, c.Reason, c.Error
		if c.Outputs != nil {
			t.Outputs = c.Outputs
		}
		if c.AvailableAt != nil {
			t.AvailableAt = *c.AvailableAt
		}
		if c.State != "RUNNING" {
			t.LeaseToken, t.LeaseExpiresAt = "", nil
		}
		switch c.State {
		case "SUCCESS", "WARNING", "FAILED", "TIMED_OUT", "KILLED", "SKIPPED":
			at := f.now()
			t.EndedAt = &at
		}
		tries := f.attempts[t.ID]
		if c.RefundAttempt {
			t.Attempts--
			f.attempts[t.ID] = tries[:len(tries)-1]
		} else if c.AttemptState != "" && len(tries) > 0 && tries[len(tries)-1].State == "RUNNING" {
			last := &tries[len(tries)-1]
			last.State, last.Error, last.LogTail = c.AttemptState, c.AttemptError, c.LogTail
		}
		f.history = append(f.history, t.Key+" "+string(c.State)+" "+c.Reason+" "+c.Error)
	}
}

func (f *fakeStore) ExpiredLeases(_ context.Context, now time.Time, _ int) ([]model.TaskRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []model.TaskRef
	for id, tasks := range f.tasks {
		for _, t := range tasks {
			if t.State == "RUNNING" && t.LeaseExpiresAt.Before(now) {
				out = append(out, model.TaskRef{ProjectID: t.ProjectID, ExecutionID: id, TaskRunID: t.ID})
			}
		}
	}
	return out, nil
}

func (f *fakeStore) OverdueExecutions(_ context.Context, now time.Time, _ int) ([]model.ExecutionRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []model.ExecutionRef
	for _, e := range f.execs {
		if !e.State.Terminal() && e.State != model.ExecutionKilling && e.DeadlineAt != nil && e.DeadlineAt.Before(now) {
			out = append(out, model.ExecutionRef{ProjectID: e.ProjectID, WorkflowID: e.WorkflowID, ID: e.ID})
		}
	}
	return out, nil
}

func (f *fakeStore) QueuedWorkflows(context.Context, int) ([]model.ExecutionRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []model.ExecutionRef
	for _, e := range f.execs {
		if e.State == model.ExecutionQueued {
			out = append(out, model.ExecutionRef{ProjectID: e.ProjectID, WorkflowID: e.WorkflowID, ID: e.ID})
		}
	}
	return out, nil
}

// dump is everything stored, as text.
func (f *fakeStore) dump() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	encoded, err := json.Marshal(map[string]any{"execs": f.execs, "tasks": f.tasks, "attempts": f.attempts, "history": f.history})
	if err != nil {
		panic(err)
	}
	// Byte columns are base64 in this encoding: add them as text.
	out := string(encoded)
	for _, tasks := range f.tasks {
		for _, t := range tasks {
			out += string(t.Outputs)
		}
	}
	for _, e := range f.execs {
		out += string(e.Inputs) + string(e.TriggerPayload)
	}
	return out
}

func (f *fakeStore) RestartExecution(_ context.Context, projectID, executionID string,
	fn func(model.Snapshot, []model.ActiveExecution) (model.Restart, error),
) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	exec, ok := f.execs[executionID]
	if !ok || exec.ProjectID != projectID {
		return model.ErrNotFound
	}
	if f.restarts[executionID] >= model.MaxRestarts {
		return model.ErrRestartLimit
	}
	restart, err := fn(model.Snapshot{Execution: *exec, Revision: f.revisions[revKey(exec.WorkflowID, exec.Revision)],
		Tasks: slices.Clone(f.tasks[executionID])}, f.active(exec.WorkflowID))
	if err != nil {
		return err
	}
	f.restarts[executionID]++
	exec.State, exec.EndedAt, exec.ErrorSummary, exec.DeadlineAt = restart.State, nil, "", restart.DeadlineAt
	for _, task := range restart.Tasks {
		for i := range f.tasks[executionID] {
			t := &f.tasks[executionID][i]
			if t.ID == task.ID {
				t.State, t.Reason, t.Error, t.Outputs, t.EndedAt = task.State, "", "", nil, nil
				t.MaxAttempts, t.AvailableAt = t.Attempts+task.Tries, f.now()
			}
		}
	}
	f.history = append(f.history, "run restarted by "+restart.Actor)
	return nil
}
