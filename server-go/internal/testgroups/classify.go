package testgroups

import (
	"cmp"
	"fmt"
	"go/ast"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Group is where a test runs.
type Group string

// The groups. NotRun is a test neither CI build holds (live clusters, k3d).
const (
	Unit        Group = "unit"
	Integration Group = "integration"
	NotRun      Group = "notrun"
)

// Test is one test function and its group.
type Test struct {
	Dir, Name string
	Group     Group
	// Plain and Tagged say whether the build without tags and the one with -tags=integration hold it.
	Plain, Tagged bool
	BuildLine     string
}

var testName = regexp.MustCompile(`^(Test|Example|Fuzz)[A-Za-z0-9_]*$`)

// Classify lists every test under internal, pkg and cmd of the module at root, once each.
func Classify(root string) ([]Test, error) {
	module, err := moduleOf(root)
	if err != nil {
		return nil, err
	}
	files, err := scan(root)
	if err != nil {
		return nil, err
	}
	var graphs [builds]graph
	for index := range graphs {
		graphs[index] = buildGraph(files, index, module)
	}
	found := testsOf(files)
	if err := neverRun(found, graphs); err != nil {
		return nil, err
	}
	return sortedTests(found, graphs), nil
}

func moduleOf(root string) (string, error) {
	content, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(content), "\n")
	return strings.TrimSpace(strings.TrimPrefix(line, "module ")), nil
}

// declaration is where a test is declared, over all the files that declare the same name.
type declaration struct {
	inBuild   [builds]bool
	buildLine string
}

func testsOf(files []*file) map[symbol]declaration {
	found := map[symbol]declaration{}
	for _, source := range files {
		if !source.isTest {
			continue
		}
		for _, decl := range source.syntax.Decls {
			function, ok := decl.(*ast.FuncDecl)
			if !ok || function.Recv != nil || function.Name.Name == "TestMain" || !testName.MatchString(function.Name.Name) {
				continue
			}
			key := symbol{source.dir, function.Name.Name}
			known := found[key]
			for index := range source.inBuild {
				known.inBuild[index] = known.inBuild[index] || source.inBuild[index]
			}
			known.buildLine = source.buildLine
			found[key] = known
		}
	}
	return found
}

func sortedTests(found map[symbol]declaration, graphs [builds]graph) []Test {
	tests := make([]Test, 0, len(found))
	for key, where := range found {
		tests = append(tests, Test{
			Dir: key.dir, Name: key.name, Group: groupOf(key, where, graphs),
			Plain: where.inBuild[untagged], Tagged: where.inBuild[integration], BuildLine: where.buildLine,
		})
	}
	slices.SortFunc(tests, func(a, b Test) int {
		return cmp.Compare(a.line(), b.line())
	})
	return tests
}

func (t Test) line() string { return string(t.Group) + " " + t.Dir + " " + t.Name }

// groupOf: an untagged test that starts nothing is a unit test, every other test is an integration test.
func groupOf(key symbol, where declaration, graphs [builds]graph) Group {
	switch {
	case !where.inBuild[untagged] && !where.inBuild[integration]:
		return NotRun
	case where.inBuild[untagged] && !testFacts(graphs[untagged], key).starts:
		return Unit
	}
	return Integration
}

// neverRun refuses a test that needs a container and that only the plain build holds: its group is
// run with -tags=integration, so it would run nowhere.
func neverRun(found map[symbol]declaration, graphs [builds]graph) error {
	var lost []string
	for key, where := range found {
		if where.inBuild[untagged] && !where.inBuild[integration] && testFacts(graphs[untagged], key).starts {
			lost = append(lost, key.dir+" "+key.name)
		}
	}
	if len(lost) == 0 {
		return nil
	}
	slices.Sort(lost)
	return fmt.Errorf("these tests start a container but -tags=integration does not build them: %s", strings.Join(lost, ", "))
}

// testFacts is what a test reaches, its package's TestMain included.
func testFacts(g graph, key symbol) facts {
	total := g.reach(key)
	total.merge(g.reach(symbol{key.dir, "TestMain"}))
	return total
}
