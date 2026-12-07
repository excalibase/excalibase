package authz

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestActionNamesItsService(t *testing.T) {
	cases := map[Action]string{
		"app:Deploy":            "app",
		"platform:ManageVault":  ServicePlatform,
		"self:ManageMFA":        ServiceSelf,
		"":                      "",
		"app":                   "",
		"app:":                  "",
		"app:deploy":            "",
		"app:Deploy:More":       "",
		"app:Deploy*":           "",
		"apps:Deploy":           "",
		":Deploy":               "",
		"App:Deploy":            "",
		"app:Deploy ":           "",
		"database:Get2":         "",
		"documentdb:ManageUser": "documentdb",
	}
	for action, want := range cases {
		if got := action.Service(); got != want {
			t.Errorf("%q: service %q, want %q", action, got, want)
		}
	}
}

// A constant left out of All would be an action no policy can name and no
// test sees, so the list is checked against the source itself.
func TestAllListsEveryDeclaredActionOnce(t *testing.T) {
	declared := declaredActions(t)
	listed := map[Action]bool{}
	for _, action := range All() {
		if listed[action] {
			t.Errorf("%s is listed twice", action)
		}
		listed[action] = true
		if !declared[action] {
			t.Errorf("%s is listed but is not a constant in actions.go", action)
		}
		if action.Service() == "" {
			t.Errorf("%s is not <service>:<Verb> of a known service", action)
		}
	}
	for action := range declared {
		if !listed[action] {
			t.Errorf("%s is a constant but missing from All", action)
		}
	}
}

// declaredActions reads the value of every constant in actions.go.
func declaredActions(t *testing.T) map[Action]bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "actions.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	declared := map[Action]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		value, err := strconv.Unquote(literal.Value)
		if err != nil {
			t.Fatal(err)
		}
		if declared[Action(value)] {
			t.Errorf("%q is declared twice", value)
		}
		declared[Action(value)] = true
		return true
	})
	if len(declared) == 0 {
		t.Fatal("no action constants found in actions.go")
	}
	return declared
}

func TestAllReturnsACopy(t *testing.T) {
	first := All()
	if len(first) == 0 {
		t.Fatal("the catalogue is empty")
	}
	first[0] = "changed:ByCaller"
	if All()[0] == first[0] {
		t.Fatal("a caller changed the catalogue")
	}
}

// declaredActions reads only actions.go, so a constant declared elsewhere in
// the package would escape the All check; this keeps them in the one file.
func TestActionConstantsLiveOnlyInActionsGo(t *testing.T) {
	if misplaced := misplacedActionConsts(t, "."); len(misplaced) != 0 {
		t.Errorf("Action constants outside actions.go: %v", misplaced)
	}
}

func TestMisplacedActionConstIsFound(t *testing.T) {
	misplaced := misplacedActionConsts(t, "testdata/misplaced")
	if len(misplaced) != 1 || misplaced[0] != "elsewhere.go:StrayAction" {
		t.Errorf("got %v, want the one stray constant", misplaced)
	}
}

func misplacedActionConsts(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, path := range files {
		name := filepath.Base(path)
		if name == "actions.go" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		found = append(found, actionConstsIn(name, file)...)
	}
	return found
}

func actionConstsIn(name string, file *ast.File) []string {
	var found []string
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			if ident, ok := value.Type.(*ast.Ident); ok && ident.Name == "Action" {
				found = append(found, name+":"+value.Names[0].Name)
			}
		}
	}
	return found
}
