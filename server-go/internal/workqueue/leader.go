package workqueue

import "context"

// Leader reports whether this replica may fire schedules.
type Leader interface {
	IsLeader(ctx context.Context) (bool, error)
}
