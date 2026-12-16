package features

import (
	"bufio"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const allowedFile = "allowed_flags.txt"

// allowedFlags reads allowed_flags.txt: every line is "<name> | <reason>", and a flag without a reason is refused.
func allowedFlags(t *testing.T) map[string]string {
	t.Helper()
	file, err := os.Open(allowedFile)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	allowed := map[string]string{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, reason, ok := strings.Cut(line, "|")
		name, reason = strings.TrimSpace(name), strings.TrimSpace(reason)
		if !ok || name == "" || reason == "" {
			t.Fatalf("%s: %q needs the form <name> | <one-line reason>", allowedFile, line)
		}
		allowed[name] = reason
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return allowed
}

// declaredFlags are the string values of every constant of type Feature in features.go.
func declaredFlags(t *testing.T) []string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), "features.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	ast.Inspect(parsed, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok {
			return true
		}
		if ident, isIdent := spec.Type.(*ast.Ident); !isIdent || ident.Name != "Feature" {
			return true
		}
		for _, value := range spec.Values {
			if literal, isLit := value.(*ast.BasicLit); isLit {
				name, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal(err)
				}
				names = append(names, name)
			}
		}
		return true
	})
	return names
}

func envName(flag string) string { return "FEATURE_" + strings.ToUpper(flag) }

func TestEveryFlagIsAllowed(t *testing.T) {
	allowed := allowedFlags(t)
	for _, name := range declaredFlags(t) {
		if _, ok := allowed[name]; !ok {
			t.Errorf("features.go declares %q, which is not in %s: only money, hidden-from-clients and risky-infra flags are allowed; a feature that needs settings is decided by its settings", name, allowedFile)
		}
	}
}

func TestAllowedListHasNoStaleFlag(t *testing.T) {
	declared := map[string]bool{}
	for _, name := range declaredFlags(t) {
		declared[name] = true
	}
	for name := range allowedFlags(t) {
		if !declared[name] {
			t.Errorf("%s lists %q, which features.go no longer declares: remove the line", allowedFile, name)
		}
	}
}

var featureVariable = regexp.MustCompile(`\bFEATURE_[A-Z0-9_]+\b`)

// TestNoUnlistedFeatureVariable checks the files an operator sets a flag in: the chart's values and the single-host compose and init files.
func TestNoUnlistedFeatureVariable(t *testing.T) {
	allowedEnv := map[string]bool{}
	for name := range allowedFlags(t) {
		allowedEnv[envName(name)] = true
	}
	root := filepath.Join("..", "..", "..")
	paths := []string{
		"charts/provisioning/values.yaml", "charts/provisioning/values-dev.yaml",
		"deploy/single-host/compose.yaml", "deploy/single-host/compose.app-registry.yaml", "deploy/single-host/init.sh",
	}
	templates, _ := filepath.Glob(filepath.Join(root, "charts/provisioning/templates/*"))
	for _, path := range templates {
		rel, _ := filepath.Rel(root, path)
		paths = append(paths, rel)
	}
	var unlisted []string
	for _, rel := range paths {
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			if rel == "charts/provisioning/values.yaml" {
				t.Fatalf("the chart's values file must be checked: %v", err)
			}
			continue
		}
		for _, variable := range featureVariable.FindAllString(string(data), -1) {
			if !allowedEnv[variable] {
				unlisted = append(unlisted, rel+": "+variable)
			}
		}
	}
	sort.Strings(unlisted)
	for _, entry := range slicesCompact(unlisted) {
		t.Errorf("%s is not an allowed flag (see %s)", entry, allowedFile)
	}
}

// TestNoUnlistedFeatureVariableInGo checks that no Go file reads or names a FEATURE_ variable that is not an allowed flag;
// the one list of retired names, which only warns an operator, is exempt.
func TestNoUnlistedFeatureVariableInGo(t *testing.T) {
	allowedEnv := map[string]bool{}
	for name := range allowedFlags(t) {
		allowedEnv[envName(name)] = true
	}
	quoted := regexp.MustCompile(`"FEATURE_[A-Z0-9_]+"`)
	root := filepath.Join("..", "..")
	var unlisted []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || filepath.Base(path) == "retired_flags.go" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, literal := range quoted.FindAllString(string(data), -1) {
			if !allowedEnv[strings.Trim(literal, `"`)] {
				unlisted = append(unlisted, path+": "+literal)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range slicesCompact(unlisted) {
		t.Errorf("%s is not an allowed flag (see %s)", entry, allowedFile)
	}
}

func slicesCompact(in []string) []string {
	var out []string
	for i, value := range in {
		if i == 0 || value != in[i-1] {
			out = append(out, value)
		}
	}
	return out
}
