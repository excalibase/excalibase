package spec

import (
	"fmt"
	"strings"
)

// maxProblems bounds the answer to a file that is wrong everywhere.
const maxProblems = 50

// Problem is one reason a workflow is refused. Line is 0 when no one line is at fault.
type Problem struct {
	Line    int    `json:"line,omitempty"`
	Path    string `json:"path,omitempty"`
	Message string `json:"message"`
}

func (p Problem) String() string {
	var where []string
	if p.Line > 0 {
		where = append(where, fmt.Sprintf("line %d", p.Line))
	}
	if p.Path != "" {
		where = append(where, p.Path)
	}
	if len(where) == 0 {
		return p.Message
	}
	return strings.Join(where, " ") + ": " + p.Message
}

// Problems is the error Parse returns.
type Problems []Problem

func (p Problems) Error() string {
	lines := make([]string, len(p))
	for i, problem := range p {
		lines[i] = problem.String()
	}
	return "invalid workflow: " + strings.Join(lines, "; ")
}
