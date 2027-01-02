package service

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Our database comes back from a backup, or a copy without the last saves took over. A delete that was taken back since and
// a create that was finished since stand in it as before: nothing may be removed until staff have looked.
func TestNoPassRemovesAnythingWhileTheDatabaseIsOlder(t *testing.T) {
	ctx := context.Background()
	for name, older := range map[string]func(context.Context) (bool, error){
		"older":     func(context.Context) (bool, error) { return true, nil },
		"not known": func(context.Context) (bool, error) { return false, errors.New("the cluster does not answer") },
		"all well":  func(context.Context) (bool, error) { return false, nil },
	} {
		t.Run(name, func(t *testing.T) {
			h := newGraceHarness(t)
			if _, err := h.svc.ScheduleDeletion(ctx, graceProject, DeprovisionOptions{}); err != nil {
				t.Fatal(err)
			}
			h.now = h.now.Add(DeletionGracePeriod + time.Minute)
			h.svc.SetRemovalGate(older)
			h.svc.RunDueDeletions(ctx)
			if gone := h.row(t) == nil; gone != (name == "all well") {
				t.Errorf("the project is gone: %v", gone)
			}
			if err := h.svc.RefuseRemoving(ctx); (err == nil) != (name == "all well") {
				t.Errorf("who removes outside the service was told %v", err)
			}
			f := newCreateFixture(t)
			row := f.startCut(t, postgresCreate())
			f.dieAt(t, row, domain.StageWaitingForReady, true, true)
			f.svc.SetRemovalGate(older)
			f.svc.RecoverInterruptedCreates(ctx)
			if torn := !f.mock.Namespaces[row.Namespace]; torn != (name == "all well") {
				t.Errorf("the created project was torn down: %v", torn)
			}
		})
	}
}

// Every pass of the service that settles or removes by our rows asks first: a new one is found by its name.
func TestEveryPassThatRemovesAsksTheGateFirst(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	found := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		for _, fn := range removingPasses(t, file) {
			found++
			if !asksFirst(fn) {
				t.Errorf("%s: %s removes without asking whether our database is older", file, fn.Name.Name)
			}
		}
	}
	if found < 12 {
		t.Errorf("only %d passes found", found)
	}
}

func removingPasses(t *testing.T, file string) (passes []*ast.FuncDecl) {
	t.Helper()
	pass := regexp.MustCompile(`^(RecoverInterrupted|RetryFailedRollbacks|RunDueDeletions|PurgeDue|SettleAbandoned)`)
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range parsed.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv != nil && pass.MatchString(fn.Name.Name) {
			passes = append(passes, fn)
		}
	}
	return passes
}

func asksFirst(fn *ast.FuncDecl) (asks bool) {
	first, ok := fn.Body.List[0].(*ast.IfStmt)
	if !ok {
		return false
	}
	look := func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		asks = asks || ok && sel.Sel.Name == "mayRemove"
		return true
	}
	ast.Inspect(first.Cond, look)
	if first.Init != nil {
		ast.Inspect(first.Init, look)
	}
	return asks
}
