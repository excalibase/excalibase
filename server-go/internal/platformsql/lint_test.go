package platformsql

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Every fixed statement the platform sends to a customer's PostgreSQL database
// as a role the Slow queries and Running queries views show (excalibase_app,
// the owner, a role the owner made) opens with Marker. A new statement without
// it fails here (EXC-1082).
//
// The packages below are the ones that reach a customer database through a
// projectdb pool (Opener.Open / OpenOwner, projectdb/opener.go:266,288) or a
// DSN built for the project's own roles. Each entry cites where it is used.
// Whole directories are read unless files are named.
var customerDatabasePackages = []struct {
	dir   string
	files []string // nil: every non-test file
	why   string
}{
	{"../schema", nil, "handler/schema.go:33 pools; every catalog read, advisor, extension, role, trigger"},
	{"../permissions", nil, "permissions/project_database.go:12 ProjectPools -> live schema read"},
	{"../advisors", nil, "advisors/service.go:16 Pools -> project database"},
	{"../apidiff", nil, "handler/schema_apidiff.go enum read of the project"},
	{"../tableimport", nil, "handler/table_import_target.go:33 pools.Open -> import into the project"},
	{"../pgroles", nil, "the constants handler/schema_public.go:42,50,57 runs"},
	{"../handler", []string{"schema_public.go"}, "pools.Open / OpenOwner: public schema state, create and share"},
	{"../service", []string{"database_probe.go", "credential_rotation.go", "realtime.go", "migration_guard.go"},
		"restore and rotation probes (credential_rotation.go:588), realtime publication, migration lock"},
}

// Not read, and why. These never reach a customer database as a listed role:
//   - service/performance.go, query_stats*.go, query_activity.go, hostmonitor/,
//     warmpool/activity*.go, provisioner/*.go, k8s/: psql as "postgres" (a
//     superuser): both views refuse superusers (query_stats_postgres.go
//     projectStatementRoleFilter, NOT r.rolsuper).
//   - scheduler/, handler/function_scheduler_internal.go: pools opened with
//     Opener.OpenScheduler, role excalibase_scheduler, refused by the reserved
//     "excalibase" prefix (pgroles.go reservedPrefixes).
//   - cdc_watcher, auth_admin: reserved names (tenantcert.PlatformRoles).
//   - backfill/, service/migration.go: statements built from the customer's own
//     plan or migration; they are the customer's work and stay listed.
//   - handler/*, storage/, platformdb/, sites/, apphost/ ...: the platform's own
//     database, not a customer's.
var sqlCallMethods = map[string]bool{
	"QueryContext": true, "QueryRowContext": true, "ExecContext": true,
	"each": true, "readShapes": true, "readKeys": true,
}

// mysql marks a MySQL statement: MySQL has no pg_stat_statements and both views are PostgreSQL only.
type sqlSite struct {
	where, text string
	mysql       bool
}

type packageIndex struct {
	fset  *token.FileSet
	files map[string]*ast.File
	decls map[string]ast.Expr // package-level string constants and variables
}

func parsePackage(t *testing.T, dir string, only []string) *packageIndex {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	idx := &packageIndex{fset: token.NewFileSet(), files: map[string]*ast.File{}, decls: map[string]ast.Expr{}}
	for _, name := range names {
		if !wanted(filepath.Base(name), only) {
			continue
		}
		file, err := parser.ParseFile(idx.fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		idx.files[name] = file
		idx.addDecls(file)
	}
	return idx
}

// wanted is a source file the lint reads: never a test, and only the named
// files when the entry names any.
func wanted(base string, only []string) bool {
	return !strings.HasSuffix(base, "_test.go") && (only == nil || contains(only, base))
}

func (p *packageIndex) addDecls(file *ast.File) {
	for _, spec := range packageValueSpecs(file) {
		if len(spec.Names) != len(spec.Values) {
			continue
		}
		for i, n := range spec.Names {
			p.decls[n.Name] = spec.Values[i]
		}
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func packageValueSpecs(file *ast.File) []*ast.ValueSpec {
	var specs []*ast.ValueSpec
	for _, d := range file.Decls {
		if gen, ok := d.(*ast.GenDecl); ok {
			for _, s := range gen.Specs {
				if spec, ok := s.(*ast.ValueSpec); ok {
					specs = append(specs, spec)
				}
			}
		}
	}
	return specs
}

// text is the value of expr: a literal, a constant (found in the same scope, or
// at package level, or as pkg.Name in another read package) or such parts joined by +.
func (p *packageIndex) text(expr ast.Expr, all map[string]*packageIndex) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(e.Value)
		return s, err == nil
	case *ast.Ident:
		return p.identText(e, all)
	case *ast.SelectorExpr:
		return p.selectorText(e, all)
	case *ast.BinaryExpr:
		left, okLeft := p.text(e.X, all)
		right, okRight := p.text(e.Y, all)
		return left + right, e.Op == token.ADD && okLeft && okRight
	}
	return "", false
}

// identText resolves a name in its own scope first (a constant declared in the
// function), then at package level.
func (p *packageIndex) identText(id *ast.Ident, all map[string]*packageIndex) (string, bool) {
	if id.Obj != nil {
		if spec, ok := id.Obj.Decl.(*ast.ValueSpec); ok {
			for i, n := range spec.Names {
				if n.Name == id.Name && i < len(spec.Values) {
					return p.text(spec.Values[i], all)
				}
			}
		}
		return "", false
	}
	if value, ok := p.decls[id.Name]; ok {
		return p.text(value, all)
	}
	return "", false
}

func (p *packageIndex) selectorText(sel *ast.SelectorExpr, all map[string]*packageIndex) (string, bool) {
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || all[pkg.Name] == nil {
		return "", false
	}
	other := all[pkg.Name]
	if value, ok := other.decls[sel.Sel.Name]; ok {
		return other.text(value, all)
	}
	return "", false
}

func platformSQLSites(t *testing.T) []sqlSite {
	t.Helper()
	all := map[string]*packageIndex{}
	for _, entry := range customerDatabasePackages {
		all[filepath.Base(entry.dir)] = parsePackage(t, entry.dir, entry.files)
	}
	var sites []sqlSite
	for _, idx := range all {
		for _, file := range idx.files {
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if text, ok := fixedSQLArgument(call, idx, all); ok {
					where := idx.fset.Position(call.Pos())
					sites = append(sites, sqlSite{where: where.String(), text: text, mysql: mentionsMySQL(where.Filename, call)})
				}
				return true
			})
		}
	}
	return sites
}

// fixedSQLArgument is the statement of a database call whose SQL is fixed text:
// the first argument after the context that resolves to a string.
func fixedSQLArgument(call *ast.CallExpr, idx *packageIndex, all map[string]*packageIndex) (string, bool) {
	name := ""
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		name = fun.Sel.Name
	case *ast.Ident:
		name = fun.Name
	}
	if !sqlCallMethods[name] {
		return "", false
	}
	for _, arg := range call.Args {
		if text, ok := idx.text(arg, all); ok {
			return text, true
		}
	}
	return "", false
}

func isUtilityStatement(text string) bool {
	upper := strings.ToUpper(strings.TrimSpace(text))
	return strings.HasPrefix(upper, "SET ") || strings.HasPrefix(upper, "RESET ")
}

func TestEveryPlatformStatementCarriesTheMarker(t *testing.T) {
	sites := platformSQLSites(t)
	if len(sites) < 45 {
		t.Fatalf("the lint found only %d fixed statements: it stopped reading the packages", len(sites))
	}
	var missing []string
	for _, site := range sites {
		if site.mysql || strings.Contains(site.text, "DATABASE()") || strings.Contains(site.text, "@@") || isUtilityStatement(site.text) || IsMarked(site.text) {
			continue
		}
		missing = append(missing, site.where)
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("statements without %q:\n%s", Marker, strings.Join(missing, "\n"))
	}
}

// mentionsMySQL is true for a call in a mysql_*.go / mysql.go file or one that
// passes a name with "mysql" in it (mysqlShapesQuery).
func mentionsMySQL(filename string, call *ast.CallExpr) bool {
	if strings.HasPrefix(filepath.Base(filename), "mysql") {
		return true
	}
	found := false
	ast.Inspect(call, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && strings.Contains(strings.ToLower(id.Name), "mysql") {
			found = true
		}
		return !found
	})
	return found
}
