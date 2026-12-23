// Package tmpl renders the {{ expression }} templates of a workflow. The
// expressions come from customers, so they are evaluated in a child process with
// a memory and time limit (Sandbox); the server itself only compiles them. On top
// of that only a small language is allowed and what it produces is bounded.
package tmpl

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/file"
	"github.com/expr-lang/expr/vm"
)

// Bounds of one renderer, which serves one attempt of one task.
const (
	maxTotalBytes      = 1 << 20   // of everything it renders
	maxValueBytes      = 256 << 10 // of one expression or one string
	maxEvaluations     = 500
	maxNodes           = 100     // of one expression
	maxBlocks          = 100     // of one template
	maxExpressionBytes = 4 << 10 // the server parses them too
	maxBuiltBytes      = 4 << 20 // of everything join, string and toJSON build
)

// ErrTooLarge refuses a template that produces more than a task may hold.
var ErrTooLarge = errors.New("the template produces too much data")

var errCondition = errors.New("a condition must be one {{ expression }}")

// UnknownSecretError names a secret the project does not have.
type UnknownSecretError struct{ Name string }

func (e *UnknownSecretError) Error() string { return fmt.Sprintf("secret %q is not set", e.Name) }

// ExpressionError is why one expression of a template failed. It carries a
// position and a general cause, never the expression or a value: both can hold
// pieces of a secret.
type ExpressionError struct {
	Number int // 1 for the first {{ }} of the template
	Cause  error
}

func (e *ExpressionError) Error() string { return fmt.Sprintf("expression %d: %v", e.Number, e.Cause) }

// Unwrap gives the cause.
func (e *ExpressionError) Unwrap() error { return e.Cause }

var blockPattern = regexp.MustCompile(`(?s)\{\{(.*?)\}\}`)

const (
	openBrace = "{{"

	rootInputs    = "inputs"
	rootOutputs   = "outputs"
	rootTasks     = "tasks"
	rootTrigger   = "trigger"
	rootExecution = "execution"

	funcSecret = "secret"
	funcJoin   = "join"
	funcToJSON = "toJSON"
	funcString = "string"
)

// Scope is what expressions can read. Secrets are reached only by
// secret('NAME').
type Scope struct {
	Inputs    map[string]any    `json:"inputs,omitempty"`
	Outputs   map[string]any    `json:"outputs,omitempty"` // task key -> what it returned
	Tasks     map[string]any    `json:"tasks,omitempty"`   // task key -> {status, error} of tasks that ended
	Trigger   map[string]any    `json:"trigger,omitempty"`
	Execution map[string]any    `json:"execution,omitempty"`
	Secrets   map[string]string `json:"secrets,omitempty"`
}

// renderer renders against one scope and counts what it has produced.
type renderer struct {
	env         map[string]any
	options     []expr.Option
	used        int
	built       int
	evaluations int
	missing     string // the secret the last evaluation asked for and did not find
	refused     error  // why a function of ours stopped the last evaluation
	// watch, when set, is called around each evaluation to bound its time.
	watch func() (stop func())
}

// newRenderer makes a renderer for one attempt of one task.
func newRenderer(s Scope) *renderer {
	r := &renderer{env: map[string]any{
		rootInputs: orEmpty(s.Inputs), rootOutputs: orEmpty(s.Outputs), rootTasks: orEmpty(s.Tasks),
		rootTrigger: orEmpty(s.Trigger), rootExecution: orEmpty(s.Execution),
	}}
	r.options = r.compilerOptions(func(name string) (string, error) {
		value, ok := s.Secrets[name]
		if !ok {
			r.missing = name
			return "", &UnknownSecretError{Name: name}
		}
		return value, nil
	})
	return r
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// compilerOptions switches off constant folding, so compiling never evaluates.
func (r *renderer) compilerOptions(secret func(string) (string, error)) []expr.Option {
	out := []expr.Option{expr.Env(r.env), expr.MaxNodes(maxNodes), expr.Optimize(false), expr.DisableAllBuiltins()}
	for name := range allowedBuiltins {
		if name != funcJoin && name != funcToJSON && name != funcString {
			out = append(out, expr.EnableBuiltin(name))
		}
	}
	return append(out,
		expr.Function(funcSecret, func(params ...any) (any, error) {
			name, ok := params[0].(string)
			if !ok {
				return nil, errSecretName
			}
			return secret(name)
		}, new(func(string) string)),
		expr.Function(funcJoin, r.counted(join)),
		expr.Function(funcToJSON, r.counted(toJSON)),
		expr.Function(funcString, r.counted(toString)),
	)
}

// counted runs one of our building functions and counts what it built.
func (r *renderer) counted(build func(...any) (string, error)) func(...any) (any, error) {
	return func(params ...any) (any, error) {
		out, err := build(params...)
		if r.built += len(out); err == nil && r.built > maxBuiltBytes {
			err = ErrTooLarge
		}
		if err != nil {
			r.refused = err
			return nil, err
		}
		return out, nil
	}
}

// join is the builtin of the same name with a bound: a long separator between
// many parts would otherwise produce gigabytes from a few kilobytes.
func join(params ...any) (string, error) {
	if len(params) < 1 || len(params) > 2 {
		return "", errors.New("join takes a list and an optional separator")
	}
	list := reflect.ValueOf(params[0])
	if list.Kind() != reflect.Slice {
		return "", errors.New("join takes a list")
	}
	separator := ""
	if len(params) == 2 {
		s, ok := params[1].(string)
		if !ok {
			return "", errors.New("the separator of join must be text")
		}
		separator = s
	}
	var out strings.Builder
	for i := range list.Len() {
		part, ok := list.Index(i).Interface().(string)
		if !ok {
			return "", errors.New("join takes a list of text")
		}
		between := separator
		if i == 0 {
			between = ""
		}
		if out.Len()+len(between)+len(part) > maxValueBytes {
			return "", ErrTooLarge
		}
		out.WriteString(between)
		out.WriteString(part)
	}
	return out.String(), nil
}

// toJSON writes compact JSON: indentation grows with the square of the nesting.
// The size is checked first: each round of toJSON doubles the backslashes.
func toJSON(params ...any) (string, error) {
	if len(params) != 1 {
		return "", errors.New("toJSON takes one value")
	}
	if _, err := measure(params[0]); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(params[0])
	if err != nil {
		return "", errors.New("toJSON cannot write this value")
	}
	return string(encoded), nil
}

// toString is string() with the same size check.
func toString(params ...any) (string, error) {
	if len(params) != 1 {
		return "", errors.New("string takes one value")
	}
	if s, ok := params[0].(string); ok {
		return s, nil
	}
	if _, err := measure(params[0]); err != nil {
		return "", err
	}
	return fmt.Sprint(params[0]), nil
}

// compile answers errors that name a position, never the expression's text.
func compile(expression string, opts []expr.Option) (*vm.Program, error) {
	if err := checkLanguage(expression); err != nil {
		return nil, err
	}
	program, err := expr.Compile(expression, opts...)
	if err != nil {
		return nil, syntaxError(expression, err)
	}
	return program, nil
}

func syntaxError(expression string, err error) error {
	if strings.Contains(err.Error(), "maximum allowed nodes") {
		return errors.New("the expression is too long")
	}
	// A }} inside quotes ends the block early and leaves a quote open.
	if strings.Count(expression, `"`)%2 == 1 || strings.Count(expression, "'")%2 == 1 {
		return errors.New("a quote is not closed; }} inside a string is not supported")
	}
	var at *file.Error
	if errors.As(err, &at) {
		return fmt.Errorf("syntax or type error at line %d, column %d", at.Line, at.Column+1)
	}
	return errors.New("syntax or type error")
}

// runtimeCauses are the general causes told apart; the library's own message
// quotes the values it was working on.
var runtimeCauses = []struct{ prefix, cause string }{
	{"memory budget", "it uses too much memory"},
	{"index out of range", "an index is out of range"},
	{"invalid operation", "the values have the wrong types"},
	{"cannot fetch", "a value has no such field"},
	{"cannot get", "a value has no such field"},
}

func runtimeError(err error) error {
	message := err.Error()
	var at *file.Error
	column := 0
	if errors.As(err, &at) {
		message, column = at.Message, at.Column+1
	}
	for _, c := range runtimeCauses {
		if strings.HasPrefix(message, c.prefix) {
			return fmt.Errorf("%s (column %d)", c.cause, column)
		}
	}
	return fmt.Errorf("it could not be evaluated (column %d)", column)
}

// blocks splits a template into its literal parts and expressions:
// literals[i] comes before expressions[i], and the last literal ends it.
func blocks(src string) (literals, expressions []string, err error) {
	if len(src) > maxValueBytes || strings.Count(src, openBrace) > maxBlocks {
		return nil, nil, ErrTooLarge
	}
	last := 0
	for _, at := range blockPattern.FindAllStringSubmatchIndex(src, -1) {
		literals = append(literals, src[last:at[0]])
		expression := strings.TrimSpace(src[at[2]:at[3]])
		if len(expression) > maxExpressionBytes {
			return nil, nil, ErrTooLarge
		}
		expressions = append(expressions, expression)
		last = at[1]
	}
	literals = append(literals, src[last:])
	if strings.Contains(literals[len(literals)-1], openBrace) {
		return nil, nil, errors.New("a {{ is never closed")
	}
	return literals, expressions, nil
}

// single returns the expression of a template that is exactly one block.
func single(src string) (string, bool) {
	literals, expressions, err := blocks(strings.TrimSpace(src))
	if err != nil || len(expressions) != 1 || literals[0] != "" || literals[1] != "" {
		return "", false
	}
	return expressions[0], true
}

// Check reports what would stop a template from rendering, without the values,
// so a broken one is refused when the workflow is saved. It only compiles.
func Check(src string) error {
	_, expressions, err := blocks(src)
	if err != nil {
		return err
	}
	opts := newRenderer(Scope{}).options
	for i, expression := range expressions {
		if _, err := compile(expression, opts); err != nil {
			return &ExpressionError{Number: i + 1, Cause: err}
		}
	}
	return nil
}

// CheckCondition is Check for run_if and if conditions. Without braces the
// text itself would be the value, and it would always be true.
func CheckCondition(src string) error {
	if _, ok := single(src); !ok {
		return errCondition
	}
	return Check(src)
}

// eval runs one expression and checks its result can be stored.
func (r *renderer) eval(number int, expression string) (any, int, error) {
	fail := func(cause error) (any, int, error) {
		return nil, 0, &ExpressionError{Number: number, Cause: cause}
	}
	if r.evaluations++; r.evaluations > maxEvaluations {
		return nil, 0, ErrTooLarge
	}
	if r.watch != nil {
		defer r.watch()()
	}
	program, err := compile(expression, r.options)
	if err != nil {
		return fail(err)
	}
	r.missing, r.refused = "", nil
	out, err := expr.Run(program, r.env)
	switch {
	case r.missing != "":
		return nil, 0, &UnknownSecretError{Name: r.missing}
	case r.refused != nil:
		return fail(r.refused)
	case err != nil:
		return fail(runtimeError(err))
	}
	size, err := measure(out)
	if err != nil {
		return fail(err)
	}
	return out, size, nil
}

// spend counts size against the renderer's budget.
func (r *renderer) spend(size int) error {
	r.used += size
	if size > maxValueBytes || r.used > maxTotalBytes {
		return ErrTooLarge
	}
	return nil
}

// String renders every block of src into text. A missing value renders empty.
func (r *renderer) String(src string) (string, error) {
	literals, expressions, err := blocks(src)
	if err != nil {
		return "", err
	}
	if len(expressions) == 0 {
		return src, r.spend(len(src))
	}
	var out strings.Builder
	for i, expression := range expressions {
		value, size, err := r.eval(i+1, expression)
		if err != nil {
			return "", err
		}
		out.WriteString(literals[i])
		if out.Len()+size > maxValueBytes+quoteBytes {
			return "", ErrTooLarge
		}
		if value != nil {
			out.WriteString(plain(value))
		}
	}
	out.WriteString(literals[len(literals)-1])
	return out.String(), r.spend(out.Len())
}

// Value renders every string inside v and returns a copy. A string that is one
// block keeps the type of its expression: a list stays a list.
func (r *renderer) Value(v any) (any, error) {
	switch val := v.(type) {
	case string:
		return r.text(val)
	case map[string]any:
		out := make(map[string]any, len(val))
		for key, item := range val {
			rendered, err := r.Value(item)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", key, err)
			}
			out[key] = rendered
		}
		return out, nil
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			rendered, err := r.Value(item)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			out[i] = rendered
		}
		return out, nil
	}
	return v, nil
}

func (r *renderer) text(src string) (any, error) {
	expression, one := single(src)
	if !one {
		return r.String(src)
	}
	value, size, err := r.eval(1, expression)
	if err != nil || value == nil {
		return "", err
	}
	return value, r.spend(size)
}

var falseTexts = map[string]bool{"": true, "false": true, "0": true, "no": true, "off": true, "null": true, "nil": true}

// Truthy evaluates a condition.
func (r *renderer) Truthy(src string) (bool, error) {
	expression, ok := single(src)
	if !ok {
		return false, errCondition
	}
	value, _, err := r.eval(1, expression)
	if err != nil || value == nil {
		return false, err
	}
	switch v := value.(type) {
	case bool:
		return v, nil
	case string:
		return !falseTexts[v], nil
	case int:
		return v != 0, nil
	case float64:
		return v != 0, nil
	}
	return true, nil
}

// plain writes a value into text; a number is never written with an exponent.
func plain(value any) string {
	if f, ok := value.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprint(value)
}
