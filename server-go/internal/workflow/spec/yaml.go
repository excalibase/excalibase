package spec

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Bounds on the document itself, checked before anything is read from it.
const (
	MaxSourceBytes = 256 << 10
	maxDepth       = 32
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

func (r *reader) add(n *yaml.Node, path, format string, args ...any) {
	if len(r.problems) >= maxProblems {
		return
	}
	line := 0
	if n != nil {
		line = n.Line
	}
	r.problems = append(r.problems, Problem{Line: line, Path: path, Message: fmt.Sprintf(format, args...)})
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
	for _, child := range n.Content {
		if !r.shape(child, depth+1) {
			return false
		}
	}
	return true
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
func (r *reader) value(n *yaml.Node, path string) any {
	switch n.Kind {
	case yaml.MappingNode:
		nodes, keys := r.pairs(n, path)
		out := make(map[string]any, len(keys))
		for _, key := range keys {
			out[key] = r.value(nodes[key], join(path, key))
		}
		return out
	case yaml.SequenceNode:
		out := make([]any, len(n.Content))
		for i, item := range n.Content {
			out[i] = r.value(item, index(path, i))
		}
		return out
	}
	return r.scalar(n, path)
}

func (r *reader) scalar(n *yaml.Node, path string) any {
	switch n.Tag {
	case tagNull:
		return nil
	case tagBool, tagInt, tagFloat:
		var out any
		err := n.Decode(&out)
		if f, isFloat := out.(float64); err != nil || (isFloat && (math.IsNaN(f) || math.IsInf(f, 0))) {
			r.add(n, path, "%q is not a number that can be stored", n.Value)
			return nil
		}
		return out
	}
	return n.Value
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func index(path string, i int) string { return fmt.Sprintf("%s[%d]", path, i) }
