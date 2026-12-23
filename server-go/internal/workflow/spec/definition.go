// Package spec reads a workflow's YAML into the definition the platform runs.
// It refuses anything the engine would not act on, so a flow that saves is a
// flow that does what it says.
package spec

// Step types this build can run.
const (
	TypeLog    = "log"
	TypeSet    = "set"
	TypeFail   = "fail"
	TypeIf     = "if"
	TypeSwitch = "switch"
	TypeSleep  = "sleep"
	// TypeFunctionCall calls a deployed function of the project.
	TypeFunctionCall = "function.call"
)

// Concurrency strategies, applied when max_concurrent is reached.
const (
	StrategyCancel        = "cancel" // refuse the new run
	StrategyCancelRunning = "cancel_running"
	StrategyQueue         = "queue"
)

// Retry backoff shapes.
const (
	BackoffConstant    = "constant"
	BackoffExponential = "exponential"
)

// Branch names of an if step, and of a switch step's default list.
const (
	BranchTrue    = "true"
	BranchFalse   = "false"
	BranchDefault = "default"
)

// Definition is one parsed workflow. Its JSON form is stored with the revision
// and is what a run executes.
type Definition struct {
	ID                  string    `json:"id"`
	Name                string    `json:"name,omitempty"`
	Description         string    `json:"description,omitempty"`
	MaxConcurrent       int       `json:"maxConcurrent,omitempty"` // 0 = unlimited
	ConcurrencyStrategy string    `json:"concurrencyStrategy,omitempty"`
	TimeoutSeconds      int       `json:"timeoutSeconds,omitempty"` // of a whole run
	Inputs              []Input   `json:"inputs,omitempty"`
	Tasks               []Task    `json:"tasks"`
	Errors              []Task    `json:"errors,omitempty"` // run when a task fails
	Triggers            []Trigger `json:"triggers,omitempty"`
}

// Task is one step.
type Task struct {
	Key            string         `json:"key"`
	Type           string         `json:"type"`
	DependsOn      []string       `json:"dependsOn,omitempty"`
	RunIf          string         `json:"runIf,omitempty"`
	TimeoutSeconds int            `json:"timeoutSeconds,omitempty"`
	Retry          *Retry         `json:"retry,omitempty"` // nil = one attempt
	AllowFailure   bool           `json:"allowFailure,omitempty"`
	Props          map[string]any `json:"props,omitempty"`
	// Branches names, for if and switch, the tasks each outcome lets run.
	Branches map[string][]string `json:"branches,omitempty"`
}

// Retry is how a failed attempt is tried again.
type Retry struct {
	MaxAttempts int    `json:"maxAttempts"`
	DelayMs     int64  `json:"delayMs,omitempty"`
	Backoff     string `json:"backoff"`
	MaxDelayMs  int64  `json:"maxDelayMs,omitempty"`
	Jitter      bool   `json:"jitter,omitempty"`
}

// Input is one declared input of a run.
type Input struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Required bool   `json:"required,omitempty"`
	Default  any    `json:"default,omitempty"`
}

// Trigger starts runs without a person asking.
type Trigger struct {
	ID            string         `json:"id,omitempty"`
	Type          string         `json:"type"`
	Cron          string         `json:"cron,omitempty"`
	Timezone      string         `json:"timezone,omitempty"`
	RecoverMissed string         `json:"recoverMissed,omitempty"`
	Workflow      string         `json:"workflow,omitempty"` // flow triggers: the upstream workflow
	States        []string       `json:"states,omitempty"`
	Inputs        map[string]any `json:"inputs,omitempty"`
}
