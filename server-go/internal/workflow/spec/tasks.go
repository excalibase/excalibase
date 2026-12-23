package spec

import (
	"regexp"
	"slices"
	"time"

	"gopkg.in/yaml.v3"
)

// Bounds a task may set. A value outside them is refused rather than clamped.
const (
	maxTaskTimeout     = 24 * time.Hour
	maxAttempts        = 50
	maxRetryDelay      = 5 * time.Minute
	maxRetryCeiling    = time.Hour
	maxTotalRetryDelay = time.Hour
	maxSleep           = 30 * 24 * time.Hour
)

var commonTaskFields = []string{fieldID, fieldType, fieldDependsOn, fieldRunIf, fieldTimeout, fieldRetry, fieldAllowFailure}

// step is what one step type accepts beside the common fields.
type step struct {
	fields []string
	read   func(r *reader, n *yaml.Node, path string, f map[string]*yaml.Node, t *Task)
}

var stepTypes = map[string]step{
	TypeLog:          {[]string{fieldMessage}, readLog},
	TypeSet:          {[]string{fieldValues}, readSet},
	TypeFail:         {[]string{fieldMessage}, readFail},
	TypeIf:           {[]string{fieldCondition, fieldThen, fieldElse}, readIf},
	TypeSwitch:       {[]string{fieldValue, fieldCases, BranchDefault}, readSwitch},
	TypeSleep:        {[]string{fieldDuration}, readSleep},
	TypeFunctionCall: {[]string{fieldFunction, fieldArgs}, readFunctionCall},
}

// parsedTask keeps where a task was written, for the checks across tasks.
type parsedTask struct {
	Task
	node    *yaml.Node
	path    string
	handler bool
}

func (r *reader) steps(top *yaml.Node, f map[string]*yaml.Node, def *Definition) {
	tasks, handlers := r.list(f[fieldTasks], fieldTasks), r.list(f[fieldErrors], fieldErrors)
	if len(tasks) == 0 {
		r.add(top, fieldTasks, "a workflow needs at least one task")
		return
	}
	if len(tasks)+len(handlers) > MaxTasks {
		r.add(f[fieldTasks], fieldTasks, "a workflow has at most %d tasks, error handlers included", MaxTasks)
		return
	}
	var all []parsedTask
	for i, n := range tasks {
		all = append(all, r.task(n, index(fieldTasks, i), false))
	}
	for i, n := range handlers {
		all = append(all, r.task(n, index(fieldErrors, i), true))
	}
	r.graph(all)
	for _, t := range all {
		if t.handler {
			def.Errors = append(def.Errors, t.Task)
		} else {
			def.Tasks = append(def.Tasks, t.Task)
		}
	}
}

func (r *reader) task(n *yaml.Node, path string, handler bool) parsedTask {
	t := parsedTask{node: n, path: path, handler: handler}
	if n.Kind != yaml.MappingNode {
		r.add(n, path, "a task is a mapping with id and type")
		return t
	}
	values, _ := r.pairs(n, path)
	t.Type = r.text(values[fieldType], join(path, fieldType))
	kind, known := stepTypes[t.Type]
	switch {
	case t.Type == "":
		r.add(n, join(path, fieldType), "type is required")
	case !known:
		r.add(values[fieldType], join(path, fieldType), "step type %q is not available (use log, set, fail, if, switch, sleep or function.call)", t.Type)
	}
	r.commonFields(n, path, values, &t.Task)
	if known {
		r.ownFields(path, values, kind)
		kind.read(r, n, path, values, &t.Task)
	}
	return t
}

// ownFields reports the keys a task of this type does not take.
func (r *reader) ownFields(path string, values map[string]*yaml.Node, kind step) {
	for key, value := range values {
		switch {
		case key == fieldForEach:
			r.add(value, join(path, key), "for_each is not available yet")
		case !slices.Contains(commonTaskFields, key) && !slices.Contains(kind.fields, key):
			r.add(value, join(path, key), "unknown field %q", key)
		}
	}
}

func (r *reader) commonFields(n *yaml.Node, path string, f map[string]*yaml.Node, t *Task) {
	t.Key = r.text(f[fieldID], join(path, fieldID))
	switch {
	case f[fieldID] == nil:
		r.add(n, join(path, fieldID), idRequired)
	case !namePattern.MatchString(t.Key):
		r.add(f[fieldID], join(path, fieldID), "a task id "+nameRule)
	}
	t.DependsOn = r.names(f[fieldDependsOn], join(path, fieldDependsOn))
	t.RunIf = r.text(f[fieldRunIf], join(path, fieldRunIf))
	t.TimeoutSeconds = int(r.duration(f[fieldTimeout], join(path, fieldTimeout), time.Second, maxTaskTimeout) / time.Second)
	t.AllowFailure = r.boolean(f[fieldAllowFailure], join(path, fieldAllowFailure))
	t.Retry = r.retry(f[fieldRetry], join(path, fieldRetry))
}

func (r *reader) retry(n *yaml.Node, path string) *Retry {
	if n == nil {
		return nil
	}
	f := r.fields(n, path, fieldMaxAttempts, fieldDelay, fieldBackoff, fieldMaxDelay, fieldJitter)
	if f == nil {
		return nil
	}
	out := &Retry{Backoff: BackoffConstant}
	if f[fieldMaxAttempts] == nil {
		r.add(n, join(path, fieldMaxAttempts), "max_attempts is required")
	}
	out.MaxAttempts = r.whole(f[fieldMaxAttempts], join(path, fieldMaxAttempts), 1, maxAttempts)
	out.DelayMs = r.duration(f[fieldDelay], join(path, fieldDelay), 0, maxRetryDelay).Milliseconds()
	out.MaxDelayMs = r.duration(f[fieldMaxDelay], join(path, fieldMaxDelay), 0, maxRetryCeiling).Milliseconds()
	out.Jitter = r.boolean(f[fieldJitter], join(path, fieldJitter))
	if b := f[fieldBackoff]; b != nil {
		out.Backoff = r.text(b, join(path, fieldBackoff))
		if out.Backoff != BackoffConstant && out.Backoff != BackoffExponential {
			r.add(b, join(path, fieldBackoff), "backoff must be constant or exponential")
		}
	}
	if totalDelayMs(out) > maxTotalRetryDelay.Milliseconds() {
		r.add(n, path, "the total retry delay is above %s", maxTotalRetryDelay)
	}
	return out
}

// totalDelayMs is the longest one task can spend waiting between its tries.
func totalDelayMs(rc *Retry) int64 {
	ceiling := rc.MaxDelayMs
	if ceiling == 0 {
		ceiling = maxRetryCeiling.Milliseconds()
	}
	total, delay := int64(0), rc.DelayMs
	for range max(rc.MaxAttempts-1, 0) {
		total += delay
		if rc.Backoff == BackoffExponential {
			delay = min(delay*2, ceiling)
		}
	}
	return total
}

// required reads a property that must be present.
func (r *reader) required(n *yaml.Node, path, key string, f map[string]*yaml.Node, t *Task) {
	if f[key] == nil {
		r.add(n, join(path, key), "%s is required", key)
		return
	}
	setProp(t, key, r.text(f[key], join(path, key)))
}

func setProp(t *Task, key string, value any) {
	if t.Props == nil {
		t.Props = map[string]any{}
	}
	t.Props[key] = value
}

func readLog(r *reader, n *yaml.Node, path string, f map[string]*yaml.Node, t *Task) {
	r.required(n, path, fieldMessage, f, t)
}

func readFail(r *reader, _ *yaml.Node, path string, f map[string]*yaml.Node, t *Task) {
	if f[fieldMessage] != nil {
		setProp(t, fieldMessage, r.text(f[fieldMessage], join(path, fieldMessage)))
	}
}

func readSet(r *reader, n *yaml.Node, path string, f map[string]*yaml.Node, t *Task) {
	values := f[fieldValues]
	switch {
	case values == nil:
		r.add(n, join(path, fieldValues), "values is required")
	case values.Kind != yaml.MappingNode:
		r.add(values, join(path, fieldValues), "values must be a mapping")
	case len(values.Content) == 0:
		r.add(values, join(path, fieldValues), "values must not be empty")
	default:
		setProp(t, fieldValues, r.value(values, join(path, fieldValues)))
	}
}

// functionName is a function id without an export: it also names the deployment
// in the project's runtime.
var functionName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func readFunctionCall(r *reader, n *yaml.Node, path string, f map[string]*yaml.Node, t *Task) {
	if name := f[fieldFunction]; name == nil {
		r.add(n, join(path, fieldFunction), "function is required")
	} else if text := r.text(name, join(path, fieldFunction)); !functionName.MatchString(text) {
		r.add(name, join(path, fieldFunction), "write the name of a deployed function")
	} else {
		setProp(t, fieldFunction, text)
	}
	switch args := f[fieldArgs]; {
	case args == nil:
	case args.Kind != yaml.MappingNode:
		r.add(args, join(path, fieldArgs), "args must be a mapping")
	default:
		setProp(t, fieldArgs, r.value(args, join(path, fieldArgs)))
	}
}

func readIf(r *reader, n *yaml.Node, path string, f map[string]*yaml.Node, t *Task) {
	r.required(n, path, fieldCondition, f, t)
	then := r.names(f[fieldThen], join(path, fieldThen))
	if len(then) == 0 {
		r.add(n, join(path, fieldThen), "then must name at least one task")
	}
	t.Branches = map[string][]string{BranchTrue: then, BranchFalse: r.names(f[fieldElse], join(path, fieldElse))}
}

func readSwitch(r *reader, n *yaml.Node, path string, f map[string]*yaml.Node, t *Task) {
	r.required(n, path, fieldValue, f, t)
	cases := f[fieldCases]
	if cases == nil || cases.Kind != yaml.MappingNode || len(cases.Content) == 0 {
		r.add(n, join(path, fieldCases), "cases must map each value to the tasks it runs")
		return
	}
	values, keys := r.pairs(cases, join(path, fieldCases))
	if len(keys) > MaxTasks {
		r.add(cases, join(path, fieldCases), "a switch has at most %d cases", MaxTasks)
		return
	}
	t.Branches = map[string][]string{BranchDefault: r.names(f[BranchDefault], join(path, BranchDefault))}
	for _, key := range keys {
		if key == BranchDefault {
			r.add(values[key], join(path, fieldCases), "use the default: list instead of a case named default")
			continue
		}
		t.Branches[key] = r.names(values[key], join(path, "cases."+key))
	}
}

func readSleep(r *reader, n *yaml.Node, path string, f map[string]*yaml.Node, t *Task) {
	if f[fieldDuration] == nil {
		r.add(n, join(path, fieldDuration), "duration is required")
		return
	}
	d := r.duration(f[fieldDuration], join(path, fieldDuration), time.Second, maxSleep)
	setProp(t, "seconds", int(d/time.Second))
}
