package pgroles

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Our own statements run with a fixed search path, whichever database they open.
//
// The check reads the source and needs no list of places: a new one is red
// until it is pinned. superuserPsqlAllowed holds the few that may not carry it,
// by their whole text, so a changed statement is looked at again.

// superuserPsqlAllowed is "file: command" to the reason it may go unpinned.
var superuserPsqlAllowed = map[string]string{
	"deploy/single-host/platform-db-role.sh: psql -X -q -v ON_ERROR_STOP=1 -v role=\"$role\" -f /platform-db-role.sql":                "the platform's own database",
	"server-go/internal/provisioner/docker_documentdb.go: psql -U postgres -d <database> -q -v ON_ERROR_STOP=1 -f -":                  "CREATE EXTENSION documentdb CASCADE fails under the pin; it runs while the database is made, and the owner script starts with PinnedSearchPath",
	"server-go/internal/provisioner/docker_major_upgrade.go: psql -X -U postgres -d postgres -tAc 'SHOW hba_file'":                    "SHOW looks up no name",
	"server-go/internal/provisioner/docker_major_upgrade.go: psql -X -q -v ON_ERROR_STOP=0 -U postgres \"$@\" >/dev/null 2>>\"$log\"": "loads pg_dumpall's roles into a new server before any database is loaded",
	"server-go/internal/provisioner/docker_postgresql.go: psql -U postgres -d <dbName> -tAc SELECT 1":                                 "a constant: no name to look up",
	"server-go/internal/provisioner/docker_postgresql_archive.go: psql -U <superuser> -v ON_ERROR_STOP=1":                             "ALTER SYSTEM only: no name to look up",
	"server-go/internal/provisioner/docker_postgresql_memory_guard.go: psql -U postgres -v ON_ERROR_STOP=1":                           "ALTER SYSTEM only: no name to look up",
	"server-go/internal/service/held_backup_documentdb.go: host=/var/run/postgresql user=postgres":                                    "pg_basebackup: a replication connection runs no SQL",
	"server-go/internal/service/replica_promote.go: psql -U postgres":                                                                 "superuserPsql: its callers start the script with PinnedSearchPath",
	"server-go/internal/service/restore_access.go: psql -U postgres -d <DatabaseName> -q -t -A -v ON_ERROR_STOP=1 -f -":               "postgresKeyRevokesSQL starts the script with PinnedSearchPath",
}

var (
	pinOption     = regexp.MustCompile(`search_path=pg_catalog\s*,\s*pg_temp`)
	pinStatement  = regexp.MustCompile(`(?i)^\s*(BEGIN;\s*)?SET search_path = pg_catalog, pg_temp;`)
	psqlCommand   = regexp.MustCompile(`(?:^|[^\w./-])((?:[\w./-]*/)?psql)\s`)
	psqlArguments = regexp.MustCompile(`(^|\s)(-[a-zA-Z]|--[a-z]+|"?\$|postgres(ql)?://|\w+=)`)
	exportedPin   = regexp.MustCompile(`(?m)^\s*export PGOPTIONS=["'][^"'\n]*search_path=pg_catalog\s*,\s*pg_temp`)
	commandUser   = regexp.MustCompile(`(?:^|\s)(?:-U\s*|--username[= ]|user=)["']?([^\s"']+)`)
	superuserDSN  = regexp.MustCompile(`postgres(ql)?://postgres[:@]|(^|[\s"'])user=postgres\b`)
	yamlListItem  = regexp.MustCompile(`(?m)\n\s*-\s+`)
	lineComment   = regexp.MustCompile(`(?m)^\s*(#|//|--).*$`)
	spaces        = regexp.MustCompile(`\s+`)
)

// ordinaryUsers are the logins that are not the superuser.
var ordinaryUsers = map[string]bool{"documentdb": true}

type goSource struct {
	files  map[string]*ast.File
	values map[string][]ast.Expr      // package.name of a constant or variable
	funcs  map[string][]*ast.FuncDecl // package.name of a function
}

func readGo(t *testing.T, roots ...string) *goSource {
	t.Helper()
	source := &goSource{files: map[string]*ast.File{}, values: map[string][]ast.Expr{}, funcs: map[string][]*ast.FuncDecl{}}
	for _, root := range roots {
		walkFiles(t, root, func(path string) {
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			source.add(path, file)
		})
	}
	return source
}

func (s *goSource) add(path string, file *ast.File) {
	s.files[path] = file
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			key := file.Name.Name + "." + d.Name.Name
			s.funcs[key] = append(s.funcs[key], d)
		case *ast.GenDecl:
			s.addValues(file.Name.Name, d)
		}
	}
}

func (s *goSource) addValues(pkg string, decl *ast.GenDecl) {
	for _, spec := range decl.Specs {
		value, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for i, name := range value.Names[:min(len(value.Names), len(value.Values))] {
			key := pkg + "." + name.Name
			s.values[key] = append(s.values[key], value.Values[i])
		}
	}
}

// scope resolves names inside one declaration.
type scope struct {
	source *goSource
	pkg    string
	locals map[string][]ast.Expr
}

func (s *goSource) scopeOf(pkg string, decl ast.Node) scope {
	locals := map[string][]ast.Expr{}
	ast.Inspect(decl, func(n ast.Node) bool {
		if assign, ok := n.(*ast.AssignStmt); ok && len(assign.Lhs) == len(assign.Rhs) {
			for i, left := range assign.Lhs {
				if name, ok := left.(*ast.Ident); ok {
					locals[name.Name] = append(locals[name.Name], assign.Rhs[i])
				}
			}
		}
		return true
	})
	return scope{source: s, pkg: pkg, locals: locals}
}

const maxDepth = 14

// text is what an expression says once its names are filled in; what cannot be
// known is <name>.
func (s scope) text(expr ast.Expr, depth int) string {
	if depth > maxDepth {
		return "<deep>"
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			value, _ := strconv.Unquote(e.Value)
			return value
		}
		return e.Value
	case *ast.ParenExpr:
		return s.text(e.X, depth)
	case *ast.BinaryExpr:
		return s.text(e.X, depth) + s.text(e.Y, depth)
	case *ast.Ident:
		return s.named(s.pkg+"."+e.Name, e.Name, depth)
	case *ast.SelectorExpr:
		if pkg, ok := e.X.(*ast.Ident); ok {
			return s.named(pkg.Name+"."+e.Sel.Name, "", depth)
		}
	case *ast.CompositeLit:
		return s.join(e.Elts, depth)
	case *ast.KeyValueExpr:
		return s.text(e.Value, depth)
	case *ast.CallExpr:
		if isCall(e, "fmt", "Sprintf") && len(e.Args) > 0 {
			return s.formatted(e, depth)
		}
		return s.join(e.Args, depth) + " " + s.called(e.Fun, depth)
	}
	return "<value>"
}

func isCall(call *ast.CallExpr, pkg string, names ...string) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !slices.Contains(names, selector.Sel.Name) {
		return false
	}
	name, ok := selector.X.(*ast.Ident)
	return ok && name.Name == pkg
}

var formatVerb = regexp.MustCompile(`%[+#]?[svdq]`)

func (s scope) formatted(call *ast.CallExpr, depth int) string {
	at := 0
	return formatVerb.ReplaceAllStringFunc(s.text(call.Args[0], depth+1), func(string) string {
		at++
		if at >= len(call.Args) {
			return "<value>"
		}
		return s.text(call.Args[at], depth+1)
	})
}

func (s scope) join(list []ast.Expr, depth int) string {
	parts := make([]string, 0, len(list))
	for _, item := range list {
		parts = append(parts, s.text(item, depth+1))
	}
	return strings.Join(parts, " ")
}

func (s scope) named(key, local string, depth int) string {
	if values := s.locals[local]; local != "" && len(values) > 0 {
		// Assigned twice: the pin counts only when every value carries it.
		first := s.text(values[0], depth+1)
		for _, other := range values[1:] {
			if text := s.text(other, depth+1); !pinned(text) {
				return text
			}
		}
		return first
	}
	if values := s.source.values[key]; len(values) > 0 {
		pkg, _, _ := strings.Cut(key, ".")
		return scope{source: s.source, pkg: pkg}.text(values[0], depth+1)
	}
	return "<" + key[strings.LastIndex(key, ".")+1:] + ">"
}

// called is what a function of ours returns, for the connection constructors.
func (s scope) called(fun ast.Expr, depth int) string {
	key := ""
	switch f := fun.(type) {
	case *ast.Ident:
		key = s.pkg + "." + f.Name
	case *ast.SelectorExpr:
		if pkg, ok := f.X.(*ast.Ident); ok {
			key = pkg.Name + "." + f.Sel.Name
		}
	}
	functions := s.source.funcs[key]
	if len(functions) != 1 || functions[0].Body == nil {
		return ""
	}
	pkg, _, _ := strings.Cut(key, ".")
	inner := s.source.scopeOf(pkg, functions[0])
	var out []string
	ast.Inspect(functions[0].Body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.ReturnStmt:
			for _, result := range v.Results {
				out = append(out, inner.text(result, depth+1))
			}
		case *ast.RangeStmt:
			out = append(out, inner.text(v.X, depth+1))
		}
		return true
	})
	return strings.Join(out, " ")
}

func pinned(text string) bool { return pinOption.MatchString(text) }

func superuser(command string) bool {
	user := commandUser.FindStringSubmatch(command)
	return user == nil || !ordinaryUsers[user[1]]
}

// goFindings are the unpinned superuser sessions of the Go source.
func (s *goSource) findings(root string) []string {
	var found []string
	for path, file := range s.files {
		name, _ := filepath.Rel(root, path)
		for _, decl := range file.Decls {
			in := s.scopeOf(file.Name.Name, decl)
			report := func(command string) { found = append(found, name+": "+squeeze(command)) }
			ast.Inspect(decl, func(n ast.Node) bool { return in.look(n, decl, report) })
		}
	}
	return found
}

func (s scope) look(n, decl ast.Node, report func(string)) bool {
	switch e := n.(type) {
	case *ast.CompositeLit:
		s.lookAtList(e.Elts, decl, report)
	case *ast.CallExpr:
		return s.lookAtCall(e, decl, report)
	case *ast.KeyValueExpr:
		if key, ok := e.Key.(*ast.Ident); ok && key.Name == "User" && s.text(e.Value, 0) == "postgres" {
			report("a driver logs in as postgres")
		}
	case *ast.AssignStmt:
		if left, ok := e.Lhs[0].(*ast.SelectorExpr); ok && left.Sel.Name == "User" && s.text(e.Rhs[0], 0) == "postgres" {
			report("a driver logs in as postgres")
		}
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return true
		}
		s.lookAtText(s.text(e, 0), report)
		return false
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			s.lookAtText(s.text(e, 0), report)
		}
	}
	return true
}

// lookAtCall says whether the call's parts are still to be read.
func (s scope) lookAtCall(call *ast.CallExpr, decl ast.Node, report func(string)) bool {
	if isCall(call, "fmt", "Sprintf") {
		s.lookAtText(s.text(call, 0), report)
		return false
	}
	if isCall(call, "url", "User", "UserPassword") && len(call.Args) > 0 && s.text(call.Args[0], 0) == "postgres" {
		report("a driver logs in as postgres")
	}
	s.lookAtList(call.Args, decl, report)
	return true
}

// lookAtList is an argument list with psql in it.
func (s scope) lookAtList(list []ast.Expr, decl ast.Node, report func(string)) {
	at := slices.IndexFunc(list, func(item ast.Expr) bool {
		return filepath.Base(strings.TrimSpace(s.text(item, 0))) == "psql"
	})
	if at < 0 {
		return
	}
	command := s.join(list[at:], 0)
	if len(list) > at+1 && !psqlArguments.MatchString(command) {
		return // a list of tool names
	}
	if !superuser(command) || pinned(command) || slices.ContainsFunc(list[at:], func(item ast.Expr) bool { return pinStatement.MatchString(s.text(item, 0)) }) {
		return
	}
	if strings.HasSuffix(command, "-f -") && s.pinsItsScript(decl) {
		return
	}
	report(command)
}

// pinsItsScript is a function that feeds psql a script starting with the pin.
func (s scope) pinsItsScript(decl ast.Node) bool {
	found := false
	ast.Inspect(decl, func(n ast.Node) bool {
		if e, ok := n.(ast.Expr); ok && !found {
			switch e.(type) {
			case *ast.BinaryExpr, *ast.SelectorExpr, *ast.CallExpr:
				found = pinStatement.MatchString(s.text(e, 0))
			}
		}
		return !found
	})
	return found
}

func (s scope) lookAtText(text string, report func(string)) {
	for _, command := range shellFindings(text) {
		report(command)
	}
}

// shellFindings are the unpinned superuser sessions in shell text.
func shellFindings(text string) []string {
	var found []string
	if superuserDSN.MatchString(text) && !pinned(text) && !strings.Contains(text, "psql") {
		found = append(found, text)
	}
	text = strings.ReplaceAll(text, "\\\n", " ")
	for _, at := range psqlCommand.FindAllStringSubmatchIndex(text, -1) {
		own := firstCommand(text[at[2]:])
		if !psqlArguments.MatchString(own[at[3]-at[2]:]) || !superuser(own) {
			continue
		}
		before := text[strings.LastIndexAny(text[:at[2]], "\n;|&(")+1 : at[2]]
		if !shellPinned(own, before, exportedPin.MatchString(text[:at[2]])) {
			found = append(found, own)
		}
	}
	return found
}

// shellPinned: the options of the connection win over PGOPTIONS before the
// command, and that wins over an exported one.
func shellPinned(command, before string, exported bool) bool {
	switch {
	case strings.Contains(command, "options="):
		return pinned(command)
	case strings.Contains(before, "PGOPTIONS="):
		return pinned(before)
	}
	return exported
}

// firstCommand ends where the shell ends it: a semicolon, pipe, closing
// parenthesis or new line outside quotes.
func firstCommand(command string) string {
	quote := byte(0)
	for i := 0; i < len(command); i++ {
		switch c := command[i]; {
		case c == '\\':
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case strings.IndexByte(";|)\n", c) >= 0, c == '&' && i > 0 && command[i-1] != '>':
			return command[:i]
		}
	}
	return command
}

func squeeze(text string) string { return strings.TrimSpace(spaces.ReplaceAllString(text, " ")) }

var scriptKinds = []string{".sh", ".bash", ".yaml", ".yml", ".tpl", ".tmpl", ".py", ".ts", ".js", ".mjs", ".json", ".toml"}

// scriptFindings are those of the charts, scripts and other languages.
func scriptFindings(t *testing.T, root string, directories ...string) []string {
	t.Helper()
	var found []string
	for _, directory := range directories {
		walkFiles(t, filepath.Join(root, directory), func(path string) {
			base := filepath.Base(path)
			if !slices.Contains(scriptKinds, filepath.Ext(path)) && !strings.HasPrefix(base, "Dockerfile") {
				return
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			name, _ := filepath.Rel(root, path)
			for _, command := range shellFindings(plainScript(string(raw))) {
				found = append(found, name+": "+squeeze(command))
			}
		})
	}
	return found
}

// plainScript turns an argument list of YAML or JavaScript into one command.
func plainScript(text string) string {
	text = lineComment.ReplaceAllString(text, "")
	text = yamlListItem.ReplaceAllString(text, " ")
	return regexp.MustCompile(`["']\s*,\s*["']`).ReplaceAllString(text, " ")
}

func walkFiles(t *testing.T, root string, each func(string)) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if slices.Contains([]string{"node_modules", ".git", "tests", "testdata", "testutil", "dist"}, entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		each(path)
		return nil
	})
	if err != nil {
		t.Fatalf("read %s: %v", root, err)
	}
}

func TestEverySuperuserPsqlIsPinned(t *testing.T) {
	root := "../../.."
	source := readGo(t, filepath.Join(root, "server-go"), filepath.Join(root, "excalibase-vault"))
	if len(source.files) < 500 {
		t.Fatalf("read only %d Go files: the check looks in the wrong place", len(source.files))
	}
	found := source.findings(root)
	found = append(found, scriptFindings(t, root, "charts", "deploy", "k8s", "scripts", "server-go/charts", "server-go/scripts", "edge", "deno-server")...)
	slices.Sort(found)
	used := map[string]bool{}
	for _, finding := range slices.Compact(found) {
		if superuserPsqlAllowed[finding] == "" {
			t.Errorf("superuser session without search_path=pg_catalog,pg_temp:\n  %s", finding)
		}
		used[finding] = true
	}
	for allowed := range superuserPsqlAllowed {
		if !used[allowed] {
			t.Errorf("allowed, but no longer there; take the line out:\n  %s", allowed)
		}
	}
}
