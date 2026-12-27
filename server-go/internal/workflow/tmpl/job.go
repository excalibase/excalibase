package tmpl

import (
	"errors"
	"time"

	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/parser"
)

// Item kinds.
const (
	KindValue     = "value"     // every string inside Source; a single block keeps its type
	KindText      = "text"      // Source is a template, the answer is text
	KindCondition = "condition" // Source is one block, the answer is true or false
)

// Item is one thing to render.
type Item struct {
	Kind   string `json:"kind"`
	Source any    `json:"source"`
	Gate   bool   `json:"gate,omitempty"` // a false condition ends the job
}

// Job is everything one attempt of one task renders, in order.
type Job struct {
	Scope Scope  `json:"scope"`
	Items []Item `json:"items"`
	// For the server only: whose turn this is, and the task's own timeout.
	Project string        `json:"-"`
	Timeout time.Duration `json:"-"`
}

// Reply is a job's answer. When Error is set, item Failed could not be
// rendered; the text is safe to store.
type Reply struct {
	Values  []any  `json:"values,omitempty"`
	Stopped bool   `json:"stopped,omitempty"` // a gate was false
	Failed  int    `json:"failed,omitempty"`
	Error   string `json:"error,omitempty"`
}

// evaluate does the work of one job. Only the child process and tests call it:
// it has no limit of time or memory of its own.
func evaluate(job Job, watch func() func()) Reply {
	r := newRenderer(job.Scope)
	r.watch = watch
	var reply Reply
	for i, item := range job.Items {
		value, err := r.item(item)
		if err != nil {
			reply.Failed, reply.Error = i, err.Error()
			return reply
		}
		reply.Values = append(reply.Values, value)
		if item.Gate && value == false {
			reply.Stopped = true
			return reply
		}
	}
	return reply
}

var errItem = errors.New("the job has an item of an unknown kind")

func (r *renderer) item(item Item) (any, error) {
	source, _ := item.Source.(string)
	switch item.Kind {
	case KindValue:
		return r.Value(item.Source)
	case KindText:
		return r.String(source)
	case KindCondition:
		return r.Truthy(source)
	}
	return nil, errItem
}

// named is what the templates of a job write out by name.
type named struct {
	secrets, outputs, tasks map[string]bool
	allOutputs, allTasks    bool // one is picked while running
}

// narrow keeps of the scope's secrets, outputs and task states only what the
// templates name, so a child never holds more than it was asked to read.
func narrow(s Scope, items []Item) Scope {
	n := &named{secrets: map[string]bool{}, outputs: map[string]bool{}, tasks: map[string]bool{}}
	for _, item := range items {
		n.scan(item.Source)
	}
	secrets := map[string]string{}
	for name := range n.secrets {
		if value, ok := s.Secrets[name]; ok {
			secrets[name] = value
		}
	}
	s.Secrets = secrets
	if !n.allOutputs {
		s.Outputs = only(s.Outputs, n.outputs)
	}
	if !n.allTasks {
		s.Tasks = only(s.Tasks, n.tasks)
	}
	return s
}

func only(m map[string]any, keys map[string]bool) map[string]any {
	out := make(map[string]any, len(keys))
	for key := range keys {
		if value, ok := m[key]; ok {
			out[key] = value
		}
	}
	return out
}

func (n *named) scan(source any) {
	switch v := source.(type) {
	case map[string]any:
		for _, item := range v {
			n.scan(item)
		}
	case []any:
		for _, item := range v {
			n.scan(item)
		}
	case string:
		_, expressions, err := blocks(v)
		if err != nil {
			return // the child reports it
		}
		for _, expression := range expressions {
			n.expression(expression)
		}
	}
}

func (n *named) expression(source string) {
	tree, err := parser.Parse(source)
	if err != nil {
		return
	}
	v := &namedVisitor{named: n, members: map[ast.Node]bool{}}
	ast.Walk(&tree.Node, v)
	// A root that is used other than through a written key needs all of it.
	for _, id := range v.roots {
		if !v.members[id] {
			n.allOutputs = n.allOutputs || id.Value == rootOutputs
			n.allTasks = n.allTasks || id.Value == rootTasks
		}
	}
}

// namedVisitor sees children before parents.
type namedVisitor struct {
	*named
	roots   []*ast.IdentifierNode
	members map[ast.Node]bool
}

func (v *namedVisitor) Visit(node *ast.Node) {
	switch n := (*node).(type) {
	case *ast.IdentifierNode:
		v.roots = append(v.roots, n)
	case *ast.CallNode:
		if callee, ok := n.Callee.(*ast.IdentifierNode); ok && callee.Value == funcSecret && len(n.Arguments) == 1 {
			if name, ok := n.Arguments[0].(*ast.StringNode); ok {
				v.secrets[name.Value] = true
			}
		}
	case *ast.MemberNode:
		v.member(n)
	}
}

func (v *namedVisitor) member(n *ast.MemberNode) {
	id, isRoot := n.Node.(*ast.IdentifierNode)
	key, written := n.Property.(*ast.StringNode)
	if !isRoot || !written {
		return
	}
	keys := v.outputs
	if id.Value == rootTasks {
		keys = v.tasks
	} else if id.Value != rootOutputs {
		return
	}
	keys[key.Value] = true
	v.members[id] = true
}
