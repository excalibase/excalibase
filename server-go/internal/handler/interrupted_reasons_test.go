package handler

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// EXC-1173: every sentence the service stores for work that was interrupted tells the customer what to do next,
// so each one must reach them. The constants are read from the source: a new one is covered without a line here.
func TestPublicFailureMessage_ShowsEveryInterruptedReason(t *testing.T) {
	reasons := interruptedReasons(t, filepath.Join("..", "service"))
	if len(reasons) < 6 {
		t.Fatalf("found %d interrupted reasons, the scan lost some: %v", len(reasons), reasons)
	}
	for name, sentence := range reasons {
		if got := publicFailureMessage(sentence); got != sentence {
			t.Errorf("%s is withheld from the customer: add it to customerSafeFailures", name)
		}
	}
}

// interruptedReasons are the string constants of a package whose name ends in InterruptedReason.
func interruptedReasons(t *testing.T, dir string) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]string{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if ok {
				addInterruptedReasons(t, spec, found)
			}
			return !ok
		})
	}
	return found
}

func addInterruptedReasons(t *testing.T, spec *ast.ValueSpec, found map[string]string) {
	t.Helper()
	for i, name := range spec.Names {
		if !strings.HasSuffix(strings.ToLower(name.Name), "interruptedreason") || i >= len(spec.Values) {
			continue
		}
		literal, ok := spec.Values[i].(*ast.BasicLit)
		if !ok {
			t.Fatalf("%s is not one plain string; this test cannot read it", name.Name)
		}
		sentence, err := strconv.Unquote(literal.Value)
		if err != nil {
			t.Fatal(err)
		}
		found[name.Name] = sentence
	}
}
