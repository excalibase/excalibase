package apphost

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"
)

// A stopper nobody decided about would be left stopped: its release would keep a customer closed and say nothing.
func TestEveryStopperHasAnAnswer(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "stopped_by.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	named := 0
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		if kind, ok := spec.Type.(*ast.Ident); !ok || kind.Name != "StoppedBy" {
			return true
		}
		for _, value := range spec.Values {
			name, err := strconv.Unquote(value.(*ast.BasicLit).Value)
			if _, known := releaseStarts[StoppedBy(name)]; err != nil || !known {
				t.Errorf("%q: does a release start the app? Say it in releaseStarts", name)
			}
			named++
		}
		return true
	})
	if named != len(releaseStarts)-1 {
		t.Errorf("%d names, %d answers", named, len(releaseStarts)-1)
	}
}

// A stop already begun keeps its name, the owner's always counts, a new one is a new name.
func TestStopName(t *testing.T) {
	for _, c := range []struct {
		status        string
		had, by, want StoppedBy
	}{
		{StatusRunning, StopByOwner, StopBySuspension, StopBySuspension},
		{StatusFailed, StopBySuspension, StopByCrashGuard, StopByCrashGuard},
		{StatusPausing, StopByOwner, StopBySuspension, StopByOwner},
		{StatusPausing, "", StopBySuspension, StopBySuspension},
		{StatusPausing, StopBySuspension, StopByOwner, StopByOwner},
		{StatusStopped, StopByOwner, StopBySuspension, StopByOwner},
		{StatusStopped, StopByCodeCheck, StopBySuspension, StopByCodeCheck},
		{StatusPausing, StopByOwner, "", StopByOwner},
	} {
		if got := stopName(c.status, StatusResuming, c.had, c.by); got != "" {
			t.Errorf("an app that starts still belongs to %q", got)
		}
		if got := stopName(c.status, StatusPausing, c.had, c.by); got != c.want {
			t.Errorf("%s, was %q, now %q: %q, want %q", c.status, c.had, c.by, got, c.want)
		}
	}
}

// What an undone deletion left to its owner is not started by a release, whatever its stop was named; an app that runs is.
func TestAReleaseLeavesWhatADeletionLeftToItsOwner(t *testing.T) {
	for _, c := range []struct {
		status string
		by     StoppedBy
		left   bool
		want   bool
	}{
		{StatusStopped, StopByDeletion, true, true},
		{StatusStopped, "", true, true},
		{StatusStopped, StopByDeletion, false, false},
		{StatusStopped, StopByOwner, false, true},
		{StatusFailed, StopByDeletion, true, false},
	} {
		app := App{Status: c.status, StoppedBy: c.by, LeftForOwner: c.left}
		if got := app.LeftAlone(); got != c.want {
			t.Errorf("%s by %q, left to its owner %v: left alone %v, want %v", c.status, c.by, c.left, got, c.want)
		}
	}
}
