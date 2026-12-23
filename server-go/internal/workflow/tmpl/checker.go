package tmpl

import (
	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/parser"
)

// What the server compiles for one definition.
const (
	maxDefinitionExpressions = 1000
	maxDefinitionPatterns    = 20
)

// Checker refuses the templates of one definition that would not render, without
// the values, and bounds what compiling them costs in all. It only compiles.
type Checker struct {
	expressions, patterns int
}

// NewChecker makes the checker of one definition.
func NewChecker() *Checker { return &Checker{} }

// Check reports what would stop a template from rendering.
func (c *Checker) Check(src string) error {
	_, expressions, err := blocks(src)
	if err != nil {
		return err
	}
	opts := newRenderer(Scope{}).options
	for i, expression := range expressions {
		if !c.spend(expression) {
			return ErrTooLarge
		}
		if _, err := compile(expression, opts); err != nil {
			return &ExpressionError{Number: i + 1, Cause: err}
		}
	}
	return nil
}

// CheckCondition is Check for run_if and if conditions. Without braces the
// text itself would be the value, and it would always be true.
func (c *Checker) CheckCondition(src string) error {
	if _, ok := single(src); !ok {
		return errCondition
	}
	return c.Check(src)
}

// spend counts an expression before it is compiled.
func (c *Checker) spend(expression string) bool {
	if tree, err := parser.Parse(expression); err == nil {
		ast.Walk(&tree.Node, c)
	}
	c.expressions++
	return c.expressions <= maxDefinitionExpressions && c.patterns <= maxDefinitionPatterns
}

// Visit counts the patterns.
func (c *Checker) Visit(node *ast.Node) {
	if binary, ok := (*node).(*ast.BinaryNode); ok && binary.Operator == opMatches {
		c.patterns++
	}
}

// Check is a Checker's Check for a template on its own.
func Check(src string) error { return NewChecker().Check(src) }

// CheckCondition is a Checker's CheckCondition for a condition on its own.
func CheckCondition(src string) error { return NewChecker().CheckCondition(src) }
