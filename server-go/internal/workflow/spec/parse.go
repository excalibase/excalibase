package spec

import (
	"regexp"
	"time"

	"gopkg.in/yaml.v3"
)

// MaxTasks bounds the steps of one workflow, error handlers included.
const MaxTasks = 200

const (
	maxRunTimeout = 7 * 24 * time.Hour
	maxConcurrent = 1000
)

var (
	slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	// Task keys and input ids are read in templates as outputs.name, where a
	// dash would be a minus sign.
	namePattern = regexp.MustCompile(`^[A-Za-z_]\w{0,63}$`)
)

const idRequired = "id is required"

const nameRule = "must be 1 to 64 letters, digits and underscores, not starting with a digit"

// Keys of the YAML.
const (
	fieldID            = "id"
	fieldType          = "type"
	fieldMessage       = "message"
	fieldValues        = "values"
	fieldFunction      = "function"
	fieldArgs          = "args"
	fieldCases         = "cases"
	fieldDuration      = "duration"
	fieldErrors        = "errors"
	fieldTasks         = "tasks"
	fieldBackoff       = "backoff"
	fieldTriggers      = "triggers"
	fieldCron          = "cron"
	fieldTimezone      = "timezone"
	fieldRecover       = "recover_missed"
	fieldConditions    = "conditions"
	fieldCondition     = "condition"
	fieldValue         = "value"
	fieldThen          = "then"
	fieldElse          = "else"
	fieldDependsOn     = "depends_on"
	fieldRunIf         = "run_if"
	fieldTimeout       = "timeout"
	fieldRetry         = "retry"
	fieldAllowFailure  = "allow_failure"
	fieldMaxAttempts   = "max_attempts"
	fieldDelay         = "delay"
	fieldMaxDelay      = "max_delay"
	fieldJitter        = "jitter"
	fieldName          = "name"
	fieldDescription   = "description"
	fieldMaxConcurrent = "max_concurrent"
	fieldStrategy      = "concurrency_strategy"
	fieldRequired      = "required"
	fieldWorkflow      = "workflow"
	fieldStates        = "states"
	fieldForEach       = "for_each"
)

// Parse reads a workflow. The error is always Problems.
func Parse(src []byte) (*Definition, error) {
	r := &reader{}
	def := &Definition{}
	if top := r.document(src); top != nil {
		r.workflow(top, def)
	}
	if len(r.problems) > 0 {
		return nil, r.problems
	}
	return def, nil
}

func (r *reader) workflow(top *yaml.Node, def *Definition) {
	f := r.fields(top, "", fieldID, fieldName, fieldDescription, fieldMaxConcurrent, fieldStrategy,
		fieldTimeout, inputsPath, fieldTasks, fieldErrors, fieldTriggers)
	def.ID = r.text(f[fieldID], fieldID)
	switch {
	case f[fieldID] == nil:
		r.add(top, fieldID, idRequired)
	case !slugPattern.MatchString(def.ID):
		r.add(f[fieldID], fieldID, "id must be 1 to 63 lower-case letters, digits, dashes or underscores")
	}
	def.Name = r.text(f[fieldName], fieldName)
	def.Description = r.text(f[fieldDescription], fieldDescription)
	def.MaxConcurrent = r.whole(f[fieldMaxConcurrent], fieldMaxConcurrent, 0, maxConcurrent)
	def.ConcurrencyStrategy = r.strategy(f[fieldStrategy])
	def.TimeoutSeconds = int(r.duration(f[fieldTimeout], fieldTimeout, time.Second, maxRunTimeout) / time.Second)
	def.Inputs = r.inputs(f[inputsPath])
	r.steps(top, f, def)
	def.Triggers = r.triggers(f[fieldTriggers])
}

func (r *reader) strategy(n *yaml.Node) string {
	s := r.text(n, fieldStrategy)
	switch s {
	case "", StrategyCancel, StrategyCancelRunning, StrategyQueue:
		return s
	}
	r.add(n, fieldStrategy, "concurrency_strategy must be cancel, cancel_running or queue")
	return ""
}
