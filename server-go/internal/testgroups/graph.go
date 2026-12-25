package testgroups

import (
	"go/ast"
	"go/token"
	"strconv"
	"strings"
)

// symbol is a top-level declaration: a function, a method name, a variable or a constant.
type symbol struct{ dir, name string }

// node is what one symbol does itself and which symbols it names.
type node struct {
	facts facts
	refs  []symbol
}

type graph map[symbol]*node

// helperFile says whether the walk follows into a file: test code and test helpers, never the code
// under test, whose container starts the test replaces or not.
func helperFile(source *file) bool {
	return source.isTest || strings.HasPrefix(source.dir, "./internal/testutil/") ||
		strings.Contains(source.buildLine, "integration")
}

func buildGraph(files []*file, index int, module string) graph {
	result := graph{}
	for _, source := range files {
		if !source.inBuild[index] || !helperFile(source) {
			continue
		}
		imports := importsOf(source.syntax)
		for _, declaration := range source.syntax.Decls {
			for name, body := range declared(declaration) {
				key := symbol{source.dir, name}
				if result[key] == nil {
					result[key] = &node{}
				}
				result[key].read(body, source.dir, imports, module)
			}
		}
	}
	return result
}

func declared(declaration ast.Decl) map[string]ast.Node {
	found := map[string]ast.Node{}
	switch d := declaration.(type) {
	case *ast.FuncDecl:
		found[d.Name.Name] = d
	case *ast.GenDecl:
		if d.Tok != token.VAR && d.Tok != token.CONST {
			return found
		}
		for _, spec := range d.Specs {
			if value, ok := spec.(*ast.ValueSpec); ok {
				for _, name := range value.Names {
					found[name.Name] = value
				}
			}
		}
	}
	return found
}

func importsOf(syntax *ast.File) map[string]string {
	imports := map[string]string{}
	for _, spec := range syntax.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := path[strings.LastIndex(path, "/")+1:]
		if name == "testcontainers-go" {
			name = "testcontainers"
		}
		if spec.Name != nil {
			name = spec.Name.Name
		}
		imports[name] = path
	}
	return imports
}

// read records the facts and references of one declaration's syntax.
func (n *node) read(body ast.Node, dir string, imports map[string]string, module string) {
	ast.Inspect(body, func(current ast.Node) bool {
		n.facts.merge(factsOf(current, imports))
		switch expression := current.(type) {
		case *ast.SelectorExpr:
			return n.selector(expression, dir, imports, module)
		case *ast.Ident:
			n.refs = append(n.refs, symbol{dir, expression.Name})
		}
		return true
	})
}

// selector resolves pkg.Name to that package's symbol and value.Method to a method of this package.
func (n *node) selector(expression *ast.SelectorExpr, dir string, imports map[string]string, module string) bool {
	if qualifier, ok := expression.X.(*ast.Ident); ok {
		if path, isImport := imports[qualifier.Name]; isImport {
			if relative, ours := strings.CutPrefix(path, module+"/"); ours {
				n.refs = append(n.refs, symbol{"./" + relative, expression.Sel.Name})
			}
			return false
		}
	}
	n.refs = append(n.refs, symbol{dir, expression.Sel.Name})
	n.read(expression.X, dir, imports, module)
	return false
}

// reach is the facts of a symbol and of everything it names, directly or not.
func (g graph) reach(start symbol) facts {
	var total facts
	seen := map[symbol]bool{start: true}
	queue := []symbol{start}
	for len(queue) > 0 {
		current := g[queue[0]]
		queue = queue[1:]
		if current == nil {
			continue
		}
		total.merge(current.facts)
		for _, next := range current.refs {
			if !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
	}
	return total
}
