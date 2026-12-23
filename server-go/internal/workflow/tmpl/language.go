package tmpl

import (
	"errors"
	"fmt"
	"regexp/syntax"
	"slices"

	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/parser"
)

// The language is what expr offers minus everything that can make a small
// expression cost a lot: variables, ranges, reduce, repeat, replace, sorting,
// method calls and nested loops. Anything not listed here is refused.

var allowedBuiltins = set(
	"len", "type", "abs", "ceil", "floor", "round", "int", "float", funcString,
	"trim", "trimPrefix", "trimSuffix", "upper", "lower", "split", funcJoin, "indexOf", "lastIndexOf",
	"hasPrefix", "hasSuffix", "max", "min", "mean", "median", "sum", "first", "last", "keys", "values",
	"all", "none", "any", "one", "filter", "map", "find", "findIndex", "findLast", "findLastIndex", "count",
	funcToJSON, "fromJSON", "now", "date", "duration",
)

var roots = set(rootInputs, rootOutputs, rootTasks, rootTrigger, rootExecution)

// Operators whose cost is the product of their two sides, or that build data:
// inside a filter both sides must come from the element or be written out.
var costlyInLoop = set("in", "contains", "startsWith", "endsWith", "+")

const opMatches = "matches" // checked on its own: its pattern is written out

var (
	errSecretName = errors.New("a secret name must be written as text, like secret('NAME')")
	errMap        = errors.New("map can only pick fields, like map(list, .name)")
	errNested     = errors.New("a filter cannot be used inside another")
	errInLoop     = errors.New("inside a filter or test, functions and this operator may only read the element")
)

func set(names ...string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, name := range names {
		out[name] = true
	}
	return out
}

func checkLanguage(expression string) error {
	tree, err := parser.Parse(expression)
	if err != nil {
		return syntaxError(expression, err)
	}
	return check(tree.Node, false)
}

// check walks one node; inLoop is set inside a predicate, which runs once per element.
func check(node ast.Node, inLoop bool) error {
	switch n := node.(type) {
	case nil, *ast.NilNode, *ast.IntegerNode, *ast.FloatNode, *ast.BoolNode, *ast.StringNode, *ast.PointerNode:
		return nil
	case *ast.IdentifierNode:
		if !roots[n.Value] {
			return fmt.Errorf("unknown name %q (use inputs, outputs, tasks, trigger, execution or secret('NAME'))", short(n.Value))
		}
		return nil
	case *ast.BinaryNode:
		return checkBinary(n, inLoop)
	case *ast.CallNode:
		return checkCall(n, inLoop)
	case *ast.BuiltinNode:
		return checkBuiltin(n, inLoop)
	case *ast.PredicateNode:
		return check(n.Node, true)
	case *ast.MemberNode:
		return checkAll(inLoop, n.Node, n.Property)
	}
	children, ok := childrenOf(node)
	if !ok {
		return fmt.Errorf("%T is not allowed in a workflow expression", node)
	}
	return checkAll(inLoop, children...)
}

// childrenOf lists the parts of the node kinds that need no rule of their own.
func childrenOf(node ast.Node) ([]ast.Node, bool) {
	switch n := node.(type) {
	case *ast.UnaryNode:
		return []ast.Node{n.Node}, true
	case *ast.ChainNode:
		return []ast.Node{n.Node}, true
	case *ast.SliceNode:
		return []ast.Node{n.Node, n.From, n.To}, true
	case *ast.ConditionalNode:
		return []ast.Node{n.Cond, n.Exp1, n.Exp2}, true
	case *ast.ArrayNode:
		return n.Nodes, true
	case *ast.MapNode:
		return n.Pairs, true
	case *ast.PairNode:
		return []ast.Node{n.Key, n.Value}, true
	}
	return nil, false
}

func checkAll(inLoop bool, nodes ...ast.Node) error {
	for _, n := range nodes {
		if err := check(n, inLoop); err != nil {
			return err
		}
	}
	return nil
}

func checkBinary(n *ast.BinaryNode, inLoop bool) error {
	switch {
	case n.Operator == "..":
		return errors.New("ranges are not allowed")
	case n.Operator == opMatches:
		if err := checkPattern(n.Right); err != nil {
			return err
		}
		if inLoop && !local(n.Left) {
			return errInLoop
		}
	case inLoop && costlyInLoop[n.Operator] && (!local(n.Left) || !local(n.Right)):
		return errInLoop
	}
	return checkAll(inLoop, n.Left, n.Right)
}

func isText(n ast.Node) bool {
	_, ok := n.(*ast.StringNode)
	return ok
}

const (
	maxPatternBytes = 128
	maxRepeat       = 100
)

// checkPattern keeps the pattern of matches cheap to compile: the server compiles
// it when a workflow is saved.
func checkPattern(n ast.Node) error {
	text, ok := n.(*ast.StringNode)
	if !ok {
		return errors.New("the pattern of matches must be written as text")
	}
	if len(text.Value) > maxPatternBytes {
		return fmt.Errorf("the pattern of matches is longer than %d bytes", maxPatternBytes)
	}
	pattern, err := syntax.Parse(text.Value, syntax.Perl)
	if err != nil {
		return errors.New("the pattern of matches is not valid")
	}
	if repeatsTooMuch(pattern) {
		return fmt.Errorf("the pattern of matches repeats more than %d times", maxRepeat)
	}
	return nil
}

func repeatsTooMuch(p *syntax.Regexp) bool {
	if p.Op == syntax.OpRepeat && (p.Min > maxRepeat || p.Max > maxRepeat) {
		return true
	}
	return slices.ContainsFunc(p.Sub, repeatsTooMuch)
}

// checkCall allows the functions this package adds, and no other call.
func checkCall(n *ast.CallNode, inLoop bool) error {
	callee, ok := n.Callee.(*ast.IdentifierNode)
	if !ok {
		return errors.New("this call is not allowed")
	}
	if callee.Value != funcSecret {
		return fmt.Errorf("the function %q is not allowed", short(callee.Value))
	}
	if inLoop {
		return errInLoop
	}
	if len(n.Arguments) != 1 || !isText(n.Arguments[0]) {
		return errSecretName
	}
	return nil
}

func checkBuiltin(n *ast.BuiltinNode, inLoop bool) error {
	if !allowedBuiltins[n.Name] {
		return fmt.Errorf("the function %q is not allowed", n.Name)
	}
	loops := slices.ContainsFunc(n.Arguments, isPredicate)
	switch {
	case inLoop && loops:
		return errNested
	case inLoop && slices.ContainsFunc(n.Arguments, func(a ast.Node) bool { return !local(a) }):
		return errInLoop
	case n.Name == "map" && loops && !picksField(n.Arguments[1]):
		return errMap
	}
	return checkAll(inLoop, n.Arguments...)
}

func isPredicate(n ast.Node) bool {
	_, ok := n.(*ast.PredicateNode)
	return ok
}

// picksField is a predicate that returns a part of the element and nothing new.
func picksField(n ast.Node) bool {
	predicate, ok := n.(*ast.PredicateNode)
	if !ok {
		return false
	}
	node := predicate.Node
	for {
		switch v := node.(type) {
		case *ast.ChainNode:
			node = v.Node
		case *ast.MemberNode:
			switch v.Property.(type) {
			case *ast.StringNode, *ast.IntegerNode:
				node = v.Node
			default:
				return false
			}
		case *ast.PointerNode:
			return true
		default:
			return false
		}
	}
}

// local reports a value made only of the element and what is written out.
func local(node ast.Node) bool {
	switch n := node.(type) {
	case nil, *ast.NilNode, *ast.IntegerNode, *ast.FloatNode, *ast.BoolNode, *ast.StringNode, *ast.PointerNode:
		return true
	case *ast.MemberNode:
		return local(n.Node) && local(n.Property)
	case *ast.BinaryNode:
		return local(n.Left) && local(n.Right)
	case *ast.BuiltinNode:
		return !slices.ContainsFunc(n.Arguments, func(a ast.Node) bool { return !local(a) })
	}
	children, ok := childrenOf(node)
	return ok && !slices.ContainsFunc(children, func(a ast.Node) bool { return !local(a) })
}

// short keeps a name in an error message to a name's length.
func short(name string) string {
	if len(name) > 32 {
		return name[:32] + "..."
	}
	return name
}
