package storage

import "time"

// QueueBefore is what waits from before the queue stopped; staff say yes to exactly this.
type QueueBefore struct {
	Jobs    int   `json:"jobs"`
	Highest int64 `json:"highest"`
	OnHold  int   `json:"onHold"`
}

// Queue is the staff's page.
type Queue struct {
	StoppedAt *time.Time  `json:"stoppedAt"`
	Before    QueueBefore `json:"before"`
	Open      int         `json:"open"`
	Jobs      []QueueJob  `json:"jobs"`
}

// QueueJob is one open job; its data stays out.
type QueueJob struct {
	ProjectID string     `json:"projectId"`
	OrgID     string     `json:"orgId"`
	Route     string     `json:"route"`
	Steps     []string   `json:"steps"`
	Done      []string   `json:"done"`
	Undoing   bool       `json:"undoing"`
	OnHold    bool       `json:"onHold"`
	Running   bool       `json:"running"`
	TakenBack bool       `json:"takenBack"`
	Deaths    int        `json:"deaths"`
	Failures  int        `json:"failures"`
	LastError string     `json:"lastError"`
	BegunAt   *time.Time `json:"begunAt"`
	MovedAt   *time.Time `json:"movedAt"`
	DueAt     time.Time  `json:"dueAt"`
}

// QueueTrouble is a project staff have to look at, and why: stuck, held, deaths or taken_back.
type QueueTrouble struct{ ProjectID, What string }
