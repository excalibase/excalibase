// Package importrun runs a table import apart from the request that asked for it (EXC-1179): a proxy in front of the
// platform cuts a long request, so the import is recorded, runs on, and is read back by id.
package importrun

import (
	"context"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/tableimport"
)

// Status is where an import stands.
type Status string

const (
	Running   Status = "RUNNING"
	Completed Status = "COMPLETED"
	Failed    Status = "FAILED"
	// Unknown is an interrupted import whose transaction the project's database can no longer answer for.
	Unknown Status = "UNKNOWN"
)

// Run is one import. TxID is the project database's transaction that loads the rows: it says, after a restart,
// whether they were saved.
type Run struct {
	ID          string                 `json:"id"`
	ProjectID   string                 `json:"projectId"`
	Status      Status                 `json:"status"`
	Schema      string                 `json:"schema"`
	Table       string                 `json:"table"`
	Mode        string                 `json:"mode"`
	Rows        int                    `json:"rows,omitempty"`
	Error       string                 `json:"error,omitempty"`
	ErrorStatus int                    `json:"errorStatus,omitempty"`
	RowErrors   []tableimport.RowError `json:"rowErrors,omitempty"`
	TxID        string                 `json:"txId,omitempty"`
	// Accepted is set on a run whose caller was answered 202 and left it to go on.
	Accepted bool `json:"accepted,omitempty"`
	// Checking is set on a run whose answer was lost and whose outcome the database could not say yet: its rows may
	// already be saved.
	Checking bool `json:"checking,omitempty"`
	// UserID and ClientIP are who asked, for the audit entry written when the outcome is known later.
	UserID      string          `json:"userId,omitempty"`
	ClientIP    string          `json:"clientIp,omitempty"`
	StartedAt   *domain.UTCTime `json:"startedAt,omitempty"`
	HeartbeatAt *domain.UTCTime `json:"heartbeatAt,omitempty"`
	FinishedAt  *domain.UTCTime `json:"finishedAt,omitempty"`
}

// Public is the run as a caller reads it.
func (r Run) Public() Run {
	r.TxID, r.HeartbeatAt, r.UserID, r.ClientIP = "", nil, "", ""
	return r
}

func stamp(at time.Time) *domain.UTCTime { return &domain.UTCTime{Time: at.UTC()} }

// Store keeps runs in the platform database, where every replica sees them.
type Store interface {
	Insert(ctx context.Context, run Run) error
	// Get is one run of the project, or nil.
	Get(ctx context.Context, projectID, id string) (*Run, error)
	// Recent is the project's newest runs, newest first.
	Recent(ctx context.Context, projectID string, limit int) ([]Run, error)
	// Running is every RUNNING run of every project.
	Running(ctx context.Context) ([]Run, error)
	// SetTx records the loading transaction; false means the run is no longer RUNNING.
	SetTx(ctx context.Context, projectID, id, txID string) (bool, error)
	// MarkAccepted sets Accepted on a RUNNING run; false means it is no longer RUNNING.
	MarkAccepted(ctx context.Context, projectID, id string) (bool, error)
	// MarkChecking sets Accepted and Checking on a RUNNING run; false means it is no longer RUNNING.
	MarkChecking(ctx context.Context, projectID, id string) (bool, error)
	// Unsettled reports a RUNNING run into the table, however old.
	Unsettled(ctx context.Context, projectID, schema, table string) (bool, error)
	// Heartbeat marks a RUNNING run alive; false means it is no longer RUNNING.
	Heartbeat(ctx context.Context, projectID, id string, at time.Time) (bool, error)
	// Settle writes the final run over a RUNNING one that still holds the same TxID; false writes nothing.
	Settle(ctx context.Context, run Run) (bool, error)
}

// Failure is what a caller is told about an error. Known is a refusal that itself says nothing was saved.
type Failure struct {
	Status    int
	Message   string
	RowErrors []tableimport.RowError
	Known     bool
}

// Probe reads the project's database for a run whose own answer was lost.
type Probe interface {
	// Exists is false for a project that is gone.
	Exists(projectID string) (bool, error)
	// TxStatus is what pg_xact_status says: committed, aborted, in progress, or "" when it no longer knows.
	TxStatus(ctx context.Context, projectID, txID string) (string, error)
	// EndSessions ends the database sessions named tag.
	EndSessions(ctx context.Context, projectID, tag string) error
}

const (
	txCommitted  = "committed"
	txAborted    = "aborted"
	txInProgress = "in progress"
)

// Sentences a customer reads about a run that was interrupted.
const (
	nothingImported = "The import was interrupted. Nothing was imported. Run it again."
	outcomeUnknown  = "The import was interrupted and we could not confirm whether the rows were saved. Check the table before running it again."
	stoppedUnsaved  = "The import was stopped before it finished. Nothing was imported. Run it again."
	droppedUnsaved  = "The connection was closed before the import was accepted, so it was stopped. Nothing was imported."
	projectGone     = "The project no longer exists."
)

const tagPrefix = "excalibase-import:"
