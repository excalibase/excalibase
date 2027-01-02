package spec

import (
	"maps"
	"slices"
)

// graph checks what only the whole list of tasks can show: keys are unique,
// every edge names a step, no steps wait on each other and no branch is
// ambiguous.
func (r *reader) graph(all []parsedTask) {
	seen := make(map[string]bool, len(all))
	steps := make(map[string]parsedTask, len(all))
	for _, t := range all {
		if t.Key == "" {
			continue
		}
		if seen[t.Key] {
			r.add(t.node, t.path, "duplicate task id %q", t.Key)
		}
		seen[t.Key] = true
		if !t.handler {
			steps[t.Key] = t
		}
	}
	for _, t := range all {
		if t.handler {
			r.handler(t)
			continue
		}
		for _, dep := range t.DependsOn {
			if _, ok := steps[dep]; !ok {
				r.add(t.node, join(t.path, fieldDependsOn), "depends_on names unknown task %q", dep)
			}
		}
		r.branches(t, steps)
	}
	r.cycles(all, steps)
}

// handler checks an errors: step. Handlers all start together when a task fails,
// so an ordering or a branch between them would be ignored.
func (r *reader) handler(t parsedTask) {
	if len(t.DependsOn) > 0 {
		r.add(t.node, t.path, "an error handler cannot use depends_on: handlers all start when a task fails")
	}
	if t.Type == TypeIf || t.Type == TypeSwitch {
		r.add(t.node, t.path, "an error handler cannot be an if or switch step")
	}
}

// branches checks that each branch names steps which wait on this one, each in
// one branch only.
func (r *reader) branches(t parsedTask, steps map[string]parsedTask) {
	taken := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(t.Branches)) {
		for _, key := range t.Branches[name] {
			target, ok := steps[key]
			switch {
			case !ok:
				r.add(t.node, t.path, "a branch names unknown task %q", key)
			case !slices.Contains(target.DependsOn, t.Key):
				r.add(target.node, target.path, "task %q is in a branch of %q, so it must depend on it", key, t.Key)
			case taken[key]:
				r.add(t.node, t.path, "task %q is in more than one branch of %q", key, t.Key)
			}
			taken[key] = true
		}
	}
}

// cycles reports steps that wait on each other: such a run never ends.
func (r *reader) cycles(all []parsedTask, steps map[string]parsedTask) {
	const (
		visiting = 1
		done     = 2
	)
	state := map[string]int{}
	var onCycle func(key string) bool
	onCycle = func(key string) bool {
		if state[key] != 0 {
			return state[key] == visiting
		}
		state[key] = visiting
		for _, dep := range steps[key].DependsOn {
			if _, ok := steps[dep]; ok && onCycle(dep) {
				return true
			}
		}
		state[key] = done
		return false
	}
	for _, t := range all {
		if _, ok := steps[t.Key]; ok && state[t.Key] == 0 && onCycle(t.Key) {
			r.add(t.node, t.path, "dependency cycle through task %q", t.Key)
			return
		}
	}
}
