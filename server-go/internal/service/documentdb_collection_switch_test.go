package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1372: one collection is switched on or off at a time, and the first one
// is refused while the project's API still serves SQL.

func (f fakePermissionDocs) DeletePermission(_ context.Context, projectID, table, role, _ string) error {
	kept := []domain.TablePermissions{}
	for _, entry := range f[projectID] {
		if entry.Table != table || entry.Role != role {
			kept = append(kept, entry)
		}
	}
	f[projectID] = kept
	return nil
}

type policyEvents struct {
	ProjectEventPublisher
	kinds []string
}

func (p *policyEvents) PublishPolicyChange(_ context.Context, event domain.PolicyChangeEvent) {
	p.kinds = append(p.kinds, event.Kind)
}

// sqlTables makes the project's database answer the table listing.
func (h *mongoUsersHarness) sqlTables(answer string, err error) {
	h.kube.ExecAnswer = func(cmd []string) (string, error) {
		if strings.Contains(strings.Join(cmd, " "), "pg_class") {
			return answer, err
		}
		return "t\n", nil
	}
}

func (h *mongoUsersHarness) switchOn(name, body string) error {
	return h.svc.SetDocumentCollection(context.Background(), mongoProject, name, []byte(body))
}

func (h *mongoUsersHarness) switchOff(name string) error {
	return h.svc.RemoveDocumentCollection(context.Background(), mongoProject, name)
}

func (h *mongoUsersHarness) declaredNow(t *testing.T) string {
	t.Helper()
	got, err := h.svc.DeclaredDocumentCollections(mongoProject)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

const ownerFields = `{"fields":{"owner":"string"}}`

func TestSwitchingOneCollectionKeepsTheOthers(t *testing.T) {
	h := newMongoUsersHarness(t)
	for _, name := range []string{"orders", "items"} {
		if err := h.switchOn(name, ownerFields); err != nil {
			t.Fatalf("switch %s on: %v", name, err)
		}
	}
	got := h.declaredNow(t)
	if !strings.Contains(got, `"orders"`) || !strings.Contains(got, `"items"`) {
		t.Fatalf("declared %s", got)
	}
	if err := h.switchOff("orders"); err != nil {
		t.Fatal(err)
	}
	if got = h.declaredNow(t); strings.Contains(got, `"orders"`) || !strings.Contains(got, `"items"`) {
		t.Fatalf("after switching orders off: %s", got)
	}
	if err := h.switchOff("items"); err != nil {
		t.Fatal(err)
	}
	if got = h.declaredNow(t); got != "[]" {
		t.Fatalf("the last one off leaves %q, want []", got)
	}
}

func TestSwitchingACollectionOnAgainReplacesItAndKeepsItsRelations(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(`[{"name":"orders","fields":{"item":"objectId"},"relations":{"thing":{"to":"items","field":"item"}}},{"name":"items"}]`); err != nil {
		t.Fatal(err)
	}
	if err := h.switchOn("orders", `{"fields":{"item":"objectId","total":"int"}}`); err != nil {
		t.Fatal(err)
	}
	if got := h.declaredNow(t); !strings.Contains(got, `"total"`) || !strings.Contains(got, `"thing"`) || strings.Count(got, `"name":"orders"`) != 1 {
		t.Fatalf("declared %s", got)
	}
}

func TestSwitchingRefusesABadNameOrBodyAndFilesNothing(t *testing.T) {
	h := newMongoUsersHarness(t)
	for name, body := range map[string]string{
		"my-orders": `{}`, "1st": `{}`, "orders": `not json`, "items": `{"name":"other"}`,
		"notes": `{"fields":{"id":"string"}}`, "logs": `null`, "big": `{"fields":{` + manyFields(201) + `}}`,
	} {
		if err := h.switchOn(name, body); !errors.Is(err, ErrDocumentCollectionsInvalid) {
			t.Errorf("%s %.40s: %v", name, body, err)
		}
	}
	if got := h.declaredNow(t); got != "" {
		t.Fatalf("filed %s", got)
	}
}

func manyFields(n int) string {
	fields := make([]string, n)
	for i := range fields {
		fields[i] = `"f` + strings.Repeat("x", i%3) + string(rune('a'+i%26)) + string(rune('a'+i/26)) + `":"string"`
	}
	return strings.Join(fields, ",")
}

func TestTheFirstCollectionIsRefusedWhileSQLIsServed(t *testing.T) {
	for name, act := range map[string]func(*mongoUsersHarness) error{
		"one":        func(h *mongoUsersHarness) error { return h.switchOn("orders", ownerFields) },
		"whole list": func(h *mongoUsersHarness) error { return h.declare(ordersCollection) },
	} {
		h := newMongoUsersHarness(t)
		h.sqlTables("table:public.customers\n", nil)
		err := act(h)
		if !errors.Is(err, ErrSQLStillServed) || !strings.Contains(err.Error(), "public.customers") {
			t.Fatalf("%s: %v", name, err)
		}
		if got := h.declaredNow(t); got != "" {
			t.Fatalf("%s filed %s", name, got)
		}
	}
}

func TestSQLTablesMadeLaterDoNotStopASecondCollection(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.switchOn("orders", ownerFields); err != nil {
		t.Fatal(err)
	}
	h.sqlTables("table:public.customers\n", nil)
	if err := h.switchOn("items", ownerFields); err != nil {
		t.Fatalf("second collection: %v", err)
	}
}

func TestATrackedFunctionAlsoRefusesTheFirstCollection(t *testing.T) {
	h := newMongoUsersHarness(t)
	h.svc.SetDocumentPermissions(functionDocs{})
	if err := h.switchOn("orders", ownerFields); !errors.Is(err, ErrSQLStillServed) || !strings.Contains(err.Error(), "public.total") {
		t.Fatalf("err %v", err)
	}
}

type functionDocs struct{ fakePermissionDocs }

func (functionDocs) Document(context.Context, string) (*domain.PermissionDocument, error) {
	return &domain.PermissionDocument{Functions: []domain.TrackedFunction{{Function: "public.total"}}}, nil
}

func TestADatabaseThatDoesNotAnswerFilesNothing(t *testing.T) {
	h := newMongoUsersHarness(t)
	h.sqlTables("", errors.New("connection refused"))
	if err := h.switchOn("orders", ownerFields); err == nil {
		t.Fatal("switched on without knowing whether SQL tables are served")
	}
	if got := h.declaredNow(t); got != "" {
		t.Fatalf("filed %s", got)
	}
}

func TestAPausedProjectSwitchesNothing(t *testing.T) {
	h := newMongoUsersHarness(t)
	inst, _ := h.store.FindByProjectID(mongoProject)
	inst.Status = string(domain.StatusPaused)
	if err := h.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	if err := h.switchOn("orders", ownerFields); err == nil {
		t.Fatal("a paused project switched a collection on")
	}
	if err := h.switchOff("orders"); err == nil {
		t.Fatal("a paused project switched a collection off")
	}
}

func TestANewlySwitchedOnCollectionStartsWithNobodyAndOffTakesItsRules(t *testing.T) {
	h := newMongoUsersHarness(t)
	docs := fakePermissionDocs{mongoProject: {selectRule(ordersTable, selectAll), selectRule(itemsTable, selectAll)}}
	events := &policyEvents{}
	h.svc.SetProjectEventPublisher(events)
	h.svc.SetDocumentPermissions(docs)
	// A rule left by an earlier declaration must not make the collection public again.
	docs[mongoProject] = docs[mongoProject][:1]
	if err := h.switchOn("orders", ownerFields); err != nil {
		t.Fatal(err)
	}
	if len(docs[mongoProject]) != 0 {
		t.Fatalf("rules after switching on: %+v", docs[mongoProject])
	}
	docs[mongoProject] = []domain.TablePermissions{selectRule(ordersTable, selectAll)}
	if err := h.switchOn("orders", ownerFields); err != nil || len(docs[mongoProject]) != 1 {
		t.Fatalf("switching on again must keep the rule: %v %+v", err, docs[mongoProject])
	}
	events.kinds = nil
	if err := h.switchOff("orders"); err != nil {
		t.Fatal(err)
	}
	if len(docs[mongoProject]) != 0 || !strings.Contains(strings.Join(events.kinds, " "), domain.PermissionChangeKind) {
		t.Fatalf("after off: rules %+v events %v", docs[mongoProject], events.kinds)
	}
}

func TestASwitchRunAtTheSameTimeAsAnotherIsRefusedAndDropsNothing(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.switchOn("orders", ownerFields); err != nil {
		t.Fatal(err)
	}
	_, release, err := h.svc.holdProject(context.Background(), mongoProject, OperationMongoUsers, requireActive)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.switchOn("items", ownerFields); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("on: %v", err)
	}
	if err := h.switchOff("orders"); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("off: %v", err)
	}
	release()
	if got := h.declaredNow(t); !strings.Contains(got, `"orders"`) {
		t.Fatalf("declared %s", got)
	}
}

func TestSwitchingOffTwiceFinishesAHalfDoneOne(t *testing.T) {
	h := newMongoUsersHarness(t).withEngine()
	if err := h.switchOn("orders", ownerFields); err != nil {
		t.Fatal(err)
	}
	// The server died after filing the declaration and before the engine's record.
	path := documentRecordVaultPath(mongoProject)
	if err := h.vault.Put(path, map[string]string{domain.CredentialCollectionsKey: `[{"name":"orders"}]`}); err != nil {
		t.Fatal(err)
	}
	if err := h.vault.Put(documentCollectionsVaultPath(mongoProject), map[string]string{collectionsKey: "[]"}); err != nil {
		t.Fatal(err)
	}
	if err := h.switchOff("orders"); err != nil {
		t.Fatal(err)
	}
	if record, _ := h.vault.Get(path); record[domain.CredentialCollectionsKey] != "[]" {
		t.Fatalf("the engine's record still serves %s", record[domain.CredentialCollectionsKey])
	}
}

func TestTheLiveCheckNamesWhatStandsInTheWay(t *testing.T) {
	h := newMongoUsersHarness(t)
	h.svc.SetDocumentPermissions(fakePermissionDocs{mongoProject: {selectRule("public.customers", selectAll), selectRule(ordersTable, selectAll)}})
	h.sqlTables("table:public.customers\nrealtime:t\n", nil)
	check, err := h.svc.DocumentLiveCheck(context.Background(), mongoProject)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(check.SQLTables, ",") != "public.customers" || strings.Join(check.SQLRules, ",") != "public.customers" || check.Database != "appdb" {
		t.Fatalf("check %+v", check)
	}
}

func TestAHungDatabaseEndsTheSwitchAndFreesTheProject(t *testing.T) {
	h := newMongoUsersHarness(t)
	h.svc.k8sClient = blockingExec{h.kube}
	h.svc.documentRecordBudget = 50 * time.Millisecond
	err := returnsWithin(t, 5*time.Second, func() error { return h.switchOn("orders", ownerFields) })
	if err == nil || h.declaredNow(t) != "" {
		t.Fatalf("err %v declared %s", err, h.declaredNow(t))
	}
	_, release, err := h.svc.holdProject(context.Background(), mongoProject, OperationMongoUsers, requireActive)
	if err != nil {
		t.Fatalf("the lease was kept: %v", err)
	}
	release()
}

func TestAVaultThatCannotWriteKeepsWhatWasDeclared(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.switchOn("orders", ownerFields); err != nil {
		t.Fatal(err)
	}
	h.vault.putErr = errors.New("no space left on device")
	if err := h.switchOn("items", ownerFields); err == nil {
		t.Fatal("a declaration that could not be filed was reported done")
	}
	h.vault.putErr = nil
	if got := h.declaredNow(t); !strings.Contains(got, `"orders"`) || strings.Contains(got, `"items"`) {
		t.Fatalf("declared %s", got)
	}
}

// A restored or copied project gets the source's rules and none of its live
// collections. A left-over rule of another collection must not block the switch.
func TestACopyWithLeftOverRulesCanSwitchItsFirstCollectionOn(t *testing.T) {
	h := newMongoUsersHarness(t).withEngine()
	docs := fakePermissionDocs{mongoProject: {selectRule(ordersTable, selectAll), selectRule(itemsTable, selectAll)}}
	h.svc.SetDocumentPermissions(docs)
	if err := h.switchOn("orders", ownerFields); err != nil {
		t.Fatalf("first switch on a copy: %v", err)
	}
	if len(docs[mongoProject]) != 0 {
		t.Fatalf("left-over rules stay: %+v", docs[mongoProject])
	}
}
