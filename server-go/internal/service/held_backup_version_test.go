package service

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
)

func TestTheHeadOfADumpNamesItsPostgres(t *testing.T) {
	for name, c := range map[string]struct {
		head string
		want int
	}{
		"14":                       {pgDumpHead(14, "14.25 (Debian 14.25-1.pgdg13+1)"), 14},
		"15":                       {pgDumpHead(14, "15.20"), 15},
		"16":                       {pgDumpHead(15, "16.16"), 16},
		"17":                       {pgDumpHead(16, "17.12 (Debian 17.12-1.pgdg13+1)"), 17},
		"a beta":                   {pgDumpHead(16, "18beta1"), 18},
		"not a dump":               {"this is not a dump", 0},
		"empty":                    {"", 0},
		"cut inside the version":   {pgDumpHead(16, "17.12")[:60], 0},
		"empty version":            {pgDumpHead(16, ""), 0},
		"a number no Postgres has": {pgDumpHead(16, "4711.1"), 0},
		"another tool's version":   {strings.Replace(pgDumpHead(16, "17.12"), "17.12", "27.12", 1), 0},
		"no number in the version": {pgDumpHead(16, "devel"), 0},
		"a later archive layout":   {"PGDMP\x02\x00\x00\x04\x08\x01" + pgDumpHead(16, "17.12")[11:], 0},
	} {
		t.Run(name, func(t *testing.T) {
			if got, ok := heldServerMajor([]byte(c.head)); got != c.want || ok != (c.want > 0) {
				t.Errorf("major %d %v, want %d", got, ok, c.want)
			}
		})
	}
}

func TestARestoreTakesTheOldMajorOrTheNextNewerOne(t *testing.T) {
	for name, c := range map[string]struct {
		old     int
		offered []int
		want    string
		err     error
	}{
		"still offered":                      {14, []int{14, 15, 16, 17}, "14", nil},
		"no longer offered":                  {14, []int{16, 17, 18}, "16", nil},
		"not said":                           {0, []int{14, 15, 16, 17}, "17", nil},
		"the order of the list is no matter": {15, []int{17, 16, 14}, "16", nil},
		"newer than all":                     {18, []int{16, 17}, "", ErrHeldBackupNewer},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := restoreMajor(c.old, c.offered); got != c.want || !errors.Is(err, c.err) {
				t.Errorf("got %q %v", got, err)
			}
		})
	}
	if got := offeredMajors(); len(got) != len(config.PostgresMajors()) {
		t.Errorf("offered %v", got)
	}
}

// Every cut and every single damaged byte of a head ends in its true major or in "not known", which gives the newest.
func TestADamagedHeadIsNeverAnotherPostgres(t *testing.T) {
	whole := []byte(pgDumpHead(16, "15.20 (Debian 15.20-1.pgdg13+1)"))
	check := func(what string, head []byte) {
		t.Helper()
		got, ok := heldServerMajor(head)
		if (ok && got != 15) || (!ok && got != 0) {
			t.Errorf("%s: Postgres %d", what, got)
		}
		if major, err := restoreMajor(got, []int{14, 15, 16, 17}); err != nil || (major != "15" && major != "17") {
			t.Errorf("%s: the new database gets %q %v", what, major, err)
		}
	}
	for i := range whole {
		check(fmt.Sprintf("cut at %d", i), whole[:i])
		for _, damage := range []byte{0x01, 0x02, 0x10, 0x80, 0xff} {
			head := slices.Clone(whole)
			head[i] ^= damage
			check(fmt.Sprintf("byte %d ^ %x", i, damage), head)
		}
	}
}

var heldReasonName = regexp.MustCompile("^[Hh]eldRestore.*Reason(Before)?$")

// A reason somebody adds to this restore is in HeldRestoreReasons, whose sentences the customer reads (handler test
// TestTheOwnerReadsWhyAKeptBackupWasNotRestored), and no raw text is handed to the calls that store one.
func TestEveryReasonOfAKeptBackupsRestoreIsKnown(t *testing.T) {
	packages, err := parser.ParseDir(token.NewFileSet(), ".", func(f fs.FileInfo) bool { return !strings.HasSuffix(f.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	reasons, calls := 0, 0
	ast.Inspect(packages["service"], func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.ValueSpec:
			reasons += checkHeldReasons(t, n)
		case *ast.CallExpr:
			if storesHeldReason(n) {
				calls++
				checkStoredReason(t, n.Args[len(n.Args)-1])
			}
		}
		return true
	})
	if reasons != len(HeldRestoreReasons()) || calls < 5 {
		t.Errorf("found %d reasons and %d calls: this test no longer sees them", reasons, calls)
	}
}

// checkHeldReasons counts the reasons a declaration holds: each is one fixed sentence of the list.
func checkHeldReasons(t *testing.T, spec *ast.ValueSpec) int {
	t.Helper()
	found := 0
	for i, ident := range spec.Names {
		if !heldReasonName.MatchString(ident.Name) {
			continue
		}
		found++
		text, ok := spec.Values[i].(*ast.BasicLit)
		if !ok {
			t.Errorf("%s is not one fixed sentence", ident.Name)
			continue
		}
		if said, _ := strconv.Unquote(text.Value); !slices.Contains(HeldRestoreReasons(), said) {
			t.Errorf("%s is not in HeldRestoreReasons: the customer would never read it", ident.Name)
		}
	}
	return found
}

// storesHeldReason is a call whose last argument is the reason of a failed restore; fail is the restorer's own, with six.
func storesHeldReason(call *ast.CallExpr) bool {
	callee, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch callee.Sel.Name {
	case "RemoveFailedRestoredDatabase", "removeUnloadedDatabase":
		return len(call.Args) >= 4
	case "fail":
		on, ok := callee.X.(*ast.Ident)
		return ok && on.Name == "r" && len(call.Args) == 6
	}
	return false
}

// checkStoredReason allows a reason of the list, the parameter that carries one, and failureReasonOf, which answers one.
func checkStoredReason(t *testing.T, stored ast.Expr) {
	t.Helper()
	switch value := stored.(type) {
	case *ast.Ident:
		if value.Name != "reason" && !heldReasonName.MatchString(value.Name) {
			t.Errorf("%s is stored, not a reason of HeldRestoreReasons", value.Name)
		}
	case *ast.CallExpr:
		if of, ok := value.Fun.(*ast.Ident); !ok || of.Name != "failureReasonOf" {
			t.Error("the answer of another call is stored")
		}
	default:
		t.Error("a text made on the spot is stored")
	}
}
