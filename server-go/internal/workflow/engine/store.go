// Package engine runs workflows: it starts them, claims their tasks, runs the
// steps and applies what the planner decides. All state is in the Store, so any
// number of replicas can run one engine each.
package engine

import (
	"context"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
)

// Store is the run state the engine needs. Every change to a run's tasks goes
// through Decide, which holds the run's row lock.
type Store interface {
	GetWorkflow(ctx context.Context, projectID, id string) (model.Workflow, error)
	GetRevision(ctx context.Context, projectID, workflowID string, number int) (model.Revision, error)
	StartExecution(ctx context.Context, n model.NewExecution,
		admit func(active []model.ActiveExecution) model.Admission) (model.Execution, bool, error)
	PromoteQueued(ctx context.Context, projectID, workflowID string, pick func(active []model.ActiveExecution) []string) error
	ClaimTasks(ctx context.Context, r model.ClaimRequest) ([]model.Claim, error)
	Heartbeat(ctx context.Context, projectID, taskRunID, leaseToken string, lease time.Duration) error
	Decide(ctx context.Context, projectID, executionID string, fn func(model.Snapshot) (model.Changes, error)) error
	ExpiredLeases(ctx context.Context, now time.Time, limit int) ([]model.TaskRef, error)
	OverdueExecutions(ctx context.Context, now time.Time, limit int) ([]model.ExecutionRef, error)
	// RestartExecution reopens an ended run in one transaction, under its
	// workflow's and its own lock; fn also sees the runs not yet ended. It
	// answers ErrRestartLimit after model.MaxRestarts.
	RestartExecution(ctx context.Context, projectID, executionID string,
		fn func(model.Snapshot, []model.ActiveExecution) (model.Restart, error)) error
	QueuedWorkflows(ctx context.Context, limit int) ([]model.ExecutionRef, error)
}

// SecretSource reads a project's secrets; *edgefn.SecretsStore is one.
type SecretSource interface {
	GetAll(projectID string) (map[string]string, error)
}

// Gate says whether a project may be served now; *orgguard.Guard is one.
type Gate interface {
	CheckRunning(ctx context.Context, projectID string) (bool, error)
}
