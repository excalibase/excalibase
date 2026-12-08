package apphost

import "time"

// SurgeWindow is the second set of copies a blue-green switch keeps warm beside the serving ones, and for how long (EXC-918).
// It is what the app is billed for besides the copies that serve: the copies' CPU and RAM, from the switch until the
// copies are stopped, replaced by the next deploy, or switched back to. DeployID is the entry in the app's history that
// serves while they are warm.
type SurgeWindow struct {
	ProjectID   string
	AppID       string
	DeployID    string
	From        time.Time
	Until       time.Time
	CPUMilli    int64
	MemoryBytes int64
}
