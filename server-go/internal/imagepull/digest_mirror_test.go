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

// An integration test hands a digest-pinned image to the Docker engine (ImagePull, docker run), and
// the engine asks Docker Hub for it even when an image of that digest is already local: the
// anonymous rate limit then fails the run (toomanyrequests). The pinned references of production
// code (sitebuilds.NodeImage, the config Default...Image constants, a docker.io literal with a
// digest) therefore go through Mirrored, which names the ghcr.io mirror when CI sets the prefix.
// Files that run inside a k3s cluster are exempt: its containerd is pointed at the mirror (k3smirror).
func TestEveryIntegrationTestMirrorsItsPinnedImages(t *testing.T) {
	unmirrored, err := unmirroredPins("..")
	if err != nil {
		t.Fatal(err)
	}
	if len(unmirrored) > 0 {
		t.Fatalf("these integration tests pass a digest-pinned image to Docker without imagepull.Mirrored: %v", unmirrored)
	}
}

func TestMirrorGuardCatchesAnUnmirroredPin(t *testing.T) {
	const header = integrationTagLine + "package x\n\nimport (\n\"github.com/excalibase/provisioning-poc/internal/config\"\n\"github.com/excalibase/provisioning-poc/internal/imagepull\"\n\"github.com/excalibase/provisioning-poc/internal/sitebuilds\"\n)\n"
	cases := map[string]string{
		"node image call":        header + "var a = sitebuilds.NodeImage(\"\", \"22\")\n",
		"pinned map":             header + "var a = sitebuilds.PinnedNodeImages[\"22\"]\n",
		"config constant":        header + "var a = config.DefaultSiteBuildPrepareImage\n",
		"docker.io pin":          header + "var a = \"docker.io/library/busybox@sha256:aa\"\n",
		"short hub pin":          header + "var a = \"busybox:1.37.0@sha256:aa\"\n",
		"short hub pin with org": header + "var a = \"grafana/loki:3.7.8@sha256:aa\"\n",
		"mirrored beside a bare": header + "var a = imagepull.Mirrored(config.DefaultAppRunImage)\nvar b = config.DefaultAppBuilderImage\n",
	}
	for name, source := range cases {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, integrationFile), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		if found, err := unmirroredPins(dir); err != nil || len(found) != 1 {
			t.Errorf("%s: want one finding, got %v %v", name, found, err)
		}
	}
}

func TestMirrorGuardAcceptsWhatItShould(t *testing.T) {
	const header = "package x\n\nimport (\n\"github.com/excalibase/provisioning-poc/internal/config\"\n\"github.com/excalibase/provisioning-poc/internal/imagepull\"\n\"github.com/excalibase/provisioning-poc/internal/sitebuilds\"\n)\n"
	cases := map[string]struct{ file, source string }{
		"mirrored":       {integrationFile, integrationTagLine + header + "var a = imagepull.Mirrored(sitebuilds.NodeImage(\"\", \"22\"))\nvar b = imagepull.Mirrored(\"docker.io/library/busybox@sha256:aa\")\n"},
		"k3s file":       {"a_k3s_test.go", integrationTagLine + header + "var a = config.DefaultAppRunImage\n"},
		"live tag":       {"a_live_test.go", "//go:build live\n\n" + header + "var a = config.DefaultAppRunImage\n"},
		"no build tag":   {"a_test.go", header + "var a = config.DefaultAppRunImage\n"},
		"unrelated name": {integrationFile, integrationTagLine + header + "var a = config.DefaultPort\nvar b = \"ghcr.io/x/y@sha256:aa\"\n"},
	}
	for name, tc := range cases {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, tc.file), []byte(tc.source), 0o600); err != nil {
			t.Fatal(err)
		}
		if found, err := unmirroredPins(dir); err != nil || len(found) != 0 {
			t.Errorf("%s: want no finding, got %v %v", name, found, err)
		}
	}
}

const (
	integrationFile    = "a_integration_test.go"
	integrationTagLine = "//go:build integration\n\n"
)

var (
	integrationTag = regexp.MustCompile(`(?m)^//go:build .*\bintegration\b`)
	pinnedConstant = regexp.MustCompile(`^Default\w*Image$`)
)

// unmirroredPins lists "path:line" for each pinned image a Docker-engine integration test names
// outside imagepull.Mirrored.
func unmirroredPins(root string) ([]string, error) {
	var found []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, "_k3s_test.go") {
			return err
		}
		source, err := os.ReadFile(path)
		if err != nil || !integrationTag.Match(source) {
			return err
		}
		fileSet := token.NewFileSet()
		parsed, err := parser.ParseFile(fileSet, path, source, 0)
		if err != nil {
			return err
		}
		for _, node := range unmirroredNodes(parsed) {
			found = append(found, path+":"+strconv.Itoa(fileSet.Position(node.Pos()).Line))
		}
		return nil
	})
	return found, err
}

// unmirroredNodes walks the file keeping the chain of parents, so a pin inside a Mirrored call is skipped.
func unmirroredNodes(parsed *ast.File) []ast.Node {
	var pins []ast.Node
	var stack []ast.Node
	ast.Inspect(parsed, func(node ast.Node) bool {
		if node == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, node)
		if isPinnedImage(node) && !insideMirrored(stack) {
			pins = append(pins, node)
		}
		return true
	})
	return pins
}

func isPinnedImage(node ast.Node) bool {
	switch n := node.(type) {
	case *ast.SelectorExpr:
		return n.Sel.Name == "PinnedNodeImages" || n.Sel.Name == "NodeImage" || pinnedConstant.MatchString(n.Sel.Name)
	case *ast.BasicLit:
		return n.Kind == token.STRING && isHubDigestPin(n.Value)
	}
	return false
}

// isHubDigestPin is true for a string literal naming a Docker Hub image by digest, in the long form
// (docker.io/library/busybox@sha256:..) and the short one (grafana/loki:3.7.8@sha256:..).
func isHubDigestPin(literal string) bool {
	reference, err := strconv.Unquote(literal)
	if err != nil || !strings.Contains(reference, "@sha256:") || strings.ContainsAny(reference, " \n") {
		return false
	}
	_, isHub := hubPath(reference)
	return isHub
}

func insideMirrored(stack []ast.Node) bool {
	for _, ancestor := range stack {
		call, ok := ancestor.(*ast.CallExpr)
		if !ok {
			continue
		}
		if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Mirrored" {
			return true
		}
	}
	return false
}
