package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/go-chi/chi/v5"
)

// EXC-1244: a disk warning sent MySQL customers to a route the router refused, though the service
// behind it grew MySQL disks and its own tests were green. So for every database route that refuses a
// MySQL project without saying why, the service method its handler calls must have no MySQL case.

func TestNoRouteRefusesMySQLWhileItsServiceHandlesIt(t *testing.T) {
	handles := mysqlCasesOfTheService(t)
	calls := serviceCallsOfTheHandlers(t)
	if !handles["ResizeStorage"] || !calls["ProvisioningHandler.ResizeStorage"]["ResizeStorage"] {
		t.Fatal("the scan no longer finds the disk growth; it would pass whatever the table says")
	}
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	harness, _ := policyRouterWith(t, func(*domain.DatabaseInstance) {})
	router, ok := harness.router.(chi.Routes)
	if !ok {
		t.Fatal("the harness router cannot be walked")
	}
	seen := 0
	err = chi.Walk(router, func(method, pattern string, served http.Handler, _ ...func(http.Handler) http.Handler) error {
		row, found := index[routepolicy.Key{Method: method, Pattern: pattern}]
		fn, isFunc := served.(http.HandlerFunc)
		if !found || !isFunc || !row.Database || row.MySQL || row.MySQLRefusal != "" {
			return nil
		}
		name := runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()
		name = strings.TrimSuffix(name[strings.LastIndex(name, "/")+1:], "-fm")
		name = strings.NewReplacer("handler.", "", "(*", "", ")", "").Replace(name)
		seen++
		for method := range calls[name] {
			if handles[method] {
				t.Errorf("%s %s refuses MySQL projects, but service method %s has a MySQL case: serve them (MySQL: true) or give the row a MySQLRefusal",
					row.Methods, pattern, method)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Fatal("no refused route was looked at")
	}
}

// methodsIn calls visit for every pointer-receiver method declared in the package at dir.
func methodsIn(t *testing.T, dir string, visit func(receiver string, fn *ast.FuncDecl)) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no source at %s: %v", dir, err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil && receiverOf(fn) != "" {
				visit(receiverOf(fn), fn)
			}
		}
	}
}

// receiverOf is the type a pointer-receiver method belongs to, or "".
func receiverOf(fn *ast.FuncDecl) string {
	if fn.Recv == nil {
		return ""
	}
	star, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
	if !ok {
		return ""
	}
	ident, ok := star.X.(*ast.Ident)
	if !ok {
		return ""
	}
	return ident.Name
}

// mysqlCasesOfTheService names the ProvisioningService methods that ask for domain.MySQL.
func mysqlCasesOfTheService(t *testing.T) map[string]bool {
	found := map[string]bool{}
	methodsIn(t, "../../internal/service", func(receiver string, fn *ast.FuncDecl) {
		if receiver != "ProvisioningService" {
			return
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel.Name == "MySQL" {
				if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == "domain" {
					found[fn.Name.Name] = true
				}
			}
			return true
		})
	})
	return found
}

// serviceCallsOfTheHandlers names, per "Handler.Method", the h.svc methods it calls.
func serviceCallsOfTheHandlers(t *testing.T) map[string]map[string]bool {
	calls := map[string]map[string]bool{}
	methodsIn(t, "../../internal/handler", func(receiver string, fn *ast.FuncDecl) {
		key := receiver + "." + fn.Name.Name
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if field, ok := selector.X.(*ast.SelectorExpr); ok && field.Sel.Name == "svc" {
				if calls[key] == nil {
					calls[key] = map[string]bool{}
				}
				calls[key][selector.Sel.Name] = true
			}
			return true
		})
	})
	return calls
}
