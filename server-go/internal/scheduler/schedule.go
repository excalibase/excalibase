package scheduler

import (
	"encoding/json"

	"github.com/excalibase/provisioning-poc/internal/workqueue"
)

// ErrInvalidSchedule refuses a cron registry schedule the runner would never
// run as written.
var ErrInvalidSchedule = workqueue.ErrInvalidSchedule

// ValidateSchedule refuses a schedule whose kind is unknown or whose values
// are out of range, so a bad schedule fails the deploy instead of being saved
// and never firing.
func ValidateSchedule(raw json.RawMessage) error {
	return workqueue.ValidateSchedule(raw)
}
