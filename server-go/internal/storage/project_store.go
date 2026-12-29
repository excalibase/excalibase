package storage

import (
	"context"
	"errors"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ErrContainerNotFound is a project container that does not exist (or is gone).
var ErrContainerNotFound = errors.New("project container not found")

// ErrReplicaSourceInvalid refuses a read replica whose source does not exist, is another org's, is itself a
// replica, or is not running.
var ErrReplicaSourceInvalid = errors.New("a read replica must stream from a running primary of its own organisation")

// ErrReplicaSharesContainer refuses mixing a read replica and a primary in one container: a replica's container holds no project slot.
var ErrReplicaSharesContainer = errors.New("a read replica and a primary database cannot share a container")

// ErrContainerNotEmpty is a delete of a container that still holds a database, app or site.
var ErrContainerNotEmpty = errors.New("project container still holds services")

// ErrContainerHasBackups is a delete of a container that service backups still belong to. A backup
// record points at stored objects only the backup path may purge, so deleting the container would
// leave them unreachable; they go through their own retention and delete first.
var ErrContainerHasBackups = errors.New("project container still has service backups")

// BackupChoice is what a container delete does with the service backups the container holds,
// the way a database delete asks whether to keep a final snapshot. The zero value keeps them.
type BackupChoice int

const (
	// KeepBackups moves them into the retained table, held for RetainedServiceBackupPeriod before the purge removes them.
	KeepBackups BackupChoice = iota
	// DeleteBackups moves them into the retained table already due, so the purge removes the records and
	// their stored objects on its next pass; deleting the rows outright would orphan the objects.
	DeleteBackups
)

// RetainedServiceBackupPeriod is how long a deleted container's kept service backups are held before the purge
// removes them. They are listed read-only (RetainedServiceBackupReader) and nothing restores them yet. A database removed
// with its backups kept is dumped straight into this table (HeldServiceBackupWriter,).
// 13 days, with the 7-day wait, keeps a deleted project inside the 20-day rule (owner decision 2026-12-22).
const RetainedServiceBackupPeriod = 13 * 24 * time.Hour

// ErrContainerExists is a container whose id or legacy id is already taken.
var ErrContainerExists = errors.New("project container already exists")

// ErrV2WriteOutsideTransaction refuses a container write made without the
// transaction that tells the mirror triggers to stand aside: SET LOCAL does
// nothing outside one, so such a write would be mirrored twice (EXC-764 R2).
var ErrV2WriteOutsideTransaction = errors.New("a project container write needs a v2 writer transaction")

// ContainerFinder reads one container; ErrContainerNotFound when there is none.
type ContainerFinder interface {
	FindProject(ctx context.Context, id string) (*domain.Project, error)
}

// ProjectReader reads project containers.
type ProjectReader interface {
	ContainerFinder
	// ProjectForDatabase is the container that holds the database, however it is spelled.
	ProjectForDatabase(ctx context.Context, databaseID string) (*domain.Project, error)
	ProjectsOfOrg(ctx context.Context, orgID string) ([]domain.Project, error)
	// DatabasesInProject counts the databases (rows of database_instances) a container holds.
	DatabasesInProject(ctx context.Context, projectID string) (int, error)
}

// DatabaseHome is where a database lives: the container that holds it and that container's org.
type DatabaseHome struct{ ContainerID, OrgID string }

// DatabaseHomeReader reads the home of every database at once, so a list decided by the container of each item
// reads once for the request.
type DatabaseHomeReader interface {
	DatabaseHomes(ctx context.Context) (map[string]DatabaseHome, error)
}

// ProjectWriter writes containers and the database rows that point at them.
// The database row is always written before the container, which is the lock
// order the mirror triggers of the previous binary use too.
type ProjectWriter interface {
	// CreateProject stores the container; an empty ID is minted and filled in.
	CreateProject(ctx context.Context, project *domain.Project) error
	// CreateProjectWithinLimit is CreateProject that takes one of the org's
	// project slots first: ErrOrgProjectLimitReached when none is free, and a
	// maxProjects of zero or less is unlimited. The count and the insert happen
	// under the org lock, so two creates cannot both take the last slot.
	CreateProjectWithinLimit(ctx context.Context, project *domain.Project, maxProjects int) error
	UpdateProject(ctx context.Context, project *domain.Project) error
	DeleteProject(ctx context.Context, id string) error
	// DeleteEmptyProject is DeleteProject that refuses, with ErrContainerNotEmpty, a container holding a
	// database, app or site. The container row is locked first, and the container's service backups are
	// kept or deleted as the choice says in the same transaction, so a backup can never block the delete.
	DeleteEmptyProject(ctx context.Context, id string, choice BackupChoice) error
	// InsertDatabase stores the database row inside the container.
	InsertDatabase(ctx context.Context, inst *domain.DatabaseInstance, projectID string) error
	// InsertContainerDatabase adds a database to a container under the org lock and answers the id it is
	// stored under (EXC-946). The container must be ACTIVE and the org's own (ErrContainerNotFound). A
	// container that holds a database-less stub fills the stub, so the stub's id is the answer; otherwise the
	// row is inserted under inst.ProjectID. A container that already holds a database takes another only when
	// more is true (ErrProjectHasDatabase otherwise). The plan budget admits the database across every
	// namespace the org's databases live in, and refuses with a *planbudget.Refusal.
	//
	// A filled stub leaves the ACTIVE stub state in the same transaction: it is PROVISIONING, with the tier
	// and kind of the add and the failure fields of an earlier add cleared, so it is never filled twice and
	// its reservation is its own. Its namespace stays the stub's own, and inst.Namespace is set to it so the
	// add builds there. It is still no_database until the build finishes (ActivateAddedDatabase).
	//
	// What the caller still does, none of it checked here:
	//   - refuse a suspended org or project, and a project in a state that may not grow, before calling;
	//   - for a filled stub, skip the legacy ACTIVE to PROVISIONING step (the row is PROVISIONING already) and
	//     run the legacy add's other pre-checks (service.startDatabaseAdd): the engine and deployment mode,
	//     failedAddStillStands, and clearing the logins of an earlier failed add;
	//   - build the database in the namespace named by inst.Namespace (the stub's own after a fill), and on failure give the row back as
	//     the failed-add path does (the reservation is released when the row settles without a database).
	InsertContainerDatabase(ctx context.Context, inst *domain.DatabaseInstance, containerID string, more bool) (string, error)
	// RecordAddFailure keeps on the container why its last add of a database failed, with the time; an
	// empty reason clears both. ErrContainerNotFound when the container is not there.
	RecordAddFailure(ctx context.Context, containerID, reason string) error
	// UpdateDatabase rewrites the database row the way InstanceStore.Update does.
	UpdateDatabase(ctx context.Context, inst *domain.DatabaseInstance) error
}

// ProjectWriteStore is a ProjectReader whose writes only happen inside a v2
// writer transaction.
type ProjectWriteStore interface {
	ProjectReader
	// ServicesOfProject lists what a container holds: its databases, apps and
	// sites, oldest first. An empty container has none.
	ServicesOfProject(ctx context.Context, projectID string) ([]domain.ProjectService, error)
	// ServicesOfOrg is ServicesOfProject for every container of an org in one read, by container id. A container
	// that holds nothing has no entry.
	ServicesOfOrg(ctx context.Context, orgID string) (map[string][]domain.ProjectService, error)
	// WithV2Writer runs fn in one transaction with the mirror triggers told to
	// stand aside; an error from fn rolls everything back.
	WithV2Writer(ctx context.Context, fn func(ProjectWriter) error) error
	// BareProjectWriter writes without a transaction: every write is refused.
	BareProjectWriter() ProjectWriter
}

// RetainedServiceBackup is a held backup: a service backup record of a deleted container, or the dump of a
// removed database, held until RetainedUntil and then purged with its stored object. It carries what a later
// restore would need once the container row or the service is gone; nothing restores it yet. A failed purge counts its Attempts and waits until NextAttemptAt.
type RetainedServiceBackup struct {
	ID            string
	ContainerID   string
	OrgID         string
	ContainerName string
	Kind          string
	ServiceID     string
	Type          string
	Status        string
	SizeBytes     int64
	Location      string
	TakenAt       time.Time
	DeletedAt     time.Time
	RetainedUntil time.Time
	Attempts      int
	LastError     string
}

// RetainedServiceBackupStore is the purge's view of the retained backups.
type RetainedServiceBackupStore interface {
	// DueRetainedServiceBackups lists up to limit records whose retention has ended by the database clock and
	// whose retry time has come, oldest first. A row that keeps failing waits out its backoff and so never
	// takes a place in the batch ahead of rows that can be purged.
	DueRetainedServiceBackups(ctx context.Context, limit int) ([]RetainedServiceBackup, error)
	// DeleteRetainedServiceBackup removes one record once its stored object is gone; only a record whose
	// retention has ended is removed.
	DeleteRetainedServiceBackup(ctx context.Context, id string) error
	// RecordRetainedServiceBackupFailure counts a failed purge and holds the record back for wait, by the database clock.
	RecordRetainedServiceBackupFailure(ctx context.Context, id, reason string, wait time.Duration) error
	// StuckRetainedServiceBackups counts the records that have failed at least minAttempts times.
	StuckRetainedServiceBackups(ctx context.Context, minAttempts int) (int, error)
}

// ErrRetainedBackupNotFound is a held backup that does not exist, is past its retention, or belongs to another org.
var ErrRetainedBackupNotFound = errors.New("retained service backup not found")

// RetainedServiceBackupReader is an org's read of the backups held for its deleted projects.
type RetainedServiceBackupReader interface {
	// ListRetainedServiceBackups lists the org's held backups whose retention has not ended, newest deletion first.
	ListRetainedServiceBackups(ctx context.Context, orgID string) ([]RetainedServiceBackup, error)
	// GetRetainedServiceBackup reads one of the org's held backups; ErrRetainedBackupNotFound when it is
	// not the org's, or its retention has ended.
	GetRetainedServiceBackup(ctx context.Context, orgID, id string) (*RetainedServiceBackup, error)
}
