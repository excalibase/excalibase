package platformsql

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Calls that put their query together, each with why that is safe. A new query is one literal.
var joinedQueries = map[string]string{
	"internal/backfill/sqltarget.go edgeKey":                                             "names are quoted by the plan, values are bound",
	"internal/handler/schema_public.go restorePublicSchema":                              "fixed text only",
	"internal/planbudget/gate.go appServices":                                            "fixed text only",
	"internal/schema/function_detail.go FunctionDetails":                                 "fixed text only",
	"internal/schema/function_detail.go TableColumns":                                    "fixed text only",
	"internal/schema/introspector.go runInTransaction":                                   "fixed text and a number",
	"internal/schema/mysql_catalog.go GetIndexes":                                        "fixed text only",
	"internal/schema/mysql_query.go KillMySQLQuery":                                      "fixed text and a number",
	"internal/schema/mysql_query.go killThroughPool":                                     "fixed text and a number",
	"internal/schema/read_only_query.go readOnlyFor":                                     "fixed text and a number",
	"internal/service/migration_guard.go lockMigrations":                                 "fixed text and a number",
	"internal/storage/postgres/container_legacy.go removeContainerRows":                  "table names come from a fixed list in the code",
	"internal/storage/postgres/container_legacy.go settleContainerAfterDelete":           "fixed text only, trimmed",
	"internal/storage/postgres/container_test_support.go DropContainerDefaultsForTests":  "table names come from a fixed list in the code",
	"internal/storage/postgres/container_test_support.go SeedContainerDefaultsForTests":  "table names come from a fixed list in the code",
	"internal/storage/postgres/pg_admin_console_project.go ProjectCore":                  "fixed text only",
	"internal/storage/postgres/pg_admin_console_project.go ProjectFacts":                 "fixed text only",
	"internal/storage/postgres/pg_admin_user_detail.go readRecentAudit":                  "fixed text only",
	"internal/storage/postgres/pg_apps_namespace_guard.go refuseWhileAppsDatabaseLeaves": "fixed text only",
	"internal/storage/postgres/pg_apps_namespace_guard.go stoppedForDeletion":            "fixed text only",
	"internal/storage/postgres/pg_backfill.go ClaimStale":                                "fixed text only",
	"internal/storage/postgres/pg_backfill.go Get":                                       "fixed text only",
	"internal/storage/postgres/pg_backfill.go List":                                      "fixed text only",
	"internal/storage/postgres/pg_backfill.go Reopen":                                    "fixed text only",
	"internal/storage/postgres/pg_container_sweep.go ClearDerivedRows":                   "table names come from a fixed list in the code",
	"internal/storage/postgres/pg_credits.go findCreditEntryByKey":                       "fixed text only",
	"internal/storage/postgres/pg_member_write.go RemoveProjectMember":                   "fixed text only",
	"internal/storage/postgres/pg_storage.go ListObjects":                                "fixed conditions, values are bound",
}

// databaseCalls is where each method takes its query.
var databaseCalls = map[string]int{
	"Exec": 0, "Query": 0, "QueryRow": 0, "Prepare": 0,
	"ExecContext": 1, "QueryContext": 1, "QueryRowContext": 1, "PrepareContext": 1,
}

// A query is one literal, so the analyzer and the reader see all of it (EXC-1454).
func TestEveryQueryIsWrittenInOnePiece(t *testing.T) {
	found := map[string]bool{}
	for _, root := range []string{"../../internal", "../../cmd"} {
		for _, place := range joinedQueryCalls(parseSources(t, root)) {
			found[place] = true
		}
	}
	for _, place := range sortedKeys(found) {
		if joinedQueries[place] == "" {
			t.Errorf("%s joins its query: write it as one literal, and pin text it shares in the package's query_text_test.go", place)
		}
	}
	for place := range joinedQueries {
		if !found[place] {
			t.Errorf("%s no longer joins its query: take it off joinedQueries", place)
		}
	}
}

// parseSources reads the product code under root, by path from the module.
func parseSources(t *testing.T, root string) map[string]*ast.File {
	t.Helper()
	sources := map[string]*ast.File{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "testutil" || d.Name() == "testdata") {
			return filepath.SkipDir
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		sources[strings.TrimPrefix(filepath.ToSlash(path), "../../")] = file
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return sources
}

func TestOnePieceGuardSeesEachWayToJoin(t *testing.T) {
	for name, want := range map[string]struct {
		body string
		hits int
	}{
		"plus":             {"func f() { db.QueryContext(ctx, `SELECT `+columns) }", 1},
		"plus in brackets": {"func f() { db.QueryContext(ctx, (`SELECT `+columns)) }", 1},
		"sprintf":          {"func f() { db.Exec(fmt.Sprintf(`DELETE FROM %s`, table)) }", 1},
		"joined constant":  {"const q = `SELECT ` + columns\nfunc f() { db.QueryRowContext(ctx, q) }", 1},
		"joined variable":  {"func f() { q := fmt.Sprintf(`DELETE FROM %s`, table); tx.ExecContext(ctx, q) }", 1},
		"declared below":   {"func f() { db.Query(q) }\nconst q = `SELECT ` + columns", 1},
		"one literal":      {"func f() { db.Query(`SELECT 1`) }", 0},
		"literal constant": {"const q = `SELECT 1`\nfunc f() { db.Query(q) }", 0},
	} {
		file, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\n"+want.body, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := joinedQueryCalls(map[string]*ast.File{"internal/x/x.go": file}); len(got) != want.hits {
			t.Errorf("%s: found %v, want %d", name, got, want.hits)
		}
	}
}

// joinedQueryCalls names every database call, as file and function, whose query is put together from pieces.
func joinedQueryCalls(files map[string]*ast.File) []string {
	shared := packageValues(files)
	places := map[string]bool{}
	for path, file := range files {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && joinsQuery(fn, filepath.Dir(path), shared) {
				places[path+" "+fn.Name.Name] = true
			}
		}
	}
	return sortedKeys(places)
}

// packageValues is what each package-level name is set to, by folder and by package name.
func packageValues(files map[string]*ast.File) map[string]ast.Expr {
	shared := map[string]ast.Expr{}
	for path, file := range files {
		for _, decl := range file.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok {
				declared(gen, filepath.Dir(path)+".", shared)
				declared(gen, file.Name.Name+".", shared)
			}
		}
	}
	return shared
}

func joinsQuery(fn *ast.FuncDecl, dir string, shared map[string]ast.Expr) bool {
	local := map[string]ast.Expr{}
	declared(fn, "", local)
	found := false
	ast.Inspect(fn, func(n ast.Node) bool {
		if query := queryOf(n); query != nil && joined(resolved(query, dir, local, shared)) {
			found = true
		}
		return true
	})
	return found
}

// queryOf is the query argument of a database call, or nil.
func queryOf(n ast.Node) ast.Expr {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return nil
	}
	method, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	at, ok := databaseCalls[method.Sel.Name]
	if !ok || len(call.Args) <= at {
		return nil
	}
	return call.Args[at]
}

// resolved follows a name to what it is set to.
func resolved(query ast.Expr, dir string, local, shared map[string]ast.Expr) ast.Expr {
	switch named := query.(type) {
	case *ast.Ident:
		if value := local[named.Name]; value != nil {
			return value
		}
		if value := shared[dir+"."+named.Name]; value != nil {
			return value
		}
	case *ast.SelectorExpr:
		if pkg, ok := named.X.(*ast.Ident); ok && shared[pkg.Name+"."+named.Sel.Name] != nil {
			return shared[pkg.Name+"."+named.Sel.Name]
		}
	}
	return query
}

func joined(query ast.Expr) bool {
	switch query := ast.Unparen(query).(type) {
	case *ast.BinaryExpr:
		return query.Op == token.ADD
	case *ast.CallExpr:
		format, ok := query.Fun.(*ast.SelectorExpr)
		return ok && format.Sel.Name == "Sprintf"
	}
	return false
}

// declared fills into with what each constant and variable under node is first set to.
func declared(node ast.Node, prefix string, into map[string]ast.Expr) {
	ast.Inspect(node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ValueSpec:
			for i, name := range n.Names {
				setAt(into, prefix+name.Name, n.Values, i)
			}
		case *ast.AssignStmt:
			declaredByAssign(n, prefix, into)
		}
		return true
	})
}

func declaredByAssign(assign *ast.AssignStmt, prefix string, into map[string]ast.Expr) {
	if len(assign.Lhs) != len(assign.Rhs) {
		return
	}
	for i, left := range assign.Lhs {
		if name, ok := left.(*ast.Ident); ok {
			setAt(into, prefix+name.Name, assign.Rhs, i)
		}
	}
}

func setAt(into map[string]ast.Expr, name string, values []ast.Expr, i int) {
	if i < len(values) {
		into[name] = values[i]
	}
}

func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
