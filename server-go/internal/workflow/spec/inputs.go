package spec

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Input types.
const (
	InputString = "STRING"
	InputInt    = "INT"
	InputFloat  = "FLOAT"
	InputBool   = "BOOL"
	InputJSON   = "JSON"
	InputDate   = "DATE"
	inputFile   = "FILE"
)

// Bounds on what one run may be started with, in bytes of JSON.
const (
	maxInputs          = 100
	maxInputValueBytes = 64 << 10
	maxInputBytes      = 1 << 20
)

const inputsPath = "inputs"

func (r *reader) inputs(n *yaml.Node) []Input {
	items := r.list(n, inputsPath)
	if len(items) > maxInputs {
		r.add(n, inputsPath, "a workflow declares at most %d inputs", maxInputs)
		return nil
	}
	var out []Input
	seen := map[string]bool{}
	for i, item := range items {
		path := index(inputsPath, i)
		in := r.input(item, path)
		if in.ID != "" && seen[in.ID] {
			r.add(item, path, "duplicate input id %q", in.ID)
		}
		seen[in.ID] = true
		out = append(out, in)
	}
	return out
}

func (r *reader) input(n *yaml.Node, path string) Input {
	f := r.fields(n, path, fieldID, fieldType, fieldRequired, BranchDefault)
	if f == nil {
		return Input{}
	}
	in := Input{ID: r.text(f[fieldID], join(path, fieldID)), Type: r.text(f[fieldType], join(path, fieldType))}
	switch {
	case in.ID == "":
		r.add(n, join(path, fieldID), idRequired)
	case !namePattern.MatchString(in.ID):
		r.add(n, join(path, fieldID), "an input id "+nameRule)
	}
	in.Required = r.boolean(f[fieldRequired], join(path, fieldRequired))
	if in.Type == inputFile {
		r.add(n, join(path, fieldType), "FILE inputs are not available yet")
		return in
	}
	if _, ok := coercers[in.Type]; !ok {
		r.add(n, join(path, fieldType), "type must be STRING, INT, FLOAT, BOOL, JSON or DATE")
		return in
	}
	if d := f[BranchDefault]; d != nil {
		value, problem := resolve(in.Type, r.value(d, join(path, BranchDefault)))
		if problem != "" {
			r.add(d, join(path, BranchDefault), "default: %s", problem)
		}
		in.Default = value
	}
	return in
}

// InputError is why a run cannot be started with the given inputs.
type InputError struct{ Problems []Problem }

func (e *InputError) Error() string {
	lines := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		lines[i] = p.String()
	}
	return "invalid inputs: " + strings.Join(lines, "; ")
}

// ResolveInputs checks the given values against the declared ones, converts them
// to their types and fills in defaults. A nil value counts as not given.
func ResolveInputs(d *Definition, given map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(d.Inputs))
	var problems []Problem
	refuse := func(id, message string) {
		problems = append(problems, Problem{Path: join(inputsPath, id), Message: message})
	}
	declared := make(map[string]bool, len(d.Inputs))
	for _, in := range d.Inputs {
		declared[in.ID] = true
		value, problem := given[in.ID], ""
		switch {
		case value != nil:
			value, problem = resolve(in.Type, value)
		case in.Default != nil:
			value, problem = resolveDefault(in)
		case in.Required:
			problem = fieldRequired
		default:
			continue
		}
		if problem != "" {
			refuse(in.ID, problem)
			continue
		}
		out[in.ID] = value
	}
	for _, id := range slices.Sorted(maps.Keys(given)) {
		if !declared[id] && len(problems) < maxProblems {
			refuse(id, "not declared in the workflow's inputs")
		}
	}
	if len(problems) == 0 && jsonSize(out) > maxInputBytes {
		problems = append(problems, Problem{Path: inputsPath, Message: fmt.Sprintf("together they are larger than %d KiB", maxInputBytes>>10)})
	}
	if len(problems) > 0 {
		return nil, &InputError{Problems: problems}
	}
	return out, nil
}

// resolveDefault converts a stored default again: it holds JSON numbers. A JSON
// default is already the value itself; reading a string as JSON a second time
// would change it.
func resolveDefault(in Input) (any, string) {
	if in.Type == InputJSON {
		return in.Default, ""
	}
	return resolve(in.Type, in.Default)
}

// resolve converts one value to its type, or says why it cannot.
func resolve(kind string, value any) (any, string) {
	out, ok := coercers[kind](value)
	if !ok {
		if kind == InputJSON && holdsValue(value) {
			return nil, "holds a number that cannot be kept exactly: write it as text"
		}
		return nil, "must be a " + kind + " value"
	}
	if jsonSize(out) > maxInputValueBytes {
		return nil, fmt.Sprintf("is larger than %d KiB", maxInputValueBytes>>10)
	}
	return out, ""
}

// holdsValue reports a JSON input that reads as a value, so only a number in it
// can have refused it.
func holdsValue(v any) bool {
	text, isText := v.(string)
	return !isText || (json.Valid([]byte(text)) && strings.TrimSpace(text) != "null")
}

// jsonSize is the stored size; a value JSON cannot hold counts as too large.
func jsonSize(v any) int {
	encoded, err := json.Marshal(v)
	if err != nil {
		return math.MaxInt
	}
	return len(encoded)
}

var coercers = map[string]func(any) (any, bool){
	InputString: toString,
	InputInt:    toInt,
	InputFloat:  toFloat,
	InputBool:   toBool,
	InputJSON:   toJSON,
	InputDate:   toDate,
}

func toString(v any) (any, bool) {
	s, ok := v.(string)
	return s, ok
}

// maxExactInt is the largest whole number that survives being stored as JSON
// and read back. 2^53 itself may be a rounded 2^53+1, so it is refused too.
const maxExactInt = 1<<53 - 1

// exact reports a number that will read back as it is.
func exact(v any) bool {
	switch n := v.(type) {
	case int:
		return n >= -maxExactInt && n <= maxExactInt
	case int64:
		return n >= -maxExactInt && n <= maxExactInt
	case uint64:
		return n <= maxExactInt
	case float64:
		return !math.IsNaN(n) && (math.Abs(n) <= maxExactInt || (n != math.Trunc(n) && !math.IsInf(n, 0)))
	}
	return false
}

func toInt(v any) (any, bool) {
	switch n := v.(type) {
	case int:
		return n, exact(n)
	case float64:
		return int(n), n == math.Trunc(n) && exact(n)
	case string:
		i, err := strconv.Atoi(strings.TrimSpace(n))
		return i, err == nil && exact(i)
	}
	return nil, false
}

func toFloat(v any) (any, bool) {
	switch n := v.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case int:
		return float64(n), exact(n)
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return nil, false
}

func toBool(v any) (any, bool) {
	switch b := v.(type) {
	case bool:
		return b, true
	case string:
		parsed, err := strconv.ParseBool(strings.TrimSpace(b))
		return parsed, err == nil
	}
	return nil, false
}

func toDate(v any) (any, bool) {
	s, ok := v.(string)
	if !ok {
		return nil, false
	}
	_, err := time.Parse(time.DateOnly, s)
	return s, err == nil
}

// toJSON takes a structured value as it is and reads text as JSON. A null is
// no value, and a whole number that would be rounded is refused.
func toJSON(v any) (any, bool) {
	text, isText := v.(string)
	if isText {
		decoder := json.NewDecoder(strings.NewReader(text))
		decoder.UseNumber()
		if err := decoder.Decode(&v); err != nil {
			return nil, false
		}
		if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
			return nil, false
		}
	}
	out, ok := keepable(v)
	return out, ok && out != nil
}

// keepable copies a decoded value with its numbers as they will be read back.
func keepable(v any) (any, bool) {
	switch val := v.(type) {
	case nil, bool, string:
		return val, true
	case json.Number:
		return number(val.String())
	case int, int64, uint64, float64:
		return val, exact(val)
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			kept, ok := keepable(item)
			if !ok {
				return nil, false
			}
			out[i] = kept
		}
		return out, true
	case map[string]any:
		out := make(map[string]any, len(val))
		for key, item := range val {
			kept, ok := keepable(item)
			if !ok {
				return nil, false
			}
			out[key] = kept
		}
		return out, true
	}
	return nil, false
}

func number(text string) (any, bool) {
	if wholeNumberText.MatchString(text) {
		i, err := strconv.Atoi(text)
		return i, err == nil && exact(i)
	}
	f, err := strconv.ParseFloat(text, 64)
	return f, err == nil && exact(f)
}
