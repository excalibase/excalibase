package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/docperm"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// EXC-930: a permission is judged against the project's declared collections
// when it is saved, and a declaration is judged against the permissions that
// exist, so a document the engine would refuse at build time is never stored.

const (
	ownedOrders    = `[{"name":"orders","fields":{"owner":"string","total":"double"}},{"name":"items","fields":{"title":"string"}}]`
	selectAll      = `{"filter":{},"columns":"*"}`
	selectByOwner  = `{"filter":{"owner":{"_eq":"X-Excalibase-User-Id"}},"columns":"*"}`
	ordersTable    = "appdb.orders"
	itemsTable     = "appdb.items"
	permissionRole = "user"
)

// fakePermissionDocs serves each project's stored permissions.
type fakePermissionDocs map[string][]domain.TablePermissions

func (f fakePermissionDocs) Document(_ context.Context, projectID string) (*domain.PermissionDocument, error) {
	return &domain.PermissionDocument{ProjectID: projectID, Tables: f[projectID]}, nil
}

func (h *mongoUsersHarness) withPermissions(docs fakePermissionDocs) *mongoUsersHarness {
	h.withEngine()
	h.svc.SetDocumentPermissions(docs)
	return h
}

func selectRule(table, definition string) domain.TablePermissions {
	return domain.TablePermissions{Table: table, Role: permissionRole, Select: json.RawMessage(definition)}
}

// saves counts how many times a permission was actually stored.
type saves struct{ n int }

func (c *saves) save() error { c.n++; return nil }

func (h *mongoUsersHarness) check(table, operation, definition string) (bool, error) {
	return h.svc.SaveDocumentPermission(context.Background(), domain.TablePermission{ProjectID: mongoProject, Table: table, Role: permissionRole, Operation: operation, Definition: json.RawMessage(definition)}, (&saves{}).save, (&saves{}).save)
}

func TestAPermissionNamingADeclaredCollectionPasses(t *testing.T) {
	h := newMongoUsersHarness(t).withPermissions(nil)
	if err := h.declare(ownedOrders); err != nil {
		t.Fatal(err)
	}
	applies, err := h.check(ordersTable, "select", selectByOwner)
	if !applies || err != nil {
		t.Fatalf("applies %v err %v", applies, err)
	}
}

func TestAPermissionNamingAnUndeclaredCollectionOrColumnIsRefusedByName(t *testing.T) {
	h := newMongoUsersHarness(t).withPermissions(nil)
	if err := h.declare(ownedOrders); err != nil {
		t.Fatal(err)
	}
	cases := map[string][2]string{
		"collection": {"appdb.ghost", selectAll},
		"column":     {ordersTable, `{"filter":{"nope":{"_eq":"a"}},"columns":"*"}`},
	}
	for name, tc := range cases {
		applies, err := h.check(tc[0], "select", tc[1])
		var refused *docperm.RuleError
		if !applies || !errors.As(err, &refused) {
			t.Fatalf("%s: applies %v err %v", name, applies, err)
		}
	}
	_, err := h.check("appdb.ghost", "select", selectAll)
	if !strings.Contains(err.Error(), "ghost") || !strings.Contains(err.Error(), "orders") {
		t.Errorf("the refusal names the collection and what is declared: %v", err)
	}
}

func (h *mongoUsersHarness) expectNotApplied(t *testing.T, project, table string) {
	t.Helper()
	applies, err := h.svc.SaveDocumentPermission(context.Background(), domain.TablePermission{ProjectID: project, Table: table, Role: permissionRole, Operation: "select", Definition: json.RawMessage(selectAll)}, (&saves{}).save, (&saves{}).save)
	if applies || err != nil {
		t.Errorf("%s %s: applies %v err %v", project, table, applies, err)
	}
}

func TestADocumentCheckDoesNotApplyWithTheFeatureOff(t *testing.T) {
	h := newMongoUsersHarness(t)
	h.svc.SetDocumentPermissions(fakePermissionDocs{})
	if err := h.declare(ownedOrders); err != nil {
		t.Fatal(err)
	}
	h.expectNotApplied(t, mongoProject, "appdb.ghost")
}

func TestADocumentCheckDoesNotApplyBeforeAnyCollectionIsDeclared(t *testing.T) {
	h := newMongoUsersHarness(t).withPermissions(nil)
	h.expectNotApplied(t, mongoProject, "public.orders")
	if err := h.declare(`[]`); err != nil {
		t.Fatal(err)
	}
	h.expectNotApplied(t, mongoProject, "public.orders")
}

func TestADocumentCheckDoesNotApplyToAProjectWithoutDocumentDB(t *testing.T) {
	h := newMongoUsersHarness(t).withPermissions(nil)
	plain := documentDBProject()
	plain.ProjectID, plain.Namespace, plain.Status, plain.DocumentDB = "proj-plain", "org-doc-proj-plain", "ACTIVE", false
	if err := h.store.Create(plain); err != nil {
		t.Fatal(err)
	}
	h.vault.data[documentCollectionsVaultPath("proj-plain")] = map[string]string{collectionsKey: `[{"name":"orders"}]`}
	h.expectNotApplied(t, "proj-plain", "appdb.ghost")
	h.expectNotApplied(t, "proj-unknown", "appdb.ghost")
}

func TestAnotherProjectsCollectionsNeverCount(t *testing.T) {
	h := newMongoUsersHarness(t).withPermissions(nil)
	if err := h.declare(`[{"name":"orders"}]`); err != nil {
		t.Fatal(err)
	}
	other := documentDBProject()
	other.ProjectID, other.Namespace, other.Status = "proj-other", "org-doc-proj-other", "ACTIVE"
	if err := h.store.Create(other); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.DeclareDocumentCollections(context.Background(), "proj-other", `[{"name":"ghost"}]`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.check("appdb.ghost", "select", selectAll); err == nil {
		t.Fatal("a collection declared by another project satisfied this one")
	}
}

func TestADeclarationThatOrphansARuleIsRefusedAndFilesNothing(t *testing.T) {
	docs := fakePermissionDocs{mongoProject: {selectRule(ordersTable, selectByOwner), selectRule(itemsTable, selectAll)}}
	h := newMongoUsersHarness(t).withPermissions(docs)
	if err := h.declare(ownedOrders); err != nil {
		t.Fatal(err)
	}
	err := h.declare(`[{"name":"orders","fields":{"owner":"string"}}]`)
	var orphaned *OrphanedPermissionsError
	if !errors.As(err, &orphaned) || len(orphaned.Rules) != 1 {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "items") || !strings.Contains(err.Error(), "select") {
		t.Errorf("the refusal names the rule: %v", err)
	}
	if got, _ := h.svc.DeclaredDocumentCollections(mongoProject); got != ownedOrders {
		t.Errorf("a refused declaration was filed: %s", got)
	}
}

func TestADeclarationThatBreaksARulesColumnIsRefused(t *testing.T) {
	docs := fakePermissionDocs{mongoProject: {selectRule(ordersTable, `{"filter":{"owner":{"_eq":"alice"}},"columns":"*"}`)}}
	h := newMongoUsersHarness(t).withPermissions(docs)
	err := h.declare(`[{"name":"orders","fields":{"owner":"long"}}]`)
	if !errors.Is(err, ErrOrphanedPermissions) || !strings.Contains(err.Error(), "owner") {
		t.Fatalf("a rule that compares owner with text, over a long field: %v", err)
	}
}

func TestADeclarationThatKeepsEveryRuleValidIsFiled(t *testing.T) {
	docs := fakePermissionDocs{mongoProject: {selectRule(ordersTable, selectByOwner)}}
	h := newMongoUsersHarness(t).withPermissions(docs)
	if err := h.declare(ownedOrders); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.svc.DeclaredDocumentCollections(mongoProject); got != ownedOrders {
		t.Errorf("got %s", got)
	}
}

func TestADeclarationIsJudgedAgainstItsOwnProjectsRulesOnly(t *testing.T) {
	docs := fakePermissionDocs{"proj-other": {selectRule(itemsTable, selectAll)}}
	h := newMongoUsersHarness(t).withPermissions(docs)
	if err := h.declare(`[{"name":"orders"}]`); err != nil {
		t.Fatalf("another project's rule orphaned this declaration: %v", err)
	}
}

func TestAnEmptyDeclarationLeavesTheRulesAlone(t *testing.T) {
	docs := fakePermissionDocs{mongoProject: {selectRule("public.orders", selectAll)}}
	h := newMongoUsersHarness(t).withPermissions(docs)
	if err := h.declare(`[]`); err != nil {
		t.Fatalf("an empty declaration serves no document engine: %v", err)
	}
}

func TestADeclarationNeedsToReadThePermissionsItIsJudgedAgainst(t *testing.T) {
	h := newMongoUsersHarness(t)
	h.svc.SetFeatures(features.NewStatic(features.DocumentDBEngine))
	if err := h.declare(ownedOrders); !errors.Is(err, ErrDocumentPermissionsUnavailable) {
		t.Fatalf("no permission source must refuse, not skip the check: %v", err)
	}
}

func TestARefusedPermissionIsNeverSavedAndAnAcceptedOneIsSavedOnce(t *testing.T) {
	h := newMongoUsersHarness(t).withPermissions(nil)
	if err := h.declare(ownedOrders); err != nil {
		t.Fatal(err)
	}
	stored := &saves{}
	save := func(table string) error {
		_, err := h.svc.SaveDocumentPermission(context.Background(), domain.TablePermission{ProjectID: mongoProject, Table: table, Role: permissionRole, Operation: "select", Definition: json.RawMessage(selectAll)}, stored.save, stored.save)
		return err
	}
	if err := save("appdb.ghost"); err == nil || stored.n != 0 {
		t.Fatalf("refused: err %v saved %d", err, stored.n)
	}
	if err := save(ordersTable); err != nil || stored.n != 1 {
		t.Fatalf("accepted: err %v saved %d", err, stored.n)
	}
}

func TestAFailedSaveIsReportedAsItself(t *testing.T) {
	h := newMongoUsersHarness(t).withPermissions(nil)
	if err := h.declare(ownedOrders); err != nil {
		t.Fatal(err)
	}
	broken := errors.New("store down")
	applies, err := h.svc.SaveDocumentPermission(context.Background(), domain.TablePermission{ProjectID: mongoProject, Table: ordersTable, Role: permissionRole, Operation: "select", Definition: json.RawMessage(selectAll)}, func() error { return broken }, nil)
	if !applies || !errors.Is(err, broken) {
		t.Fatalf("applies %v err %v", applies, err)
	}
}

// The permission is checked and stored under the project lease, so a declaration
// cannot slip in between and leave a stored rule the engine refuses.
func TestAPermissionIsStoredWhileTheProjectLeaseIsHeld(t *testing.T) {
	h := newMongoUsersHarness(t).withPermissions(nil)
	if err := h.declare(ownedOrders); err != nil {
		t.Fatal(err)
	}
	var meanwhile error
	_, err := h.svc.SaveDocumentPermission(context.Background(), domain.TablePermission{ProjectID: mongoProject, Table: ordersTable, Role: permissionRole, Operation: "select", Definition: json.RawMessage(selectAll)}, func() error {
		meanwhile = h.declare(`[{"name":"orders"}]`)
		return nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(meanwhile, ErrProjectOperationRunning) {
		t.Fatalf("a declaration made while the permission was being stored: %v", meanwhile)
	}
}

func TestACheckThatCannotReadTheDeclarationFailsClosed(t *testing.T) {
	h := newMongoUsersHarness(t).withPermissions(nil)
	h.svc.SetVault(nil)
	stored := &saves{}
	applies, err := h.svc.SaveDocumentPermission(context.Background(), domain.TablePermission{ProjectID: mongoProject, Table: ordersTable, Role: permissionRole, Operation: "select", Definition: json.RawMessage(selectAll)}, stored.save, stored.save)
	if !errors.Is(err, ErrMongoUsersUnavailable) || stored.n != 0 {
		t.Fatalf("applies %v err %v saved %d: with no vault the declaration cannot be read, so nothing is stored", applies, err, stored.n)
	}
}

// Before any collection is declared the database check runs, and a first
// declaration must not land between that check and the save either.
func TestTheDatabaseFallbackRunsUnderTheLeaseToo(t *testing.T) {
	h := newMongoUsersHarness(t).withPermissions(nil)
	var meanwhile error
	ran := 0
	applies, err := h.svc.SaveDocumentPermission(context.Background(), domain.TablePermission{ProjectID: mongoProject, Table: "public.orders", Role: permissionRole, Operation: "select", Definition: json.RawMessage(selectAll)}, func() error { t.Error("the document save ran"); return nil }, func() error {
		ran++
		meanwhile = h.declare(ownedOrders)
		return nil
	})
	if applies || err != nil || ran != 1 {
		t.Fatalf("applies %v err %v ran %d", applies, err, ran)
	}
	if !errors.Is(meanwhile, ErrProjectOperationRunning) {
		t.Fatalf("a first declaration landed while the permission was being stored: %v", meanwhile)
	}
}

func TestTheFallbackIsNotRunForAProjectWithoutDocumentDB(t *testing.T) {
	h := newMongoUsersHarness(t).withPermissions(nil)
	applies, err := h.svc.SaveDocumentPermission(context.Background(), domain.TablePermission{ProjectID: "proj-unknown", Table: "public.orders", Role: permissionRole, Operation: "select", Definition: json.RawMessage(selectAll)}, nil, func() error { t.Error("ran"); return nil })
	if applies || err != nil {
		t.Fatalf("applies %v err %v", applies, err)
	}
}
