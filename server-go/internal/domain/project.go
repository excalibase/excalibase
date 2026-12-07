package domain

import "time"

// ProjectStatus is the lifecycle of a project container. A container holds the
// teardown states of its databases only while it is being deleted; DELETED is
// the mark the old binary's delete leaves on a container whose apps or sites
// are still being removed (EXC-764).
type ProjectStatus string

const (
	ProjectActive               ProjectStatus = "ACTIVE"
	ProjectPendingDeletion      ProjectStatus = "PENDING_DELETION"
	ProjectDeleting             ProjectStatus = "DELETING"
	ProjectBackupsPendingDelete ProjectStatus = "BACKUPS_PENDING_DELETE"
	ProjectDeleted              ProjectStatus = "DELETED"
)

// Project is the container above databases, apps, sites, functions and
// storage. Its id is prj- plus 12 lowercase base32 characters, never reused.
type Project struct {
	ID      string
	OrgID   string
	OwnerID string
	Name    string
	// Namespace is the project's apps namespace; for a legacy project it is its
	// first database's namespace.
	Namespace           string
	Status              ProjectStatus
	DeletionScheduledAt *time.Time
	DeletionDueAt       *time.Time
	// LegacyID is the id the project had as a database, empty for a new project.
	LegacyID string
	// Native is a container the API made; it is not driven by, and outlives, its databases.
	Native bool
	// AddFailureReason says why the last add of a database failed; the next add clears it.
	AddFailureReason string
	AddFailureAt     *time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
	DeletedAt        *time.Time
}
