package k8s

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/labels"
)

func labelSet(m map[string]string) labels.Set { return labels.Set(m) }

// baselineCapabilities are the only ones a pod may add under the "baseline" pod security level that every project
// namespace enforces (client.go ProjectNamespaceLabels). Anything else is refused when the Job's pod is made, and a
// fake client never says so: the reader job asked for DAC_READ_SEARCH and every project delete failed on staging.
var baselineCapabilities = map[string]bool{
	"AUDIT_WRITE": true, "CHOWN": true, "DAC_OVERRIDE": true, "FOWNER": true, "FSETID": true, "KILL": true, "MKNOD": true,
	"NET_BIND_SERVICE": true, "SETFCAP": true, "SETGID": true, "SETPCAP": true, "SETUID": true, "SYS_CHROOT": true,
}

// packageConstants are the string constants the package's code declares, so a capability named by a constant is read too.
func packageConstants(files map[string]*ast.File) map[string]string {
	consts := map[string]string{}
	for _, file := range files {
		ast.Inspect(file, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if !ok || len(spec.Names) != len(spec.Values) {
				return true
			}
			for i, value := range spec.Values {
				if basic, ok := value.(*ast.BasicLit); ok && basic.Kind == token.STRING {
					consts[spec.Names[i].Name], _ = strconv.Unquote(basic.Value)
				}
			}
			return true
		})
	}
	return consts
}

// addedCapabilities are the capabilities a file's []corev1.Capability literals add: Drop lists are not asks.
func addedCapabilities(file *ast.File, consts map[string]string) []string {
	var added []string
	dropped := map[ast.Node]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		if kv, ok := n.(*ast.KeyValueExpr); ok {
			if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Drop" {
				dropped[kv.Value] = true
			}
		}
		if lit, ok := n.(*ast.CompositeLit); ok && !dropped[lit] && isCapabilityList(lit.Type) {
			for _, element := range lit.Elts {
				added = append(added, capabilityName(element, consts))
			}
		}
		return true
	})
	return added
}

func capabilityName(element ast.Expr, consts map[string]string) string {
	switch value := element.(type) {
	case *ast.BasicLit:
		name, _ := strconv.Unquote(value.Value)
		return name
	case *ast.Ident:
		return consts[value.Name]
	}
	return ""
}

// capabilitiesAsked lists every capability the package's code adds, with the file that does.
func capabilitiesAsked(t *testing.T) map[string]string {
	t.Helper()
	packages, err := parser.ParseDir(token.NewFileSet(), ".", func(info fs.FileInfo) bool {
		return !strings.HasSuffix(info.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	asked := map[string]string{}
	for _, pkg := range packages {
		consts := packageConstants(pkg.Files)
		for name, file := range pkg.Files {
			for _, capability := range addedCapabilities(file, consts) {
				asked[capability] = name
			}
		}
	}
	return asked
}

func isCapabilityList(expr ast.Expr) bool {
	array, ok := expr.(*ast.ArrayType)
	if !ok {
		return false
	}
	selector, ok := array.Elt.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == "Capability"
}

// No Job or pod of ours may add a capability baseline refuses. Source-level on purpose: it covers every builder, the
// ones added later too. The real refusal is proven on a namespace that enforces baseline (scripts/k3d-app-disk-baseline.sh).
func TestNoTenantPodAsksForACapabilityBaselineRefuses(t *testing.T) {
	asked := capabilitiesAsked(t)
	if len(asked) == 0 {
		t.Fatal("found no capability list: the scan is broken")
	}
	for capability, file := range asked {
		if !baselineCapabilities[capability] {
			t.Errorf("%s asks for %s, which the baseline pod security level refuses", file, capability)
		}
	}
	// The scan sees what it should: the reader's capability is among them.
	if asked["DAC_OVERRIDE"] == "" {
		t.Error("the scan does not see the disk jobs' DAC_OVERRIDE")
	}
}
