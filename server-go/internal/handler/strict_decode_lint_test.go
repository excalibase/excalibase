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

// The strict body lint (EXC-1089). A decoder that skips unknown fields turns a
// mistyped body into an empty one, and a PUT or PATCH then stores the emptiness.
// A new route of either kind must decode with decodeStrict or a decoder that
// calls DisallowUnknownFields. It reads the handler and what it calls in its own
// package: a body handed on as bytes to another package is not followed.

// lenientWriteHandlers are the PUT and PATCH handlers that still decode
// leniently. The list may only shrink: converting one means checking what its
// clients send, then removing it here.
var lenientWriteHandlers = []string{
	"AppGitHandler.connect",
	"AppGitHandler.setPreviewAccess",
	"AppGitHandler.setPreviewDatabase",
	"AppGitHandler.setPreviewMode",
	"AppGitHandler.setPreviewVariables",
	"AppHandler.Update",
	"AppNetworkHandler.Put",
	"AppSecretHandler.Set",
	"FunctionHandler.PutEgress",
	"OrgHandler.SetOrgTier",
	"OrgHandler.UpdateOrg",
	"OrgHandler.UpdateOrgMemberRole",
	"OrgHandler.UpdateProjectMemberRole",
	"ParameterGroupHandler.Update",
	"ProvisioningHandler.PutAuthHook",
	"ProvisioningHandler.PutAuthProvider",
	"ProvisioningHandler.PutAuthSettings",
	"ProvisioningHandler.PutDBEndpoint",
	"ProvisioningHandler.PutGuestCaptcha",
	"ProvisioningHandler.SetDeletionProtection",
	"RegistryCredentialHandler.Set",
	"SSOProvidersHandler.Update",
	"SchemaHandler.AlterColumn",
	"SchemaHandler.UpdateRow",
	"SchemaHandler.UpdateTable",
	"SharedVariablesHandler.put",
	"SiteGitHandler.connect",
	"SiteGitHandler.setPreviewAccess",
	"SiteGitHandler.setPreviewMode",
	"SiteGitHandler.setSecrets",
	"SiteHandler.putEnv",
	"SiteHandler.putEnvVar",
	"SiteHandler.setServerSecrets",
	"SiteHandler.update",
	"TierHandler.Update",
	"VaultHandler.PutSecret",
	"vaultapi.VaultHandler.PutSecret",
}

// lintPackage is one package's functions ("Type.method" or "func"), struct
// field types and string constants.
type lintPackage struct {
	name    string
	funcs   map[string]*ast.FuncDecl
	fields  map[string]map[string]string
	strings map[string]string
	files   []*ast.File
}

func newLintPackage(name string, files []*ast.File) *lintPackage {
	p := &lintPackage{name: name, funcs: map[string]*ast.FuncDecl{}, fields: map[string]map[string]string{},
		strings: map[string]string{}, files: files}
	for _, file := range files {
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				p.funcs[funcKey(d)] = d
			case *ast.GenDecl:
				p.addSpecs(d)
			}
		}
	}
	return p
}

func (p *lintPackage) addSpecs(decl *ast.GenDecl) {
	for _, spec := range decl.Specs {
		switch s := spec.(type) {
		case *ast.TypeSpec:
			p.addStruct(s)
		case *ast.ValueSpec:
			p.addStrings(s)
		}
	}
}

func (p *lintPackage) addStruct(spec *ast.TypeSpec) {
	st, ok := spec.Type.(*ast.StructType)
	if !ok {
		return
	}
	fields := map[string]string{}
	for _, f := range st.Fields.List {
		for _, n := range f.Names {
			fields[n.Name] = typeName(f.Type)
		}
	}
	p.fields[spec.Name.Name] = fields
}

func (p *lintPackage) addStrings(spec *ast.ValueSpec) {
	for i, n := range spec.Names {
		if i >= len(spec.Values) {
			return
		}
		if lit, ok := spec.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
			p.strings[n.Name], _ = strconv.Unquote(lit.Value)
		}
	}
}

// typeName drops pointers: "*handler.AppHandler" is "handler.AppHandler".
func typeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return typeName(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.SelectorExpr:
		return typeName(t.X) + "." + t.Sel.Name
	}
	return ""
}

func funcKey(d *ast.FuncDecl) string {
	if d.Recv == nil {
		return d.Name.Name
	}
	return typeName(d.Recv.List[0].Type) + "." + d.Name.Name
}

// declaredTypes maps a function's receiver and parameter names to their types.
func declaredTypes(d *ast.FuncDecl) map[string]string {
	types := map[string]string{}
	lists := []*ast.FieldList{d.Recv, d.Type.Params}
	for _, list := range lists {
		if list == nil {
			continue
		}
		for _, f := range list.List {
			for _, n := range f.Names {
				types[n.Name] = typeName(f.Type)
			}
		}
	}
	return types
}

// decodesLeniently follows a function and what it calls on its own package.
func (p *lintPackage) decodesLeniently(key string, body *ast.BlockStmt, types map[string]string, seen map[string]bool) bool {
	decoders, strict, readsBody, unmarshals, lenient := 0, 0, false, false, false
	ast.Inspect(body, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Body" {
			readsBody = true
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch callee := typeName(call.Fun); {
		case callee == "json.NewDecoder":
			decoders++
		case callee == "json.Unmarshal":
			unmarshals = true
		case strings.HasSuffix(callee, ".DisallowUnknownFields"):
			strict++
		default:
			lenient = p.calleeIsLenient(callee, types, seen) || lenient
		}
		return true
	})
	return lenient || decoders > strict || (readsBody && unmarshals)
}

func (p *lintPackage) calleeIsLenient(callee string, types map[string]string, seen map[string]bool) bool {
	if recv, method, ok := strings.Cut(callee, "."); ok {
		callee = types[recv] + "." + method
	}
	return p.funcIsLenient(callee, seen)
}

func (p *lintPackage) funcIsLenient(callee string, seen map[string]bool) bool {
	decl := p.funcs[callee]
	if decl == nil || decl.Body == nil || seen[callee] {
		return false
	}
	seen[callee] = true
	return p.decodesLeniently(callee, decl.Body, declaredTypes(decl), seen)
}

// isWriteRoute says whether a call registers a PUT or PATCH route, and with what.
func (p *lintPackage) isWriteRoute(call *ast.CallExpr) (ast.Expr, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || len(call.Args) < 2 {
		return nil, false
	}
	switch sel.Sel.Name {
	case "Put", "Patch":
		path := p.stringOf(call.Args[0])
		return call.Args[1], len(call.Args) == 2 && (path == "" || strings.HasPrefix(path, "/")) && p.isPathExpr(call.Args[0])
	case "Method", "MethodFunc":
		method := typeName(call.Args[0])
		return call.Args[len(call.Args)-1], method == "http.MethodPut" || method == "http.MethodPatch"
	}
	return nil, false
}

func (p *lintPackage) stringOf(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.BasicLit:
		s, _ := strconv.Unquote(e.Value)
		return s
	case *ast.Ident:
		return p.strings[e.Name]
	}
	return ""
}

// isPathExpr separates a router's Put from a store's: a route's first argument is a path.
func (p *lintPackage) isPathExpr(expr ast.Expr) bool {
	return strings.HasPrefix(p.stringOf(expr), "/")
}

// handlerExpr unwraps a guard such as h.available(h.update) down to the handler.
func handlerExpr(expr ast.Expr) ast.Expr {
	for {
		call, ok := expr.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return expr
		}
		expr = call.Args[0]
	}
}

type writeRoutes struct {
	packages   map[string]*lintPackage
	lenient    []string
	unresolved []string
	total      int
}

// resolve finds the package and key of the method a route runs.
func (w *writeRoutes) resolve(from *lintPackage, expr ast.Expr, types map[string]string) (*lintPackage, string) {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return nil, ""
	}
	var owner string
	switch x := sel.X.(type) {
	case *ast.Ident:
		owner = types[x.Name]
	case *ast.SelectorExpr:
		if base, ok := x.X.(*ast.Ident); ok {
			owner = from.fields[types[base.Name]][x.Sel.Name]
		}
	}
	pkg := from
	if name, typ, ok := strings.Cut(owner, "."); ok {
		pkg, owner = w.packages[name], typ
	}
	if pkg == nil || pkg.funcs[owner+"."+sel.Sel.Name] == nil {
		return nil, ""
	}
	return pkg, owner + "." + sel.Sel.Name
}

func (w *writeRoutes) add(from *lintPackage, expr ast.Expr, types map[string]string, where string) {
	w.total++
	expr = handlerExpr(expr)
	if literal, ok := expr.(*ast.FuncLit); ok {
		if from.decodesLeniently("", literal.Body, types, map[string]bool{}) {
			w.lenient = append(w.lenient, from.name+" literal at "+where)
		}
		return
	}
	pkg, key := w.resolve(from, expr, types)
	if pkg == nil {
		w.unresolved = append(w.unresolved, where)
		return
	}
	if pkg.funcIsLenient(key, map[string]bool{}) {
		if pkg.name != "handler" {
			key = pkg.name + "." + key
		}
		w.lenient = append(w.lenient, key)
	}
}

func scanWriteRoutes(fset *token.FileSet, packages map[string]*lintPackage) *writeRoutes {
	w := &writeRoutes{packages: packages}
	for _, p := range packages {
		for _, file := range p.files {
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
					w.addRoutesIn(fset, p, fn)
				}
			}
		}
	}
	slices.Sort(w.lenient)
	w.lenient = slices.Compact(w.lenient)
	return w
}

// addRoutesIn reads the PUT and PATCH routes one function registers.
func (w *writeRoutes) addRoutesIn(fset *token.FileSet, p *lintPackage, fn *ast.FuncDecl) {
	types := declaredTypes(fn)
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if handler, ok := p.isWriteRoute(call); ok {
				w.add(p, handler, types, fset.Position(call.Pos()).String())
			}
		}
		return true
	})
}

// parseLintPackages reads the handler package, the packages under it, and the
// server command, which registers most routes.
func parseLintPackages(t *testing.T, fset *token.FileSet) map[string]*lintPackage {
	t.Helper()
	files := map[string][]*ast.File{}
	for _, root := range []string{".", "../../cmd/server"} {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return walkErr
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			files[file.Name.Name] = append(files[file.Name.Name], file)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	packages := map[string]*lintPackage{}
	for name, parsed := range files {
		packages[name] = newLintPackage(name, parsed)
	}
	return packages
}

func TestNoNewPutOrPatchHandlerDecodesLeniently(t *testing.T) {
	fset := token.NewFileSet()
	got := scanWriteRoutes(fset, parseLintPackages(t, fset))
	if got.total < 60 {
		t.Fatalf("the scan found only %d PUT and PATCH routes: it no longer sees them", got.total)
	}
	if len(got.unresolved) > 0 {
		t.Fatalf("the scan cannot tell which handler these routes run:\n%s", strings.Join(got.unresolved, "\n"))
	}
	for _, key := range got.lenient {
		if !slices.Contains(lenientWriteHandlers, key) {
			t.Errorf("%s decodes a PUT or PATCH body leniently: use decodeStrict (EXC-1089)", key)
		}
	}
	for _, key := range lenientWriteHandlers {
		if !slices.Contains(got.lenient, key) {
			t.Errorf("%s no longer decodes leniently: remove it from lenientWriteHandlers", key)
		}
	}
}

// The scan has to see what it claims to see: give it each shape on purpose.
func TestTheStrictBodyScanReportsWhatItClaimsTo(t *testing.T) {
	src := `package handler
const path = "/named"
type H struct{}
func (h *H) Routes(r R) {
	r.Put("/plain", h.plain)
	r.With(x).Patch(path, h.guard(h.viaHelper))
	r.Put("/strict", h.strict)
	r.Put("/read", h.read)
	r.Method(http.MethodPut, "/method", h.plain2)
	r.Put("/gone", h.missing)
	store.Put("key", h.plain3)
}
func (h *H) plain(w W, r Q)     { json.NewDecoder(r.Body).Decode(&v) }
func (h *H) plain2(w W, r Q)    { json.NewDecoder(r.Body).Decode(&v) }
func (h *H) plain3(w W, r Q)    { json.NewDecoder(r.Body).Decode(&v) }
func (h *H) viaHelper(w W, r Q) { h.decode(r) }
func (h *H) decode(r Q)         { lenientBody(r) }
func lenientBody(r Q)           { json.NewDecoder(r.Body).Decode(&v) }
func (h *H) read(w W, r Q)      { b, _ := io.ReadAll(r.Body); json.Unmarshal(b, &v) }
func (h *H) strict(w W, r Q)    { d := json.NewDecoder(r.Body); d.DisallowUnknownFields(); d.Decode(&v) }`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := scanWriteRoutes(fset, map[string]*lintPackage{"handler": newLintPackage("handler", []*ast.File{file})})
	want := []string{"H.plain", "H.plain2", "H.read", "H.viaHelper"}
	if !slices.Equal(got.lenient, want) || len(got.unresolved) != 1 || got.total != 6 {
		t.Fatalf("lenient %v, unresolved %v, total %d", got.lenient, got.unresolved, got.total)
	}
}
