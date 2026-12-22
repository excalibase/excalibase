package storage

import (
	"context"
	"time"
)

// DueContainerStore lets the deletion sweep remove a project container that was scheduled for deletion and
// has no database row to carry the schedule (EXC-1085). The database sweep reads database rows only, so a
// native container with none was in no sweep at all.
type DueContainerStore interface {
	// DueNativeContainers lists the native containers in PENDING_DELETION whose date has passed and that
	// hold no database row, oldest id first. What they hold otherwise is judged when each is removed.
	DueNativeContainers(ctx context.Context, now time.Time) ([]string, error)
	// RemoveDueContainer removes one such container and says whether it did. Under the org lock and the
	// row lock it re-reads the status and the date, so a container restored or rescheduled since the list
	// was read stays. A container still holding an app, site or database answers ErrContainerNotEmpty.
	// Its service backups follow the choice, as a customer's delete of an empty project does.
	RemoveDueContainer(ctx context.Context, id string, now time.Time, choice BackupChoice) (bool, error)
}
