package spec

import (
	"encoding/json"
	"slices"
	"time"
	_ "time/tzdata" // zone names must resolve on a minimal image

	"gopkg.in/yaml.v3"

	"github.com/excalibase/provisioning-poc/internal/scheduler"
)

// Trigger types.
const (
	TriggerManual   = "manual"
	TriggerSchedule = "schedule"
	TriggerWebhook  = "webhook"
	TriggerFlow     = "flow"
)

const (
	recoverNone = "none"
	recoverLast = "last"
	recoverAll  = "all"
)

var endStates = []string{"SUCCESS", "WARNING", "FAILED", "KILLED"}

func (r *reader) triggers(n *yaml.Node) []Trigger {
	items := r.list(n, fieldTriggers)
	if len(items) > maxTriggers {
		r.add(n, fieldTriggers, "a workflow has at most %d triggers", maxTriggers)
		return nil
	}
	var out []Trigger
	seen := map[string]bool{}
	for i, item := range items {
		path := index(fieldTriggers, i)
		t := r.trigger(item, path)
		if t.ID != "" && seen[t.ID] {
			r.add(item, path, "duplicate trigger id %q", t.ID)
		}
		seen[t.ID] = true
		out = append(out, t)
	}
	return out
}

func (r *reader) trigger(n *yaml.Node, path string) Trigger {
	f := r.fields(n, path, fieldID, fieldType, fieldCron, fieldTimezone, fieldRecover, fieldConditions, inputsPath)
	if f == nil {
		return Trigger{}
	}
	t := Trigger{ID: r.text(f[fieldID], join(path, fieldID)), Type: r.text(f[fieldType], join(path, fieldType))}
	if t.ID != "" && !namePattern.MatchString(t.ID) {
		r.add(f[fieldID], join(path, fieldID), "a trigger id "+nameRule)
	}
	if t.ID == "" && t.Type != TriggerManual {
		r.add(n, join(path, fieldID), "id is required (it names the live trigger)")
	}
	if t.Type != TriggerSchedule && (f[fieldCron] != nil || f[fieldTimezone] != nil || f[fieldRecover] != nil) {
		r.add(n, path, "cron, timezone and recover_missed apply to schedule triggers only")
	}
	for _, key := range []string{fieldConditions, inputsPath} {
		if t.Type != TriggerFlow && f[key] != nil {
			r.add(f[key], join(path, key), "%s apply to flow triggers only", key)
		}
	}
	switch t.Type {
	case TriggerManual, TriggerWebhook:
	case TriggerSchedule:
		r.schedule(n, path, f, &t)
	case TriggerFlow:
		r.flow(n, path, f, &t)
	default:
		r.add(n, join(path, fieldType), "unknown trigger type %q (use manual, schedule, webhook or flow)", t.Type)
	}
	return t
}

func (r *reader) schedule(n *yaml.Node, path string, f map[string]*yaml.Node, t *Trigger) {
	t.Cron = r.text(f[fieldCron], join(path, fieldCron))
	// The same rules the function scheduler applies: five fields or a shorthand.
	raw, err := json.Marshal(map[string]string{"kind": fieldCron, "expression": t.Cron})
	if err == nil {
		err = scheduler.ValidateSchedule(raw)
	}
	if err != nil {
		r.add(n, join(path, fieldCron), "%v", err)
	}
	t.Timezone = r.text(f[fieldTimezone], join(path, fieldTimezone))
	// "Local" means a different zone on every host.
	if _, err := time.LoadLocation(t.Timezone); err != nil || t.Timezone == "Local" {
		r.add(n, join(path, fieldTimezone), "timezone must be an IANA name such as Asia/Ho_Chi_Minh")
	}
	t.RecoverMissed = recoverLast
	if m := f[fieldRecover]; m != nil {
		t.RecoverMissed = r.text(m, join(path, fieldRecover))
		if !slices.Contains([]string{recoverNone, recoverLast, recoverAll}, t.RecoverMissed) {
			r.add(m, join(path, fieldRecover), "recover_missed must be none, last or all")
		}
	}
}

func (r *reader) flow(n *yaml.Node, path string, f map[string]*yaml.Node, t *Trigger) {
	if c := f[fieldConditions]; c != nil {
		cond := r.fields(c, join(path, fieldConditions), fieldWorkflow, fieldStates)
		t.Workflow = r.text(cond[fieldWorkflow], join(path, "conditions.workflow"))
		t.States = r.names(cond[fieldStates], join(path, "conditions.states"))
	}
	if t.Workflow == "" {
		r.add(n, join(path, "conditions.workflow"), "conditions.workflow is required")
	}
	for _, state := range t.States {
		if !slices.Contains(endStates, state) {
			r.add(n, join(path, "conditions.states"), "unknown state %q (use SUCCESS, WARNING, FAILED or KILLED)", state)
		}
	}
	if in := f[inputsPath]; in != nil {
		values, ok := r.value(in, join(path, inputsPath)).(map[string]any)
		if !ok {
			r.add(in, join(path, inputsPath), "inputs must be a mapping")
		}
		t.Inputs = values
	}
}

// CheckRunnable refuses what this build reads but cannot yet act on, so nothing
// is saved that would never happen. Call it before storing a revision.
func CheckRunnable(d *Definition) error {
	var problems Problems
	for i, t := range d.Triggers {
		if t.Type != TriggerManual && t.Type != TriggerSchedule && len(problems) < maxProblems {
			problems = append(problems, Problem{Path: index(fieldTriggers, i), Message: t.Type + " triggers are not available yet"})
		}
	}
	if len(problems) > 0 {
		return problems
	}
	return nil
}
