package model

import (
	"errors"
	"time"
)

// Why an ended run cannot be restarted.
var (
	ErrNotRestartable = errors.New("only a failed or killed run can be restarted")
	ErrRestartLimit   = errors.New("this run was restarted as often as it may be")
)

// MaxRestarts is how often one run may be restarted.
const MaxRestarts = 10

// Restart reopens an ended execution.
type Restart struct {
	State      ExecutionState // RUNNING or QUEUED
	DeadlineAt *time.Time
	Tasks      []RestartTask
	Actor      string
}

// RestartTask is one reopened task. Its attempts keep counting; Tries are the
// further ones it gets.
type RestartTask struct {
	ID    string
	State TaskState // WAITING, QUEUED or DORMANT
	Tries int
}
