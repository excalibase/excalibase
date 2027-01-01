package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

const ourModule = "github.com/excalibase/provisioning-poc/"

// goesWithout are the ways that change a project without its lease, each with its reason.
var goesWithout = func() map[string]string {
	out := map[string]string{}
	for reason, ways := range map[string][]string{
		// A delete refuses both states, and each write is pinned to the one it read.
		"builds a row that is still PROVISIONING or RESTORING": {
			"provisioning.go buildDatabase", "provisioning.go saveProvisionFailure", "provisioning_database.go provisionWithoutDatabase",
			"project_registration_row.go writeRegisteredRow", "project_registration_row.go persistProjectRow",
			"project_registration_row.go activateAddedDatabase", "restore_completion.go registerVerifiedProject",
			"restore_completion.go markRestoredRowFailed", "container_database_restore_add.go SettleRestoredDatabase",
		},
		"the promotion's run holds the replica's lease to its end (TestEveryPromotionWriteIsMadeUnderTheRunsLease)": {
			"replica_promote_async.go recordPromotionStart", "replica_promote_async.go recordPromotionFailure",
			"replica_promote_async.go recordPromotionDone",
		},
		"handed to the pause, which calls it under its own lease":                                     {"deletion_goes_on.go restoreServing"},
		"one transaction of its own, refused for a protected project":                                 {"deletion_goes_on.go recordDeletionRequest"},
		"staff's hand over of a stuck account: one transaction, refused while a project is scheduled": {"postgres_hand_over.go HandOverStuck"},
		"a function's deploy; the delete stops the runtime once more after its mark":                  {"deno_runtime.go restartAndReconcile"},
	} {
		for _, way := range ways {
			out[way] = reason
		}
	}
	return out
}()

// gate knows, for the whole server, who uses whom and who takes a project's lease. It has no list of actions.
type gate struct {
	users map[*types.Func]map[*types.Func]bool
	takes map[*types.Func]bool
	acts  map[*types.Func]bool
	impls map[*types.Func][]*types.Func // an interface's method -> our methods behind it
	where map[*types.Func]token.Position
}

func loadGate(t *testing.T, overlay map[string][]byte) *gate {
	t.Helper()
	pkgs, err := packages.Load(&packages.Config{Dir: "../..", Overlay: overlay, Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax |
		packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports | packages.NeedModule | packages.NeedDeps}, "./internal/...", "./cmd/server")
	if err != nil {
		t.Fatal(err)
	}
	g := &gate{users: map[*types.Func]map[*types.Func]bool{}, takes: map[*types.Func]bool{}, acts: map[*types.Func]bool{},
		impls: map[*types.Func][]*types.Func{}, where: map[*types.Func]token.Position{}}
	methods := ourMethods(pkgs)
	row := map[*types.Func]bool{}
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			for _, d := range f.Decls {
				if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
					g.read(p, fn, methods, row)
				}
			}
		}
	}
	g.findActs(row)
	g.findHolders()
	return g
}

// ourMethods are the methods of every type of ours: what may stand behind an interface's method.
func ourMethods(pkgs []*packages.Package) []*types.Func {
	var methods []*types.Func
	for _, p := range pkgs {
		for _, name := range p.Types.Scope().Names() {
			n, ok := p.Types.Scope().Lookup(name).(*types.TypeName)
			if !ok {
				continue
			}
			if named, ok := n.Type().(*types.Named); ok && !types.IsInterface(named) {
				for i := range named.NumMethods() {
					methods = append(methods, named.Method(i))
				}
			}
		}
	}
	return methods
}

// read takes from one function who it uses, and marks in row one whose text writes a project's state.
func (g *gate) read(p *packages.Package, fn *ast.FuncDecl, methods []*types.Func, row map[*types.Func]bool) {
	me := p.TypesInfo.Defs[fn.Name].(*types.Func)
	g.where[me] = p.Fset.Position(fn.Pos())
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BasicLit:
			if text, err := strconv.Unquote(n.Value); err == nil && writesRow(text) {
				row[me] = true
			}
		case *ast.Ident:
			switch used := p.TypesInfo.Uses[n].(type) {
			case *types.Const:
				if writesRow(used.Val().ExactString()) {
					row[me] = true
				}
			case *types.Func:
				g.use(me, used.Origin(), methods)
			}
		}
		return true
	})
}

// spreadInStore marks the store's methods that write through a helper of their package.
func (g *gate) spreadInStore(row map[*types.Func]bool) {
	for changed := true; changed; {
		changed = false
		for f := range row {
			for user := range g.users[f] {
				if !row[user] && user.Pkg().Path() == ourModule+"internal/storage/postgres" {
					row[user], changed = true, true
				}
			}
		}
	}
}

// findActs marks what changes a project: a store's method that writes the row itself or through a helper of its
// package, and what opens its sites, functions or database ports (not every method called Publish).
func (g *gate) findActs(row map[*types.Func]bool) {
	g.spreadInStore(row)
	for f := range row {
		if f.Pkg().Path() != ourModule+"internal/storage/postgres" || f.Exported() && f.Type().(*types.Signature).Recv() != nil {
			g.acts[f] = true
		}
	}
	for f := range g.where {
		sig := f.Type().(*types.Signature)
		opensPort := f.Name() == "Publish" && sig.Params().Len() == 2 && strings.HasSuffix(sig.Params().At(1).Type().String(), "domain.DatabaseInstance")
		if sig.Recv() != nil && (opensPort || slices.Contains([]string{"RouteProjectSites", "RestartFunctionRuntime"}, f.Name())) {
			g.acts[f] = true
		}
	}
}

// findHolders: a helper that answers a release makes its caller the holder.
func (g *gate) findHolders() {
	for changed := true; changed; {
		changed = false
		for f := range g.takes {
			if !answersRelease(f) {
				continue
			}
			for user := range g.users[f] {
				if !g.takes[user] {
					g.takes[user], changed = true, true
				}
			}
		}
	}
}

func (g *gate) use(me, used *types.Func, methods []*types.Func) {
	if used.Pkg() == nil || !strings.HasPrefix(used.Pkg().Path()+"/", ourModule) {
		return
	}
	recv := used.Type().(*types.Signature).Recv()
	if recv != nil && used.Name() == "Claim" && strings.Contains(recv.Type().String(), "OperationClaimer") {
		g.takes[me] = true
	}
	targets := []*types.Func{used}
	if recv != nil && types.IsInterface(recv.Type()) {
		targets = append(targets, g.behind(used, recv.Type(), methods)...)
	}
	for _, to := range targets {
		if g.users[to] == nil {
			g.users[to] = map[*types.Func]bool{}
		}
		g.users[to][me] = true
	}
}

// behind are our methods that stand behind an interface's method.
func (g *gate) behind(used *types.Func, face types.Type, methods []*types.Func) []*types.Func {
	if found, known := g.impls[used]; known {
		return found
	}
	var found []*types.Func
	for _, m := range methods {
		if m.Name() == used.Name() && types.Implements(types.NewPointer(recvNamed(m)), face.Underlying().(*types.Interface)) {
			found = append(found, m)
		}
	}
	g.impls[used] = found
	return found
}

func recvNamed(m *types.Func) types.Type {
	r := m.Type().(*types.Signature).Recv().Type()
	if p, ok := r.(*types.Pointer); ok {
		return p.Elem()
	}
	return r
}

func answersRelease(f *types.Func) bool {
	res := f.Type().(*types.Signature).Results()
	for i := range res.Len() {
		if s, ok := res.At(i).Type().Underlying().(*types.Signature); ok && s.Params().Len() == 0 && s.Results().Len() == 0 {
			return true
		}
	}
	return false
}

// writesRow: a statement that removes the project's row, or sets its state or its protection. Counters and sizes do not count.
func writesRow(text string) bool {
	text = strings.ToLower(text)
	if strings.Contains(text, "delete from database_instances") {
		return true
	}
	_, set, ok := strings.Cut(text, "update database_instances")
	set, _, _ = strings.Cut(set, "where ")
	return ok && (statusSet.MatchString(set) || strings.Contains(set, "deletion_protection ="))
}

var statusSet = regexp.MustCompile(`(^|[\s,])status = `)

func short(f *types.Func) string { return strings.ReplaceAll(f.FullName(), ourModule+"internal/", "") }

// round are the functions that reach an act with no lease on the way: who does it -> where the way begins.
func (g *gate) round() map[string][]string {
	out := map[string][]string{}
	for act := range g.acts {
		for user := range g.users[act] {
			if g.takes[user] || g.acts[user] || (user.Pkg() == act.Pkg() && strings.HasSuffix(act.Pkg().Path(), "storage/postgres")) || strings.Contains(user.Pkg().Path(), "testutil") || strings.Contains(user.Pkg().Path(), "storetest") {
				continue
			}
			begins := g.begins(user, map[*types.Func]bool{})
			if len(begins) > 0 {
				key := filepath.Base(g.where[user].Filename) + " " + user.Name()
				slices.Sort(begins)
				out[key] = slices.Compact(append(out[key], begins...))
			}
		}
	}
	return out
}

func (g *gate) begins(f *types.Func, seen map[*types.Func]bool) []string {
	if g.takes[f] || seen[f] {
		return nil
	}
	seen[f] = true
	if len(g.users[f]) == 0 || strings.Contains(f.Pkg().Path(), "internal/handler") || strings.HasSuffix(f.Pkg().Path(), "cmd/server") {
		return []string{short(f)}
	}
	var out []string
	for user := range g.users[f] {
		out = append(out, g.begins(user, seen)...)
	}
	return out
}

func TestEveryWayToAProjectsRowTakesItsLease(t *testing.T) {
	g := loadGate(t, nil)
	seen := map[string]bool{}
	for found, begins := range g.round() {
		seen[found] = true
		if goesWithout[found] == "" {
			t.Errorf("%s changes a project's state or protection, or opens it, without its lease (from %s): take the lease, or say why not in goesWithout",
				found, strings.Join(begins[:min(3, len(begins))], ", "))
		}
	}
	for name := range goesWithout {
		if !seen[name] {
			t.Errorf("%s no longer goes without the lease: take it off goesWithout", name)
		}
	}
	t.Logf("%d acts, %d takers, %d go without", len(g.acts), len(g.takes), len(seen))
}

// A new action somebody adds next month: the guard names it, by itself.
func TestTheGateSeesAPlantedAction(t *testing.T) {
	file, _ := filepath.Abs("../../internal/handler/planted.go")
	g := loadGate(t, map[string][]byte{file: []byte(`package handler

import "github.com/excalibase/provisioning-poc/internal/storage"

type planted struct{ rows storage.InstanceStore }

func (p planted) Rename(id string) error {
	inst, err := p.rows.FindByProjectID(id)
	if err != nil {
		return err
	}
	inst.ProjectName = "x"
	return p.rows.UpdateIfStatus(inst, inst.Status)
}
`)})
	for k := range g.round() {
		if k == "planted.go Rename" {
			return
		}
	}
	t.Fatal("the planted action was not seen")
}
