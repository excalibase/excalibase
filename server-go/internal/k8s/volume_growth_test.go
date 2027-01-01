package k8s

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// appDiskOnLVM is a 5Gi app disk on node-a, whose volume group reports free left.
func appDiskOnLVM(t *testing.T, free string, placed bool) (*Client, string) {
	t.Helper()
	yes := true
	class := lvmClass(tenantClass, map[string]string{"volgroup": tenantGroup})
	class.AllowVolumeExpansion = &yes
	pvc := placedClaim(testNamespace, AppDiskClaimName("app-1", 0), tenantClass, "node-a", "5Gi", "5Gi", nil)
	if !placed {
		pvc.Annotations = nil
	}
	c, _, _ := lvmRoomClient(class, pvc)
	seedLVMNodes(t, c, lvmNode("node-a", vgOf("100Gi", free)))
	return c, AppDiskClaimName("app-1", 0)
}

func requested(t *testing.T, c *Client, name string) string {
	t.Helper()
	pvc, err := c.clientset.CoreV1().PersistentVolumeClaims(testNamespace).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	size := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	return size.String()
}

// EXC-1193: an app's disk grows only into room its server has.
func TestGrowAppDisk_IsRefusedWhenItsServerHasNoRoom(t *testing.T) {
	c, name := appDiskOnLVM(t, "2Gi", true)
	err := c.GrowAppDisk(context.Background(), testNamespace, "app-1", 0, "8Gi")
	if !errors.Is(err, ErrNoVolumeRoom) || requested(t, c, name) != "5Gi" {
		t.Fatalf("err = %v, asked %s; want a refusal and 5Gi", err, requested(t, c, name))
	}
}

func TestGrowAppDisk_GrowsWhereTheServerHasRoom(t *testing.T) {
	for name, fixture := range map[string]struct {
		free   string
		placed bool
	}{"room": {"3Gi", true}, "not placed on a server yet": {"0", false}} {
		c, claimName := appDiskOnLVM(t, fixture.free, fixture.placed)
		if err := c.GrowAppDisk(context.Background(), testNamespace, "app-1", 0, "8Gi"); err != nil || requested(t, c, claimName) != "8Gi" {
			t.Errorf("%s: err = %v, asked %s", name, err, requested(t, c, claimName))
		}
	}
}

// volumeGrowers are every function that asks an existing volume for more, each with the room check it makes.
// A new one fails the test below until it is listed with a check (EXC-1193).
var volumeGrowers = map[string]string{
	"k8s/GrowAppDisk":            "requireClaimGrowth",
	"service/ResizeStorage":      "requireDiskGrowth",
	"service/checkTierChange":    "requireRoomForPlan",
	"service/reserveMySQLPlan":   "requireMySQLDiskGrowth",
	"service/resizeMySQLStorage": "requireMySQLDiskGrowth",
	// The room check of a MySQL plan move (EXC-1244): it renders the grown cluster to learn the volume.
	"service/requireRoomForMySQLPlan": "requireRoomOnNodes",
	// The extra gigabyte of a full Free database (EXC-1046): the first ask, and asking again.
	"service/grow":   "requireDiskGrowth",
	"service/regrow": "requireDiskGrowth",
}

// growCalls write a bigger size; the builders among them are only as safe as their callers, which are listed.
var growCalls = []string{"WithStorageSize", "retieredCluster", "WithTier", "WithTierReady", "WithMySQLTier", "WithMySQLDisk", "SetDisk", "SetPlan", "ApplyPlan",
	"WithDiskRescue", "GrowClusterVolumes", "WithPlanDisk"}

// growBuilders compose those calls and write nothing themselves.
var growBuilders = []string{"retieredCluster", "SetPlan", "ApplyPlan", "SetDisk", "WithMySQLTier", "WithMySQLDisk", "WithStorageSize", "WithTier", "WithTierReady", "WithDiskRescue", "WithPlanDisk",
	// It renders a plan only to compare it with the running one.
	"planChangeRestarts",
	// The room checks themselves: they render the changed cluster to learn the volume to ask about (EXC-1260).
	"requireRoomForPlan", "requireMySQLDiskGrowth",
	// The change SetPlan writes, built apart so it can be read back after a failed write (EXC-1244).
	"planChange"}

func TestEveryVolumeThatGrowsIsCheckedForRoom(t *testing.T) {
	found := volumeGrowingFunctions(t, ".", "../service", "../provisioner", "../warmpool", "../handler")
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if check, listed := volumeGrowers[name]; !listed || !found[name][check] {
			t.Errorf("%s grows a volume: check the server's room first and list it with that check", name)
		}
	}
	for name := range volumeGrowers {
		if found[name] == nil {
			t.Errorf("%s no longer grows a volume: take it off the list", name)
		}
	}
}

// volumeGrowingFunctions is every function of the packages that grows a volume, with what it calls.
func volumeGrowingFunctions(t *testing.T, dirs ...string) map[string]map[string]bool {
	t.Helper()
	found := map[string]map[string]bool{}
	for _, dir := range dirs {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if !strings.HasSuffix(file, "_test.go") {
				addVolumeGrowers(t, file, found)
			}
		}
	}
	return found
}

func addVolumeGrowers(t *testing.T, file string, found map[string]map[string]bool) {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range parsed.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || slices.Contains(growBuilders, fn.Name.Name) {
			continue
		}
		calls := calledNames(fn)
		if assignsStorageRequest(fn) || slices.ContainsFunc(growCalls, func(name string) bool { return calls[name] }) {
			found[parsed.Name.Name+"/"+fn.Name.Name] = calls
		}
	}
}

func calledNames(fn *ast.FuncDecl) map[string]bool {
	calls := map[string]bool{}
	ast.Inspect(fn, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			switch f := call.Fun.(type) {
			case *ast.SelectorExpr:
				calls[f.Sel.Name] = true
			case *ast.Ident:
				calls[f.Name] = true
			}
		}
		return true
	})
	return calls
}

// assignsStorageRequest reports a claim's storage request being set: an existing volume asked for more.
func assignsStorageRequest(fn *ast.FuncDecl) bool {
	found := false
	ast.Inspect(fn, func(node ast.Node) bool {
		if assign, ok := node.(*ast.AssignStmt); ok {
			found = found || slices.ContainsFunc(assign.Lhs, isStorageEntry)
		}
		return true
	})
	return found
}

func isStorageEntry(expr ast.Expr) bool {
	index, ok := expr.(*ast.IndexExpr)
	if !ok {
		return false
	}
	key, ok := index.Index.(*ast.SelectorExpr)
	return ok && key.Sel.Name == "ResourceStorage"
}
