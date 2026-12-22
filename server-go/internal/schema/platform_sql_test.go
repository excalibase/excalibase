package schema

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/platformsql"
)

// Every fixed statement the PostgreSQL side of this package sends for the
// platform itself opens with platformsql.Marker, so the Slow queries and Running
// queries views can leave it out. A new catalog query without the marker fails
// here. MySQL files are not covered: those views are PostgreSQL only.
//
// What the lint reads: the SQL argument of every QueryContext, QueryRowContext
// and ExecContext call that is a string literal or a constant. Statements built
// at run time are the customer's (Studio SQL, DDL) or SET/RESET utility
// statements, which pg_stat_statements does not record.
var sqlCallMethods = map[string]bool{"QueryContext": true, "QueryRowContext": true, "ExecContext": true}

type sqlSite struct {
	where string
	text  string
}

func platformSQLSites(t *testing.T) []sqlSite {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var sites []sqlSite
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "mysql_") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if text, ok := fixedSQLArgument(call, file); ok {
				sites = append(sites, sqlSite{where: fset.Position(call.Pos()).String(), text: text})
			}
			return true
		})
	}
	return sites
}

// fixedSQLArgument is the statement text of a database call whose SQL is a
// literal or a constant.
func fixedSQLArgument(call *ast.CallExpr, file *ast.File) (string, bool) {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !sqlCallMethods[selector.Sel.Name] || len(call.Args) < 2 {
		return "", false
	}
	return valueText(call.Args[1], file)
}

func unquote(lit *ast.BasicLit) (string, bool) {
	if lit.Kind != token.STRING {
		return "", false
	}
	text, err := strconv.Unquote(lit.Value)
	return text, err == nil
}

// constantText is the value of a constant made of literals and other constants
// joined by +.
func constantText(ident *ast.Ident, file *ast.File) (string, bool) {
	var text string
	var found bool
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if ok && len(spec.Names) == 1 && len(spec.Values) == 1 && spec.Names[0].Name == ident.Name {
			text, found = valueText(spec.Values[0], file)
		}
		return true
	})
	return text, found
}

func valueText(expr ast.Expr, file *ast.File) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		return unquote(e)
	case *ast.Ident:
		return constantText(e, file)
	case *ast.BinaryExpr:
		left, okLeft := valueText(e.X, file)
		right, okRight := valueText(e.Y, file)
		return left + right, e.Op == token.ADD && okLeft && okRight
	}
	return "", false
}

func isUtilityStatement(text string) bool {
	upper := strings.ToUpper(strings.TrimSpace(text))
	return strings.HasPrefix(upper, "SET ") || strings.HasPrefix(upper, "RESET ")
}

func TestEveryPlatformStatementCarriesTheMarker(t *testing.T) {
	sites := platformSQLSites(t)
	if len(sites) < 25 {
		t.Fatalf("the lint found only %d fixed statements: it stopped reading the package", len(sites))
	}
	var missing []string
	for _, site := range sites {
		if isUtilityStatement(site.text) || platformsql.IsMarked(site.text) {
			continue
		}
		missing = append(missing, site.where)
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("statements without %q:\n%s", platformsql.Marker, strings.Join(missing, "\n"))
	}
}
