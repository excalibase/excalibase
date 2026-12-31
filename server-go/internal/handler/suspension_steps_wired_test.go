package handler

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const servicePackage = "github.com/excalibase/provisioning-poc/internal/service"

// killedSteps are the serving steps around which TestSuspensionIsFinishedAfterADeathAtEveryStep kills the server.
var killedSteps = []string{"NewSuspendedSites", "NewSuspendedWorkloads", "NewSuspendedEndpoints"}

// wiredSteps names the constructors given to AddServingSteps in one file, and every mention of it that is anything but
// a plain call with constructors of killedSteps: what cannot be read here is never passed over.
func wiredSteps(file *ast.File, at func(ast.Node) string) (wired, strange []string) {
	plain := map[*ast.Ident]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		if definesAddServingSteps(file, n) {
			return false
		}
		if call, method := callOfAddServingSteps(n); call != nil {
			plain[method] = true
			names, odd := argumentsOf(file, call, at)
			wired, strange = append(wired, names...), append(strange, odd...)
		}
		return true
	})
	ast.Inspect(file, func(n ast.Node) bool {
		if definesAddServingSteps(file, n) {
			return false
		}
		strange = append(strange, otherWiring(file, n, plain, at)...)
		return true
	})
	return wired, strange
}

func definesAddServingSteps(file *ast.File, n ast.Node) bool {
	fn, ok := n.(*ast.FuncDecl)
	return ok && file.Name.Name == "adminconsole" && fn.Name.Name == "AddServingSteps"
}

func callOfAddServingSteps(n ast.Node) (*ast.CallExpr, *ast.Ident) {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return nil, nil
	}
	method, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || method.Sel.Name != "AddServingSteps" {
		return nil, nil
	}
	return call, method.Sel
}

func argumentsOf(file *ast.File, call *ast.CallExpr, at func(ast.Node) string) (wired, strange []string) {
	if call.Ellipsis != token.NoPos {
		strange = append(strange, at(call)+": a list is passed")
	}
	for _, arg := range call.Args {
		if name := serviceConstructor(file, arg); slices.Contains(killedSteps, name) {
			wired = append(wired, name)
		} else {
			strange = append(strange, at(arg)+": not a constructor of killedSteps")
		}
	}
	return wired, strange
}

// otherWiring names a mention of AddServingSteps that is no plain call, and steps set beside it.
func otherWiring(file *ast.File, n ast.Node, plain map[*ast.Ident]bool, at func(ast.Node) string) (strange []string) {
	switch n := n.(type) {
	case *ast.Ident:
		if n.Name == "AddServingSteps" && !plain[n] {
			strange = append(strange, at(n)+": AddServingSteps is not called plainly")
		}
	case *ast.AssignStmt:
		for _, left := range n.Lhs {
			if field, ok := left.(*ast.SelectorExpr); ok && file.Name.Name == "adminconsole" && field.Sel.Name == "steps" {
				strange = append(strange, at(n)+": the steps are set beside AddServingSteps")
			}
		}
	}
	return strange
}

// serviceConstructor is the function of the service package an argument calls, whatever name the file imports it by.
func serviceConstructor(file *ast.File, arg ast.Expr) string {
	call, ok := arg.(*ast.CallExpr)
	if !ok {
		return ""
	}
	fn, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	pkg, ok := fn.X.(*ast.Ident)
	if !ok || pkg.Obj != nil {
		return ""
	}
	for _, imported := range file.Imports {
		path, _ := strconv.Unquote(imported.Path.Value)
		name := filepath.Base(path)
		if imported.Name != nil {
			name = imported.Name.Name
		}
		if name == pkg.Name && path == servicePackage {
			return fn.Sel.Name
		}
	}
	return ""
}

func TestEveryServingStepIsOneTheServerIsKilledAround(t *testing.T) {
	wired := map[string]bool{}
	files := token.NewFileSet()
	err := filepath.WalkDir("../..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(files, path, nil, 0)
		if err != nil {
			return err
		}
		names, strange := wiredSteps(file, func(n ast.Node) string { return files.Position(n.Pos()).String() })
		for _, name := range names {
			wired[name] = true
		}
		for _, what := range strange {
			t.Errorf("%s. Give AddServingSteps the constructor itself and add it to killedSteps and productionSteps", what)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range killedSteps {
		if !wired[name] {
			t.Errorf("%s is killed around but wired nowhere", name)
		}
	}
}

// The ways another person may write it: each is either read right or red.
func TestTheGuardOfTheServingStepsKnowsEverySpelling(t *testing.T) {
	imports := "package main\nimport (\"" + servicePackage + "\"; svc \"" + servicePackage + "\"; \"x/realtime\")\nfunc f() { "
	for body, good := range map[string]bool{
		"s.AddServingSteps(service.NewSuspendedSites(a))":                                       true,
		"s.AddServingSteps(\n service.NewSuspendedSites(a),\n svc.NewSuspendedWorkloads(b),\n)": true,
		"s.AddServingSteps(realtime.NewSuspendedChannels(a))":                                   false,
		"s.AddServingSteps(realtime.NewSuspendedSites(a))":                                      false,
		"s.AddServingSteps(service.NewSuspendedChannels(a))":                                    false,
		"s.AddServingSteps(service.NewSuspendedSites(a), realtime.Channels{})":                  false,
		"step := service.NewSuspendedSites(a); s.AddServingSteps(step)":                         false,
		"s.AddServingSteps(steps...)":                                                           false,
		"add := s.AddServingSteps; add(realtime.NewSuspendedChannels(a))":                       false,
		"(*T).AddServingSteps(s, realtime.NewSuspendedChannels(a))":                             false,
		"var a interface{ AddServingSteps(...any) } = s; use(a)":                                false,
		"s.AddServingSteps(newChannels())":                                                      false,
		"service := realtime.New(); s.AddServingSteps(service.NewSuspendedSites(a))":            false,
	} {
		file, err := parser.ParseFile(token.NewFileSet(), "x.go", imports+body+" }", 0)
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if _, strange := wiredSteps(file, func(ast.Node) string { return "x" }); (len(strange) == 0) != good {
			t.Errorf("%s: %v, want good = %v", body, strange, good)
		}
	}
	file, err := parser.ParseFile(token.NewFileSet(), "x.go", "package adminconsole\nfunc (s *S) f() { s.steps = append(s.steps, x) }", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, strange := wiredSteps(file, func(ast.Node) string { return "x" }); len(strange) != 1 {
		t.Errorf("a step added inside the package: %v", strange)
	}
}
