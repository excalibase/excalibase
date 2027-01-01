package service

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strings"
	"testing"
)

// leaseGuard reads from the source who takes a project's lease to pause, resume or delete it, and every write of a
// project's row such a run can come to. It has no list of runs, of writes or of exceptions: what is new is in it.
type leaseGuard struct {
	calls   map[string][]string // what a function calls, or hands on by its name
	runs    map[string]bool     // who takes the lease, and whether it records it first (watchLease)
	unasked map[string][]string // the writes of the row that no whileHeld stands around
	asked   int
}

// leaseHelpers take the lease for their caller, who is the run.
var leaseHelpers = []string{"hold", "holdLifecycle", "holdLifecycleFor", "holdAfterShortWork", "holdBareDeletion"}

// rowReads begin the names of the store's calls that write nothing. Any other call is a write.
var rowReads = []string{"Find", "Count", "Check", "DatabaseKeyEverIssued", "OrgSlotHolders"}

func readLeaseGuard(t *testing.T, sources map[string]string) *leaseGuard {
	t.Helper()
	g := &leaseGuard{calls: map[string][]string{}, runs: map[string]bool{}, unasked: map[string][]string{}}
	for name, text := range sources {
		src, err := parser.ParseFile(token.NewFileSet(), name, text, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range src.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil && ofTheRuns(fn) {
				g.read(fn)
			}
		}
	}
	return g
}

// ofTheRuns leaves out the methods of other services, whose names are the same by chance. What a sweep hands to a run
// (admitted) is seen where the run calls it.
func ofTheRuns(fn *ast.FuncDecl) bool {
	if fn.Recv == nil {
		return true
	}
	on := fn.Recv.List[0].Type
	if star, ok := on.(*ast.StarExpr); ok {
		on = star.X
	}
	id, ok := on.(*ast.Ident)
	return ok && slices.Contains([]string{"PauseService", "ProvisioningService", "stuckRetry"}, id.Name)
}

func (g *leaseGuard) read(fn *ast.FuncDecl) {
	r := &leaseReader{g: g, fn: fn.Name.Name, stores: storesOf(fn)}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			g.calls[r.fn] = append(g.calls[r.fn], n.Name)
		case *ast.SelectorExpr: // what a sweep hands to a run writes too; the run calls it or hands it on
			if n.Sel.Name == "admitted" {
				g.write(r.fn, "admitted", n, r.covered)
			}
		case *ast.CallExpr:
			r.call(n)
		}
		return true
	})
}

// leaseReader reads one function, from its first line to its last.
type leaseReader struct {
	g       *leaseGuard
	fn      string
	stores  map[string]bool
	covered []ast.Node // what whileHeld was given to do
	watched bool       // watchLease stands above
}

func (r *leaseReader) call(call *ast.CallExpr) {
	switch on := call.Fun.(type) {
	case *ast.Ident:
		r.watched = r.watched || on.Name == "watchLease"
		if on.Name == "whileHeld" && lastName(call.Args[0]) == "ctx" { // the run's own, which knows its lease
			r.covered = append(r.covered, call.Args[1])
		}
	case *ast.SelectorExpr:
		if takesTheLease(on.Sel.Name, call.Args) && !slices.Contains(leaseHelpers, r.fn) {
			r.g.runs[r.fn] = r.watched
		}
		if r.stores[lastName(on.X)] && !isRead(on.Sel.Name) {
			r.g.write(r.fn, on.Sel.Name, call, r.covered)
		}
	}
}

// write notes a write of the row: asked for when it stands in one of the covered arguments of whileHeld.
func (g *leaseGuard) write(fn, what string, at ast.Node, covered []ast.Node) {
	if slices.ContainsFunc(covered, func(c ast.Node) bool { return c.Pos() <= at.Pos() && at.End() <= c.End() }) {
		g.asked++
		return
	}
	g.unasked[fn] = append(g.unasked[fn], what)
}

// storesOf are the names a function has for the projects' store: its own ones and what it asserts from them.
func storesOf(fn *ast.FuncDecl) map[string]bool {
	stores := map[string]bool{"store": true, "instances": true}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		set, ok := n.(*ast.AssignStmt)
		if !ok || len(set.Rhs) != 1 {
			return true
		}
		from := set.Rhs[0]
		if as, ok := from.(*ast.TypeAssertExpr); ok {
			from = as.X
		}
		if to, ok := set.Lhs[0].(*ast.Ident); ok && stores[lastName(from)] {
			stores[to.Name] = true
		}
		return true
	})
	return stores
}

func lastName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	}
	return ""
}

func isRead(call string) bool {
	return slices.ContainsFunc(rowReads, func(read string) bool { return strings.HasPrefix(call, read) })
}

func takesTheLease(call string, args []ast.Expr) bool {
	if slices.Contains(leaseHelpers, call) {
		return true
	}
	return call == "Claim" && slices.ContainsFunc(args, func(a ast.Expr) bool {
		return slices.Contains([]string{"OperationDeletion", "OperationPause", "OperationResume"}, lastName(a))
	})
}

// faults names each run that does not record its lease, and each write a run can come to that does not ask for it.
func (g *leaseGuard) faults() []string {
	var out, next []string
	for run, watched := range g.runs {
		next = append(next, run)
		if !watched {
			out = append(out, run+" takes the lease without watchLease before it")
		}
	}
	for seen := map[string]bool{}; len(next) > 0; {
		fn := next[0]
		next = next[1:]
		if seen[fn] {
			continue
		}
		seen[fn] = true
		next = append(next, g.calls[fn]...)
		for _, write := range g.unasked[fn] {
			out = append(out, fn+" writes the project's row ("+write+") outside whileHeld")
		}
	}
	slices.Sort(out)
	return out
}

func ownSources(t *testing.T) map[string]string {
	t.Helper()
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{}
	for _, f := range files {
		if strings.HasSuffix(f.Name(), "_test.go") || !strings.HasSuffix(f.Name(), ".go") {
			continue
		}
		text, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		sources[f.Name()] = string(text)
	}
	return sources
}

// Our database can end the lease of a living run, and another server or the project's owner goes on. So every write of
// the project's row a run can come to goes through whileHeld, which asks for the lease right before it.
func TestEveryWriteOfARunAsksForItsLease(t *testing.T) {
	g := readLeaseGuard(t, ownSources(t))
	for _, fault := range g.faults() {
		t.Error(fault)
	}
	if len(g.runs) == 0 || g.asked == 0 {
		t.Errorf("%d runs and %d writes found: they have other names now", len(g.runs), g.asked)
	}
	t.Logf("%d runs, %d writes ask", len(g.runs), g.asked)
}

// The guard itself: a run, a helper or a store call somebody adds next month is seen without a change here.
func TestTheLeaseGuardSeesWhatIsNew(t *testing.T) {
	const run = "package service\nfunc (s *ProvisioningService) newRun(ctx C) { ctx = watchLease(ctx); s.holdLifecycle(ctx, id); s.newStep(ctx) }\n"
	for name, c := range map[string]struct {
		source string
		faults int
	}{
		"asks":               {run + "func (s *ProvisioningService) newStep(ctx C) { whileHeld(ctx, func() error { return s.store.Update(i) }) }", 0},
		"does not ask":       {run + "func (s *ProvisioningService) newStep(ctx C) { s.store.Update(i) }", 1},
		"asks too early":     {run + "func (s *ProvisioningService) newStep(ctx C) { leaseLost(ctx); s.slow(); s.store.Update(i) }", 1},
		"asks nobody":        {run + "func (s *ProvisioningService) newStep(ctx C) { whileHeld(context.Background(), func() error { return s.store.Update(i) }) }", 1},
		"a sweep's count":    {run + "func (s *ProvisioningService) newStep(ctx C) { return s.retry.admitted() }", 1},
		"a new store call":   {run + "func (s *ProvisioningService) newStep(ctx C) { s.store.MarkForDeletion(i) }", 1},
		"an asserted store":  {run + "func (s *ProvisioningService) newStep(ctx C) { r, ok := s.store.(X); r.RecordHold(i) }", 1},
		"a plain function":   {run + "func newStep(store S) { store.Update(i) }", 1},
		"records no lease":   {"package service\nfunc (s *PauseService) newRun(ctx C) { s.claimer.Claim(ctx, id, OperationPause) }", 1},
		"only reads the row": {run + "func (s *ProvisioningService) newStep(ctx C) { s.store.FindByProjectID(i) }", 0},
	} {
		t.Run(name, func(t *testing.T) {
			if got := readLeaseGuard(t, map[string]string{"new.go": c.source}).faults(); len(got) != c.faults {
				t.Errorf("want %d faults, got %v", c.faults, got)
			}
		})
	}
}
