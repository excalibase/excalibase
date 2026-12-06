package authz

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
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
	file, err := parser.ParseFile(token.NewFileSet(), "actions.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	declared := map[Action]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok || len(spec.Values) != 1 {
			return true
		}
		literal, ok := spec.Values[0].(*ast.BasicLit)
		if !ok {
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
