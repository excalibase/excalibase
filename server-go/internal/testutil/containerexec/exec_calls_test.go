package containerexec

import (
	"go/ast"
	"go/types"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// A container Exec that is not run through Run can report exit 0 before the
// command has finished (EXC-495), so a failure passes. The guard asks the type
// checker, not the spelling: any use of a method shaped like a container's Exec
// outside containerexec.go fails, whatever its receiver, context variable or
// options are called, and whether it is called or only taken as a value.
func TestNoContainerExecOutsideRun(t *testing.T) {
	uses := containerExecUses(t, filepath.Join("..", "..", ".."), "./...")
	for _, position := range uses {
		t.Errorf("%s: container Exec used directly; use containerexec.Run or Must", position)
	}
}

// Each shape below drains nothing the guard can see; a guard that missed one
// would let an undrained Exec back in.
func TestGuardFlagsEveryExecShape(t *testing.T) {
	uses := containerExecUses(t, ".", "./testdata/shapes")
	if len(uses) != 7 {
		t.Fatalf("want the 7 uses in testdata/shapes flagged (renamed ctx, forwarded options, method value, drained, interface, goroutine, method expression), got %v", uses)
	}
}

func containerExecUses(t *testing.T, dir, pattern string) []string {
	t.Helper()
	cfg := &packages.Config{
		Mode:       packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports | packages.NeedDeps,
		Dir:        dir,
		Tests:      true,
		BuildFlags: []string{"-tags=integration,live"},
	}
	loaded, err := packages.Load(cfg, pattern)
	if err != nil {
		t.Fatal(err)
	}
	found := newUniquePositions()
	for _, pkg := range loaded {
		for _, loadErr := range pkg.Errors {
			t.Fatalf("%s: %v", pkg.PkgPath, loadErr)
		}
		for _, file := range pkg.Syntax {
			if !isRunSource(pkg.Fset.Position(file.Pos()).Filename) {
				found.add(execPositions(pkg, file))
			}
		}
	}
	return found.sorted()
}

// isRunSource is the one file allowed to call Exec: this package's own containerexec.go.
func isRunSource(filename string) bool {
	return strings.HasSuffix(filepath.ToSlash(filename), "/internal/testutil/containerexec/containerexec.go")
}

// uniquePositions keeps each position once: a package and its test variant share files.
type uniquePositions struct {
	seen  map[string]bool
	found []string
}

func newUniquePositions() *uniquePositions { return &uniquePositions{seen: map[string]bool{}} }

func (u *uniquePositions) add(positions []string) {
	for _, position := range positions {
		if !u.seen[position] {
			u.seen[position] = true
			u.found = append(u.found, position)
		}
	}
}

func (u *uniquePositions) sorted() []string {
	sort.Strings(u.found)
	return u.found
}

func execPositions(pkg *packages.Package, file *ast.File) []string {
	var positions []string
	ast.Inspect(file, func(node ast.Node) bool {
		selector, ok := node.(*ast.SelectorExpr)
		if ok && selector.Sel.Name == "Exec" && isContainerExec(pkg.TypesInfo.Uses[selector.Sel]) {
			positions = append(positions, pkg.Fset.Position(selector.Pos()).String())
		}
		return true
	})
	return positions
}

// isContainerExec matches Exec(context.Context, []string, ...ProcessOption) (int, io.Reader, error).
func isContainerExec(object types.Object) bool {
	method, ok := object.(*types.Func)
	if !ok {
		return false
	}
	signature := method.Type().(*types.Signature)
	params, results := signature.Params(), signature.Results()
	if params.Len() != 3 || results.Len() != 3 || !signature.Variadic() {
		return false
	}
	return types.TypeString(params.At(0).Type(), nil) == "context.Context" &&
		types.TypeString(params.At(1).Type(), nil) == "[]string" &&
		types.TypeString(results.At(0).Type(), nil) == "int" &&
		types.TypeString(results.At(1).Type(), nil) == "io.Reader" &&
		types.TypeString(results.At(2).Type(), nil) == "error"
}
