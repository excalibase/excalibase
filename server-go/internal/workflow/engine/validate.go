package engine

import (
	"fmt"
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/workflow/spec"
	"github.com/excalibase/provisioning-poc/internal/workflow/tmpl"
)

// Validate is everything a workflow is checked for before a revision is saved:
// its shape, that this build can run it, and that its templates compile. The
// error is spec.Problems.
func Validate(source []byte) (*spec.Definition, error) {
	def, err := spec.Parse(source)
	if err != nil {
		return nil, err
	}
	if err := spec.CheckRunnable(def); err != nil {
		return nil, err
	}
	checker := tmpl.NewChecker() // one budget for the whole definition
	problems := scheduleProblems(def)
	for i, t := range def.Tasks {
		problems = append(problems, templateProblems(checker, fmt.Sprintf("tasks[%d]", i), t)...)
	}
	for i, t := range def.Errors {
		problems = append(problems, templateProblems(checker, fmt.Sprintf("errors[%d]", i), t)...)
	}
	if len(problems) > 0 {
		return nil, problems[:min(len(problems), 50)]
	}
	return def, nil
}

func templateProblems(checker *tmpl.Checker, path string, t spec.Task) spec.Problems {
	var out spec.Problems
	note := func(where string, err error) {
		if err != nil {
			out = append(out, spec.Problem{Path: path + "." + where, Message: err.Error()})
		}
	}
	if t.RunIf != "" {
		note("run_if", checker.CheckCondition(t.RunIf))
	}
	for name, value := range t.Props {
		if t.Type == spec.TypeIf && name == "condition" {
			note(name, checker.CheckCondition(prop(t, name)))
			continue
		}
		for _, text := range texts(value) {
			note(name, checker.Check(text))
		}
	}
	slices.SortFunc(out, func(a, b spec.Problem) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// texts lists every string inside a property.
func texts(v any) []string {
	switch val := v.(type) {
	case string:
		return []string{val}
	case map[string]any:
		var out []string
		for _, item := range val {
			out = append(out, texts(item)...)
		}
		return out
	case []any:
		var out []string
		for _, item := range val {
			out = append(out, texts(item)...)
		}
		return out
	}
	return nil
}
