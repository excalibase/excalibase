package imagepull

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// mirrorList is the repository's one list of images CI mirrors.
const mirrorList = "../../../deploy/ci/mirror-images.txt"

var (
	// anyBuildTag matches the tags of tests that start containers: integration, live and k3s ones.
	anyBuildTag = regexp.MustCompile(`(?m)^//go:build .*\b(integration|live)\b`)
	imageShape  = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]*:[A-Za-z0-9._-]+$`)
	// fakeMarkers name references that are test data: nothing pulls them.
	fakeMarkers = []string{"acme/", "ghcr.io/a/", "does-not-exist", "never-published"}
)

// A test that starts a container must name its image by digest, through internal/testutil/testimages:
// a floating tag lets a run use an image nobody chose and asks the registry on every run.
func TestNoIntegrationTestNamesAFloatingImage(t *testing.T) {
	found, err := floatingImages("..", mirroredRepositories(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(found) > 0 {
		t.Fatalf("these integration tests name an image by tag only; use a pinned constant from testimages: %v", found)
	}
}

func TestFloatingImageGuardCatchesATagOnly(t *testing.T) {
	repositories := map[string]bool{"postgres": true, "grafana/loki": true}
	cases := map[string]string{
		"official image":     `var a = "postgres:16-alpine"`,
		"organisation image": `var a = "grafana/loki:3.7.8"`,
		"other registry":     `var a = "registry.k8s.io/pause:3.10"`,
		"docker.io spelling": `var a = "docker.io/library/postgres:16"`,
	}
	for name, declaration := range cases {
		dir := t.TempDir()
		source := integrationTagLine + "package x\n\n" + declaration + "\n"
		if err := os.WriteFile(filepath.Join(dir, integrationFile), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		if found, err := floatingImages(dir, repositories); err != nil || len(found) != 1 {
			t.Errorf("%s: want one finding, got %v %v", name, found, err)
		}
	}
}

func TestFloatingImageGuardReadsTaggedHelpersToo(t *testing.T) {
	dir := t.TempDir()
	source := integrationTagLine + "package x\n\nvar a = \"postgres:16-alpine\"\n"
	if err := os.WriteFile(filepath.Join(dir, "helper.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	if found, err := floatingImages(dir, map[string]bool{"postgres": true}); err != nil || len(found) != 1 {
		t.Errorf("want one finding in a tagged helper, got %v %v", found, err)
	}
}

func TestFloatingImageGuardCatchesATagJoinedFromAVariable(t *testing.T) {
	dir := t.TempDir()
	source := integrationTagLine + "package x\n\nfunc image(major string) string { return \"postgres:\" + major }\n"
	if err := os.WriteFile(filepath.Join(dir, integrationFile), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	if found, err := floatingImages(dir, map[string]bool{"postgres": true}); err != nil || len(found) != 1 {
		t.Errorf("want one finding for a joined tag, got %v %v", found, err)
	}
	other := integrationTagLine + "package x\n\nfunc url(port string) string { return \"localhost:\" + port }\n"
	if err := os.WriteFile(filepath.Join(dir, integrationFile), []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	if found, err := floatingImages(dir, map[string]bool{"postgres": true}); err != nil || len(found) != 0 {
		t.Errorf("an address join is not an image, got %v %v", found, err)
	}
}

func TestFloatingImageGuardAcceptsPinsAndTestData(t *testing.T) {
	repositories := map[string]bool{"postgres": true}
	declarations := []string{
		`var a = "postgres:16-alpine@sha256:aa"`,
		`var a = "ghcr.io/acme/storefront:1.4.2"`,
		`var a = "docker.io/excalibase/does-not-exist:0"`,
		`var a = "metrics:read"`,
		`var a = "user:u1"`,
	}
	for _, declaration := range declarations {
		dir := t.TempDir()
		source := integrationTagLine + "package x\n\n" + declaration + "\n"
		if err := os.WriteFile(filepath.Join(dir, integrationFile), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		if found, err := floatingImages(dir, repositories); err != nil || len(found) != 0 {
			t.Errorf("%s: want no finding, got %v %v", declaration, found, err)
		}
	}
}

// mirroredRepositories reads the repositories (no tag, no digest) of every image CI mirrors.
func mirroredRepositories(t *testing.T) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(filepath.FromSlash(mirrorList))
	if err != nil {
		t.Fatal(err)
	}
	repositories := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		entry := strings.TrimSpace(strings.SplitN(line, "#", 2)[0])
		if entry == "" {
			continue
		}
		entry, _, _ = strings.Cut(entry, "@")
		if last := entry[strings.LastIndex(entry, "/")+1:]; strings.Contains(last, ":") {
			entry = entry[:strings.LastIndex(entry, ":")]
		}
		repositories[entry] = true
	}
	return repositories
}

// floatingImages lists "path:line" for each string literal in an integration or live test that names
// a mirrored repository, or any other registry's image, by tag without a digest. Helpers that carry an
// integration or live build tag count too: a shared test database image is started by many tests.
func floatingImages(root string, repositories map[string]bool) ([]string, error) {
	var found []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		inFile, err := floatingInFile(path, repositories)
		found = append(found, inFile...)
		return err
	})
	return found, err
}

// floatingInFile is floatingImages for one file; a file without an integration or live tag has none.
func floatingInFile(path string, repositories map[string]bool) ([]string, error) {
	source, err := os.ReadFile(path)
	if err != nil || !anyBuildTag.Match(source) {
		return nil, err
	}
	fileSet := token.NewFileSet()
	parsed, err := parser.ParseFile(fileSet, path, source, 0)
	if err != nil {
		return nil, err
	}
	var found []string
	ast.Inspect(parsed, func(node ast.Node) bool {
		if isFloatingNode(node, repositories) {
			found = append(found, path+":"+strconv.Itoa(fileSet.Position(node.Pos()).Line))
		}
		return true
	})
	return found, nil
}

func isFloatingNode(node ast.Node, repositories map[string]bool) bool {
	switch n := node.(type) {
	case *ast.BasicLit:
		return n.Kind == token.STRING && isFloatingImage(n.Value, repositories)
	case *ast.BinaryExpr:
		return isTagJoin(n, repositories)
	}
	return false
}

// isTagJoin is true for "repo:" + x where repo is a mirrored repository: the tag comes from a variable,
// so the image is floating whatever x holds.
func isTagJoin(expression *ast.BinaryExpr, repositories map[string]bool) bool {
	literal, ok := expression.X.(*ast.BasicLit)
	if expression.Op != token.ADD || !ok || literal.Kind != token.STRING {
		return false
	}
	prefix, err := strconv.Unquote(literal.Value)
	if err != nil || !strings.HasSuffix(prefix, ":") {
		return false
	}
	path, isHub := hubPath(strings.TrimSuffix(prefix, ":"))
	return isHub && repositories[path]
}

func isFloatingImage(quoted string, repositories map[string]bool) bool {
	reference, err := strconv.Unquote(quoted)
	if err != nil || strings.Contains(reference, "@sha256:") || !imageShape.MatchString(reference) {
		return false
	}
	for _, marker := range fakeMarkers {
		if strings.Contains(reference, marker) {
			return false
		}
	}
	repository := reference[:strings.LastIndex(reference, ":")]
	path, isHub := hubPath(repository)
	if isHub {
		return repositories[path]
	}
	return true
}

// A pinned test image that the mirror does not hold at that digest fails in CI with a pull error,
// so each Docker Hub constant of testimages must be a line of the mirror list, digest included.
func TestEveryTestImageIsListedForTheMirrorAtItsDigest(t *testing.T) {
	raw, err := os.ReadFile(filepath.FromSlash(mirrorList))
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		if entry := strings.TrimSpace(strings.SplitN(line, "#", 2)[0]); entry != "" {
			listed[entry] = true
		}
	}
	constants, err := os.ReadFile("../testutil/testimages/testimages.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, match := range regexp.MustCompile(`= "([^"@]+)"`).FindAllStringSubmatch(string(constants), -1) {
		t.Errorf("testimages names %s without a digest", match[1])
	}
	pinned := regexp.MustCompile(`= "([^"]+@sha256:[0-9a-f]+)"`).FindAllStringSubmatch(string(constants), -1)
	if len(pinned) == 0 {
		t.Fatal("no pinned image found in testimages")
	}
	for _, match := range pinned {
		reference := match[1]
		if _, isHub := hubPath(strings.SplitN(reference, "@", 2)[0]); isHub && !listed[reference] {
			t.Errorf("%s is not in %s with that digest", reference, mirrorList)
		}
	}
}
