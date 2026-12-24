package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// TestEveryMountedRouteHasAPolicyRow sees only what its router mounts. A route
// mounted behind a dependency that router does not wire would be seen by
// nothing, and on a real server the policy gate answers it 404 (EXC-1221). So
// the source says what mounting depends on, and the coverage router must have it.

// mountConditions are the dependencies asked through a method, by the text of
// the call.
var mountConditions = map[string]func(*handlerDeps) bool{
	"d.fnHandler.RevokedKeys()": func(d *handlerDeps) bool { return d.fnHandler.RevokedKeys() != nil },
}

// fieldAt follows a dotted field path; anything that is not a plain field of a
// struct comes back invalid.
func fieldAt(value reflect.Value, path string) reflect.Value {
	for _, name := range strings.Split(path, ".") {
		if value.Kind() != reflect.Struct {
			return reflect.Value{}
		}
		value = value.FieldByName(name)
	}
	return value
}

// routerSources parses the server's own files and returns the functions that
// mount routes: those given a chi.Router, and buildRouter.
func routerSources(t *testing.T) []*ast.FuncDecl {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var mounting []*ast.FuncDecl
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil && (fn.Name.Name == "buildRouter" || takesRouter(fn)) {
				mounting = append(mounting, fn)
			}
		}
	}
	return mounting
}

func takesRouter(fn *ast.FuncDecl) bool {
	for _, param := range fn.Type.Params.List {
		if text(param.Type) == "chi.Router" {
			return true
		}
	}
	return false
}

// text writes the selectors and calls of an expression, arguments left out.
func text(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return text(e.X) + "." + e.Sel.Name
	case *ast.CallExpr:
		return text(e.Fun) + "()"
	}
	return "?"
}

// nilAsked lists what of the handler dependencies a condition compares with nil.
func nilAsked(fn *ast.FuncDecl) (asked []string) {
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		compared, ok := node.(*ast.BinaryExpr)
		if !ok || (compared.Op != token.EQL && compared.Op != token.NEQ) || text(compared.Y) != "nil" {
			return true
		}
		if asks := text(compared.X); strings.HasPrefix(asks, "d.") {
			asked = append(asked, asks)
		}
		return true
	})
	return asked
}

func TestTheCoverageRouterHasEveryDependencyMountingAsksFor(t *testing.T) {
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	deps := policyDeps(t, fakestore.NewInstances(), platform, edgefn.NewFunctionStore(t.TempDir()))
	// Nil on purpose: these add middleware or a check, never a route.
	notRoutes := map[string]bool{"d.iamEnforce": true, "d.accountDelete.stuckAccounts": true}
	fields := reflect.ValueOf(*deps)
	seen := 0
	for _, fn := range routerSources(t) {
		for _, asked := range nilAsked(fn) {
			seen++
			field := fieldAt(fields, strings.TrimPrefix(asked, "d."))
			held, known := mountConditions[asked]
			switch {
			case notRoutes[asked]:
			case known && held(deps):
			case !known && field.IsValid() && !field.IsZero():
			default:
				t.Errorf("%s mounts depending on %s, which the coverage router does not have: wire it in policyDeps "+
					"(or list it in mountConditions), else a route behind it needs no policy row to pass the tests", fn.Name.Name, asked)
			}
		}
	}
	if seen < 5 {
		t.Fatalf("found only %d conditions: the guard no longer reads the router's sources", seen)
	}
}

// wholePath reads a call that mounts a whole path, such as r.Get("/api/x", h).
func wholePath(node ast.Node) (method, path string, ok bool) {
	methods := map[string]string{"Get": "GET", "Post": "POST", "Put": "PUT", "Patch": "PATCH", "Delete": "DELETE", "HandleFunc": "GET", "Handle": "GET"}
	call, isCall := node.(*ast.CallExpr)
	if !isCall || len(call.Args) < 2 {
		return "", "", false
	}
	selector, isSelector := call.Fun.(*ast.SelectorExpr)
	literal, isLiteral := call.Args[0].(*ast.BasicLit)
	if !isSelector || !isLiteral || literal.Kind != token.STRING || methods[selector.Sel.Name] == "" {
		return "", "", false
	}
	path, err := strconv.Unquote(literal.Value)
	if err != nil || !(strings.HasPrefix(path, "/api/") || strings.HasPrefix(path, "/internal/")) {
		return "", "", false
	}
	return methods[selector.Sel.Name], path, true
}

// A route written with its whole path is looked up in the table as it stands,
// whatever it is mounted behind.
func TestEveryWholePathInTheRouterHasAPolicyRow(t *testing.T) {
	seen := 0
	for _, fn := range routerSources(t) {
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			method, path, ok := wholePath(node)
			if !ok {
				return true
			}
			seen++
			if _, found := routepolicy.Lookup(method, concreteRequestPath(path)); !found {
				t.Errorf("%s mounts %s %s, which has no row in internal/routepolicy: a real server answers it 404", fn.Name.Name, method, path)
			}
			return true
		})
	}
	if seen < 5 {
		t.Fatalf("found only %d whole paths: the guard no longer reads the router's sources", seen)
	}
}
