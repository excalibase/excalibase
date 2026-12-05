package containerstart

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A test or test helper that starts a container outside Start gets no retry when Docker loses the port race
// ("address already in use"), and that flake fails the whole CI run. Every start in a Go file
// must sit inside the function passed to containerstart.Start.
func TestEveryTestContainerStartGoesThroughStart(t *testing.T) {
	offenders, err := unguardedStarts("../../..")
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) > 0 {
		t.Fatalf("these start a container without containerstart.Start:\n%s", strings.Join(offenders, "\n"))
	}
}

func TestGuardFlagsAStartOutsideStart(t *testing.T) {
	const head = "package x\nimport (\n\"github.com/excalibase/provisioning-poc/internal/testutil/containerstart\"\ntcpg \"github.com/testcontainers/testcontainers-go/modules/postgres\"\n\"github.com/testcontainers/testcontainers-go\"\n)\n"
	cases := map[string]string{
		"module Run":                      head + "func a() { _, _ = tcpg.Run(nil, \"x\") }\n",
		"GenericContainer":                head + "func a() { _, _ = testcontainers.GenericContainer(nil, testcontainers.GenericContainerRequest{}) }\n",
		"beside a wrapped start":          head + "func a() { _, _ = containerstart.Start(nil, func() (int, error) { return 0, nil }, nil); _, _ = tcpg.Run(nil, \"y\") }\n",
		"start in the terminate argument": head + "func a() { _, _ = containerstart.Start(nil, func() (int, error) { return 0, nil }, func() { _, _ = tcpg.Run(nil, \"x\") }) }\n",
		"function value":                  head + "func a() { run := tcpg.Run; _, _ = run(nil, \"x\") }\n",
		"dot import":                      "package x\nimport . \"github.com/testcontainers/testcontainers-go/modules/postgres\"\nfunc a() { _, _ = Run(nil, \"x\") }\n",
		"stored inside Start":             head + "func a() { _, _ = containerstart.Start(nil, func() (int, error) { run := tcpg.Run; _, err := run(nil, \"x\"); return 0, err }, nil) }\n",
		"closure not given to Start":      head + "func a() { f := func() { _, _ = tcpg.Run(nil, \"x\") }; f() }\n",
	}
	for name, source := range cases {
		if found := scanSource(t, source); len(found) != 1 {
			t.Errorf("%s: want one offender, got %v", name, found)
		}
	}
}

func TestGuardAcceptsAStartInsideStart(t *testing.T) {
	const source = "package x\nimport (\n\"github.com/excalibase/provisioning-poc/internal/testutil/containerstart\"\ntcpg \"github.com/testcontainers/testcontainers-go/modules/postgres\"\n)\nfunc a() { _, _ = containerstart.Start(nil, func() (int, error) { _, err := tcpg.Run(nil, \"x\"); return 0, err }, nil) }\n"
	if found := scanSource(t, source); len(found) != 0 {
		t.Fatalf("a start inside Start must pass, got %v", found)
	}
}

func scanSource(t *testing.T, source string) []string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "case_test.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	found, err := unguardedStarts(dir)
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// unguardedStarts lists file:line of every testcontainers Run, GenericContainer or RunContainer
// call under root, in Go files outside this package, that is not inside a function literal
// passed to containerstart.Start.
func unguardedStarts(root string) ([]string, error) {
	var offenders []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || isOwnPackage(path) {
			return err
		}
		fileSet := token.NewFileSet()
		parsed, err := parser.ParseFile(fileSet, path, nil, 0)
		if err != nil {
			return err
		}
		aliases := testcontainersAliases(parsed)
		if len(aliases) == 0 {
			return nil
		}
		if aliases["."] {
			offenders = append(offenders, fileSet.Position(parsed.Pos()).String()+" dot-imports testcontainers")
		}
		for _, start := range startsOutsideStart(parsed, aliases) {
			offenders = append(offenders, fileSet.Position(start).String())
		}
		return nil
	})
	return offenders, err
}

func isOwnPackage(path string) bool {
	return strings.Contains(filepath.ToSlash(path), "/containerstart/")
}

// startsOutsideStart walks the file keeping the stack of enclosing nodes. A start is a reference
// to a testcontainers Run, GenericContainer or RunContainer: it counts as wrapped only when it is
// called directly inside a function literal that is the second argument of a Start call. Storing
// the function in a variable, or dot-importing the package, therefore cannot hide a start.
func startsOutsideStart(parsed *ast.File, aliases map[string]bool) []token.Pos {
	var found []token.Pos
	var stack []ast.Node
	ast.Inspect(parsed, func(node ast.Node) bool {
		if node == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, node)
		if selector, ok := node.(*ast.SelectorExpr); ok && isStartReference(selector, aliases) && !(calledDirectly(stack) && insideStart(stack)) {
			found = append(found, selector.Pos())
		}
		return true
	})
	return found
}

func isStartReference(selector *ast.SelectorExpr, aliases map[string]bool) bool {
	ident, ok := selector.X.(*ast.Ident)
	if !ok || !aliases[ident.Name] {
		return false
	}
	name := selector.Sel.Name
	return name == "Run" || name == "GenericContainer" || name == "RunContainer"
}

// calledDirectly is true when the selector on top of the stack is the function of its parent call.
func calledDirectly(stack []ast.Node) bool {
	if len(stack) < 2 {
		return false
	}
	call, ok := stack[len(stack)-2].(*ast.CallExpr)
	return ok && call.Fun == stack[len(stack)-1]
}

func qualifiedCall(call *ast.CallExpr) (qualifier, name string, ok bool) {
	selector, isSelector := call.Fun.(*ast.SelectorExpr)
	if !isSelector {
		return "", "", false
	}
	ident, isIdent := selector.X.(*ast.Ident)
	if !isIdent {
		return "", "", false
	}
	return ident.Name, selector.Sel.Name, true
}

// insideStart is true when some function literal on the stack is a second argument of a
// containerstart.Start call that is also on the stack.
func insideStart(stack []ast.Node) bool {
	for index, node := range stack {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			continue
		}
		if qualifier, name, ok := qualifiedCall(call); !ok || qualifier != "containerstart" || name != "Start" {
			continue
		}
		if len(call.Args) < 2 {
			continue
		}
		if literal, ok := call.Args[1].(*ast.FuncLit); ok && contains(stack[index+1:], literal) {
			return true
		}
	}
	return false
}

func contains(nodes []ast.Node, target ast.Node) bool {
	for _, node := range nodes {
		if node == target {
			return true
		}
	}
	return false
}

func testcontainersAliases(parsed *ast.File) map[string]bool {
	aliases := map[string]bool{}
	for _, spec := range parsed.Imports {
		importPath := strings.Trim(spec.Path.Value, `"`)
		if !strings.HasPrefix(importPath, "github.com/testcontainers/testcontainers-go") {
			continue
		}
		name := filepath.Base(importPath)
		if name == "testcontainers-go" {
			name = "testcontainers"
		}
		if spec.Name != nil {
			name = spec.Name.Name
		}
		aliases[name] = true
	}
	return aliases
}
