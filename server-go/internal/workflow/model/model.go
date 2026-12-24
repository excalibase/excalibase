// Package model holds the workflow records shared by the store, the engine and
// the API.
package model

import (
	"encoding/json"
	"errors"
	"time"
)

// ExecutionState is where one run of a workflow stands.
type ExecutionState string

// Execution states.
const (
	ExecutionQueued  ExecutionState = "QUEUED"
	ExecutionRunning ExecutionState = "RUNNING"
	ExecutionPaused  ExecutionState = "PAUSED"
	ExecutionKilling ExecutionState = "KILLING"
	ExecutionSuccess ExecutionState = "SUCCESS"
	ExecutionWarning ExecutionState = "WARNING"
	ExecutionFailed  ExecutionState = "FAILED"
	ExecutionKilled  ExecutionState = "KILLED"
)

// Terminal reports whether an execution in this state is over.
func (s ExecutionState) Terminal() bool {
	switch s {
	case ExecutionSuccess, ExecutionWarning, ExecutionFailed, ExecutionKilled:
		return true
	default:
		return false
	}
}

// TaskState is where one task of an execution stands.
type TaskState string

// Task states.
const (
	TaskWaiting  TaskState = "WAITING"
	TaskDormant  TaskState = "DORMANT"
	TaskQueued   TaskState = "QUEUED"
	TaskRunning  TaskState = "RUNNING"
	TaskPaused   TaskState = "PAUSED"
	TaskSuccess  TaskState = "SUCCESS"
	TaskWarning  TaskState = "WARNING"
	TaskFailed   TaskState = "FAILED"
	TaskTimedOut TaskState = "TIMED_OUT"
	TaskKilled   TaskState = "KILLED"
	TaskSkipped  TaskState = "SKIPPED"
)

// Terminal reports whether a task in this state is over.
func (s TaskState) Terminal() bool {
	switch s {
	case TaskSuccess, TaskWarning, TaskFailed, TaskTimedOut, TaskKilled, TaskSkipped:
		return true
	default:
		return false
	}
}

// Attempt states.
const (
	AttemptRunning  = "RUNNING"
	AttemptSuccess  = "SUCCESS"
	AttemptFailed   = "FAILED"
	AttemptTimedOut = "TIMED_OUT"
	AttemptKilled   = "KILLED"
	AttemptLost     = "LOST"
)

// Why a task is in its state.
const (
	ReasonRunIfFalse      = "run_if_false"
	ReasonBranchNotTaken  = "branch_not_taken"
	ReasonUpstreamFailed  = "upstream_failed"
	ReasonKilledBeforeRun = "killed_before_start"
	// ReasonNotNeeded marks an error handler of a run with no failure.
	ReasonNotNeeded = "not_needed"
	ReasonSleeping  = "sleeping"
)

// ActorSystem is who the history names when no user asked for a change.
const ActorSystem = "system"

var (
	// ErrNotFound also answers for another project's id.
	ErrNotFound = errors.New("workflow object not found")
	// ErrLeaseLost means the task is no longer held by this lease.
	ErrLeaseLost = errors.New("workflow task lease lost")
	// ErrSlugTaken means the project already has a workflow with this id.
	ErrSlugTaken = errors.New("workflow id already used in this project")
	// ErrConcurrencyLimit means the workflow admits no further run now.
	ErrConcurrencyLimit = errors.New("workflow is at its concurrency limit")
)

// Workflow is a named workflow of one project.
type Workflow struct {
	ID, ProjectID, Slug, Name string
	CurrentRevision           int
	Enabled                   bool
	CreatedBy                 string
	CreatedAt, UpdatedAt      time.Time
}

// Revision is one immutable version of a workflow's definition.
type Revision struct {
	ProjectID, WorkflowID string
	Number                int
	SourceYAML            string
	Compiled              json.RawMessage
	Checksum, CreatedBy   string
	CreatedAt             time.Time
}

// Execution is one run of a workflow, pinned to a revision.
type Execution struct {
	ID, ProjectID, WorkflowID string
	Revision                  int
	State                     ExecutionState
	TriggerKind, TriggerKey   string
	TriggerPayload, Inputs    json.RawMessage
	IdempotencyKey            string
	DeadlineAt                *time.Time
	StartedBy, ErrorSummary   string
	CreatedAt                 time.Time
	StartedAt, EndedAt        *time.Time
}

// TaskRun is one task of an execution. It is also the queue entry.
type TaskRun struct {
	ID, ProjectID, ExecutionID, Key, Type string
	ErrorHandler                          bool
	Iteration                             int
	State                                 TaskState
	Reason                                string
	Attempts, MaxAttempts, TimeoutSeconds int
	AllowFailure                          bool
	AvailableAt                           time.Time
	LeaseToken                            string
	LeaseExpiresAt                        *time.Time
	Outputs                               json.RawMessage
	Error                                 string
	CreatedAt                             time.Time
	StartedAt, EndedAt                    *time.Time
}

// Attempt is one try of a task run.
type Attempt struct {
	TaskRunID             string
	Number                int
	State, Error, LogTail string
	StartedAt             time.Time
	EndedAt               *time.Time
}

// HistoryEntry is one state change of an execution or of one of its tasks.
type HistoryEntry struct {
	ID                      int64
	TaskRunID               string
	AttemptNo               int
	From, To, Reason, Actor string
	At                      time.Time
}

// Snapshot is one execution and all its task runs, read under the execution's row lock.
type Snapshot struct {
	Execution Execution
	Revision  Revision
	Tasks     []TaskRun
}

// Changes is what a decision writes; the store applies all of it in the same transaction.
type Changes struct {
	// ExecutionState "" leaves it unchanged; a terminal state sets the end time.
	ExecutionState ExecutionState
	ExecutionError string
	Tasks          []TaskChange
	// Actor is ActorSystem or a user id; it goes into the history.
	Actor string
}

// TaskChange is one task's part of a decision. Any change away from RUNNING
// clears the lease, and a terminal state sets the end time.
type TaskChange struct {
	ID string
	// State "" leaves the state and reason unchanged.
	State   TaskState
	Reason  string
	Error   string
	Outputs json.RawMessage // nil = unchanged
	// AvailableAt moves a QUEUED row into the future (retry backoff, sleep).
	AvailableAt *time.Time
	// RefundAttempt marks a claim that was not a try (a sleep going to wait).
	RefundAttempt bool
	// AttemptState closes the running attempt row, if one is open.
	AttemptState, AttemptError, LogTail string
	// LeaseToken, where set, is the claim the change comes from: the store
	// refuses it with ErrLeaseLost once the task is leased to somebody else.
	LeaseToken string
}

// NewExecution is an execution to insert. Every id is filled by the caller.
type NewExecution struct {
	Execution Execution
	Tasks     []TaskRun
}

// ActiveExecution is a run of a workflow that has not ended.
type ActiveExecution struct {
	ID        string
	State     ExecutionState
	CreatedAt time.Time
}

// Admission is the concurrency decision for a new execution. Reject writes
// nothing and answers ErrConcurrencyLimit.
type Admission struct {
	Reject, Queue bool
	CancelIDs     []string
}

// ClaimRequest asks for due tasks.
type ClaimRequest struct {
	Now               time.Time
	Limit, PerProject int
	Lease             time.Duration
	SkipProjects      []string
}

// Claim is a task handed to a worker; Task carries the new lease token and attempt number.
type Claim struct {
	Task        TaskRun
	PriorReason string
}

// TaskRef names one task run.
type TaskRef struct{ ProjectID, ExecutionID, TaskRunID string }

// ExecutionRef names one execution of a workflow.
type ExecutionRef struct{ ProjectID, WorkflowID, ID string }

// ExecutionFilter narrows a list of executions. Zero values do not filter.
type ExecutionFilter struct {
	WorkflowID   string
	State        ExecutionState
	TriggerKind  string
	Since, Until time.Time
	Limit        int
}
