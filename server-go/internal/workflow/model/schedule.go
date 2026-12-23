package model

import (
	"encoding/json"
	"time"
)

// ScheduleSource is the current revision of a workflow whose schedules are not
// yet the live ones.
type ScheduleSource struct {
	ProjectID, WorkflowID string
	Revision              int
	Compiled              json.RawMessage
}

// Schedule is one live schedule trigger.
type Schedule struct {
	ProjectID, WorkflowID, TriggerID string
	Cron, Timezone, RecoverMissed    string
	NextFireAt                       time.Time
}
