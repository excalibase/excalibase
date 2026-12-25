package proxyexec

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

// The proxy takes a shell only as `bash -c <script>`, `sh -c <script>` or `sh -s`. A command no unit test
// runs never reaches Check, so every shell command written out in the platform's code is read here too
// (EXC-944, EXC-1232).
func TestEveryShellCommandIsOneTheProxyAdmits(t *testing.T) {
	seen := 0
	for _, dir := range []string{"../../service", "../../provisioner", "../../hostmonitor"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no sources in %s: %v", dir, err)
		}
		for _, file := range files {
			if !strings.HasSuffix(file, "_test.go") {
				seen += checkFile(t, file)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no shell command found: the scan no longer reads the code")
	}
}

func checkFile(t *testing.T, file string) int {
	t.Helper()
	source, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	set := token.NewFileSet()
	parsed, err := parser.ParseFile(set, file, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	refuse := func(n ast.Node, why string) {
		t.Errorf("%s: %s: the engine proxy refuses it", set.Position(n.Pos()), why)
	}
	ast.Inspect(parsed, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.KeyValueExpr:
			// A container's entrypoint is not an exec.
			key, ok := node.Key.(*ast.Ident)
			return !ok || key.Name != "Entrypoint"
		case *ast.CallExpr:
			if name, ok := node.Fun.(*ast.Ident); ok && name.Name == "append" && len(node.Args) > 1 {
				if _, isShell := shellWords(node.Args[0]); isShell {
					refuse(node, "arguments added after a shell command")
				}
			}
		case *ast.CompositeLit:
			words, isShell := shellWords(node)
			if !isShell {
				return true
			}
			seen++
			script := len(words) == 3 && words[1] == "-c"
			stdin := len(words) == 2 && words[0] == "sh" && words[1] == "-s"
			if !script && !stdin {
				refuse(node, words[0]+" with "+strconv.Itoa(len(words)-1)+" arguments")
			}
		}
		return true
	})
	return seen
}

// shellWords are the elements of a list that starts with a shell, "" for one that is not a literal.
func shellWords(expr ast.Expr) ([]string, bool) {
	list, ok := expr.(*ast.CompositeLit)
	if !ok || len(list.Elts) == 0 {
		return nil, false
	}
	words := make([]string, len(list.Elts))
	for i, element := range list.Elts {
		if literal, ok := element.(*ast.BasicLit); ok && literal.Kind == token.STRING {
			words[i], _ = strconv.Unquote(literal.Value)
		}
	}
	return words, words[0] == "bash" || words[0] == "sh"
}
