package testgroups

import (
	"go/ast"
	"slices"
	"strconv"
	"strings"
)

// facts is what code was seen to do: start a container.
type facts struct{ starts bool }

func (f *facts) merge(other facts) { f.starts = f.starts || other.starts }

const (
	testcontainersPath = "github.com/testcontainers/testcontainers-go"
	dockerClientPath   = "github.com/docker/docker/client"
)

var containerTools = []string{"docker", "podman", "k3d", "kind"}

func factsOf(current ast.Node, imports map[string]string) facts {
	switch n := current.(type) {
	case *ast.SelectorExpr:
		return selectorFacts(n, imports)
	case *ast.CallExpr:
		return facts{starts: runsContainerTool(n, imports)}
	case *ast.CompositeLit:
		// A docker client with no host talks to the machine's own engine.
		return facts{starts: len(n.Elts) == 0 && typeName(n.Type) == "DockerClientOptions"}
	}
	return facts{}
}

func selectorFacts(selector *ast.SelectorExpr, imports map[string]string) facts {
	name := selector.Sel.Name
	qualifier, ok := selector.X.(*ast.Ident)
	if !ok {
		return facts{}
	}
	path := imports[qualifier.Name]
	switch {
	case strings.HasPrefix(path, testcontainersPath):
		return facts{starts: name == "Run" || name == "GenericContainer" || name == "RunContainer" ||
			name == "New" && strings.HasSuffix(path, "/network")}
	case path == dockerClientPath:
		return facts{starts: name == "FromEnv"}
	}
	return facts{}
}

// runsContainerTool is exec.Command or exec.CommandContext naming a container tool.
func runsContainerTool(call *ast.CallExpr, imports map[string]string) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	qualifier, ok := selector.X.(*ast.Ident)
	if !ok || imports[qualifier.Name] != "os/exec" {
		return false
	}
	program := 0
	if selector.Sel.Name == "CommandContext" {
		program = 1
	}
	if len(call.Args) <= program {
		return false
	}
	literal, ok := call.Args[program].(*ast.BasicLit)
	if !ok {
		return false
	}
	value, err := strconv.Unquote(literal.Value)
	return err == nil && slices.Contains(containerTools, value)
}

func typeName(expression ast.Expr) string {
	switch t := expression.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.SelectorExpr:
		return t.Sel.Name
	}
	return ""
}
