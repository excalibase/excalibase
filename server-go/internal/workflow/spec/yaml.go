package spec

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Bounds on the document itself, checked before anything is read from it.
const (
	MaxSourceBytes = 256 << 10
	maxDepth       = 32
	maxKeyBytes    = 128
	maxProblemText = 300
	maxTriggers    = 20
)

const (
	tagNull  = "!!null"
	tagBool  = "!!bool"
	tagInt   = "!!int"
	tagFloat = "!!float"
)

// reader collects every problem of one document.
type reader struct {
	problems Problems
}

// full reports that no more problems are kept: a caller whose path is costly to
// write asks before writing it.
func (r *reader) full() bool { return len(r.problems) >= maxProblems }

func (r *reader) add(n *yaml.Node, path, format string, args ...any) {
	if r.full() {
		return
	}
	line := 0
	if n != nil {
		line = n.Line
	}
	r.problems = append(r.problems, Problem{Line: line, Path: cut(path), Message: cut(fmt.Sprintf(format, args...))})
}

// document reads the one YAML document of src and returns its top mapping.
func (r *reader) document(src []byte) *yaml.Node {
	if len(src) > MaxSourceBytes {
		r.add(nil, "", "the workflow is larger than %d KiB", MaxSourceBytes>>10)
		return nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(src))
	var doc yaml.Node
	if err := dec.Decode(&doc); errors.Is(err, io.EOF) || (err == nil && len(doc.Content) == 0) {
		r.add(nil, "", "the workflow is empty")
		return nil
	} else if err != nil {
		r.add(nil, "", "not valid YAML: %s", strings.TrimPrefix(err.Error(), "yaml: "))
		return nil
	}
	var second yaml.Node
	if err := dec.Decode(&second); !errors.Is(err, io.EOF) {
		r.add(nil, "", "only one YAML document is allowed")
		return nil
	}
	top := doc.Content[0]
	if !r.shape(top, 0) {
		return nil
	}
	if top.Kind != yaml.MappingNode {
		r.add(top, "", "a workflow is a mapping of id, tasks and so on")
		return nil
	}
	return top
}

// shape refuses aliases, which can expand a small file into a huge value, and
// nesting deep enough to exhaust the stack.
func (r *reader) shape(n *yaml.Node, depth int) bool {
	if n.Kind == yaml.AliasNode {
		r.add(n, "", "YAML anchors and aliases are not supported")
		return false
	}
	if depth > maxDepth {
		r.add(n, "", "values are nested more than %d levels", maxDepth)
		return false
	}
	for i, child := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 && !r.key(child) {
			return false
		}
		if !r.shape(child, depth+1) {
			return false
		}
	}
	return true
}

// key refuses a mapping key that is not text, or too long to be a name.
func (r *reader) key(n *yaml.Node) bool {
	switch {
	case n.Kind != yaml.ScalarNode || n.Tag == tagNull:
		r.add(n, "", "a key must be text")
	case len(n.Value) > maxKeyBytes:
		r.add(n, "", "a key is longer than %d bytes", maxKeyBytes)
	default:
		return true
	}
	return false
}

// trail is where a value sits. It is written out only when a problem needs it:
// a path per value would cost the key length times the number of items.
type trail struct {
	parent *trail
	key    string
	item   int // of a list, when listed
	listed bool
}

func (t *trail) String() string {
	if t.parent == nil {
		return t.key
	}
	if t.listed {
		return index(t.parent.String(), t.item)
	}
	return join(t.parent.String(), t.key)
}

// pairs returns a mapping's entries by key, reporting a key that repeats.
func (r *reader) pairs(n *yaml.Node, path string) (map[string]*yaml.Node, []string) {
	values := make(map[string]*yaml.Node, len(n.Content)/2)
	var keys []string
	for i := 0; i+1 < len(n.Content); i += 2 {
		key := n.Content[i].Value
		if _, seen := values[key]; seen {
			r.add(n.Content[i], path, "key %q appears twice", key)
			continue
		}
		values[key] = n.Content[i+1]
		keys = append(keys, key)
	}
	return values, keys
}

// fields is pairs for a mapping with a fixed set of keys.
func (r *reader) fields(n *yaml.Node, path string, allowed ...string) map[string]*yaml.Node {
	if n.Kind != yaml.MappingNode {
		r.add(n, path, "must be a mapping")
		return nil
	}
	values, keys := r.pairs(n, path)
	for _, key := range keys {
		if !slices.Contains(allowed, key) {
			r.add(values[key], join(path, key), "unknown field %q", key)
		}
	}
	return values
}

func (r *reader) list(n *yaml.Node, path string) []*yaml.Node {
	if n == nil {
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		r.add(n, path, "must be a list")
		return nil
	}
	return n.Content
}

// text reads a scalar as written; "" and a report for anything else.
func (r *reader) text(n *yaml.Node, path string) string {
	if n == nil {
		return ""
	}
	if n.Kind != yaml.ScalarNode || n.Tag == tagNull {
		r.add(n, path, "must be a single value")
		return ""
	}
	return n.Value
}

// names reads one name or a list of names.
func (r *reader) names(n *yaml.Node, path string) []string {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.ScalarNode {
		return []string{r.text(n, path)}
	}
	items := r.list(n, path)
	if len(items) > MaxTasks {
		r.add(n, path, "names at most %d tasks", MaxTasks)
		return nil
	}
	var out []string
	for i, item := range items {
		out = append(out, r.text(item, index(path, i)))
	}
	return out
}

func (r *reader) boolean(n *yaml.Node, path string) bool {
	if n == nil {
		return false
	}
	var out bool
	if n.Kind != yaml.ScalarNode || n.Tag != tagBool || n.Decode(&out) != nil {
		r.add(n, path, "must be true or false")
	}
	return out
}

func (r *reader) whole(n *yaml.Node, path string, low, high int) int {
	if n == nil {
		return 0
	}
	var out int
	if n.Tag != tagInt || n.Decode(&out) != nil || out < low || out > high {
		r.add(n, path, "must be a whole number from %d to %d", low, high)
		return 0
	}
	return out
}

// duration reads a value such as 30s, 5m or 1h within [low, high], in whole seconds.
func (r *reader) duration(n *yaml.Node, path string, low, high time.Duration) time.Duration {
	if n == nil {
		return 0
	}
	d, err := time.ParseDuration(n.Value)
	if err != nil || d < low || d > high || d%time.Second != 0 {
		r.add(n, path, "must be whole seconds from %s to %s, such as 30s or 5m", low, high)
		return 0
	}
	return d
}

// value turns any node into the plain form that JSON can hold. A date stays the
// text it was written as.
// report is add for a value inside a task's own data.
func (r *reader) report(n *yaml.Node, at *trail, format string, args ...any) {
	if !r.full() {
		r.add(n, at.String(), format, args...)
	}
}

func (r *reader) value(n *yaml.Node, path string) any {
	return r.plain(n, &trail{key: path})
}

func (r *reader) plain(n *yaml.Node, at *trail) any {
	switch n.Kind {
	case yaml.MappingNode:
		out := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			key := n.Content[i].Value
			if _, seen := out[key]; seen {
				r.report(n.Content[i], at, "key %q appears twice", key)
				continue
			}
			out[key] = r.plain(n.Content[i+1], &trail{parent: at, key: key})
		}
		return out
	case yaml.SequenceNode:
		out := make([]any, len(n.Content))
		for i, item := range n.Content {
			out[i] = r.plain(item, &trail{parent: at, item: i, listed: true})
		}
		return out
	}
	return r.scalar(n, at)
}

var wholeNumberText = regexp.MustCompile(`^[-+]?[0-9_]+$`)

func (r *reader) scalar(n *yaml.Node, at *trail) any {
	switch n.Tag {
	case tagNull:
		return nil
	case tagBool, tagInt, tagFloat:
		var out any
		err := n.Decode(&out)
		if f, isFloat := out.(float64); err != nil || (isFloat && (math.IsNaN(f) || math.IsInf(f, 0))) {
			r.report(n, at, "%q is not a number that can be stored", n.Value)
			return nil
		}
		// YAML reads a whole number too large for an integer as a float.
		if wholeNumberText.MatchString(n.Value) && !exact(out) {
			r.report(n, at, "%s cannot be kept exactly: write it as text", n.Value)
			return nil
		}
		return out
	}
	return n.Value
}

// cut keeps one problem from echoing a whole document back.
func cut(s string) string {
	if len(s) <= maxProblemText {
		return s
	}
	return strings.ToValidUTF8(s[:maxProblemText], "") + "..."
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func index(path string, i int) string { return fmt.Sprintf("%s[%d]", path, i) }
