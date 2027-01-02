package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1399: the fields of a live collection are changed where they are.

func (h *mongoUsersHarness) changeFields(name, body string) error {
	return h.svc.ChangeDocumentFields(context.Background(), mongoProject, name, []byte(body))
}

func (h *mongoUsersHarness) declaredFields(t *testing.T, name string) map[string]string {
	t.Helper()
	var declared []struct {
		Name   string            `json:"name"`
		Fields map[string]string `json:"fields"`
	}
	if err := json.Unmarshal([]byte(h.declaredNow(t)), &declared); err != nil {
		t.Fatal(err)
	}
	for _, c := range declared {
		if c.Name == name {
			return c.Fields
		}
	}
	return nil
}

func TestAFieldIsAddedToTheOnlyLiveCollectionAndNobodyIsClosed(t *testing.T) {
	h, docs, events := changeHarness(t)
	if err := h.declare(`[{"name":"orders","id":"string","fields":{"owner":"string"},"relations":{"by":{"to":"orders","field":"owner"}}}]`); err != nil {
		t.Fatal(err)
	}
	docs.raised, events.kinds = 0, nil
	docs.fakePermissionDocs[mongoProject] = []domain.TablePermissions{selectRule(ordersTable, selectAll)}
	h.sqlTables("table:public.customers\n", nil)
	if err := h.changeFields("orders", `{"add":{"total":"int"}}`); err != nil {
		t.Fatal(err)
	}
	got := h.declaredNow(t)
	for _, part := range []string{`"total":"int"`, `"owner":"string"`, `"id":"string"`, `"by"`} {
		if !strings.Contains(got, part) {
			t.Fatalf("%s is gone from %s", part, got)
		}
	}
	if h.record()[domain.CredentialCollectionsKey] != got {
		t.Fatalf("the engine's record serves %s", h.record()[domain.CredentialCollectionsKey])
	}
	if events.closes() || docs.raised != 0 || len(docs.fakePermissionDocs[mongoProject]) != 1 {
		t.Fatalf("events %v, raised %d, rules %v", events.kinds, docs.raised, docs.fakePermissionDocs[mongoProject])
	}
}

func TestAFieldTakenAwayOrRetypedClosesSubscriptions(t *testing.T) {
	for name, body := range map[string]string{
		"taken away": `{"remove":["email"]}`,
		"retyped":    `{"remove":["email"],"add":{"email":"int"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			h, docs, events := changeHarness(t)
			if err := h.changeFields("orders", body); err != nil {
				t.Fatal(err)
			}
			if !events.closes() || docs.raised != 2 || h.declaredFields(t, "orders")["email"] == "string" {
				t.Fatalf("events %v raised %d fields %v", events.kinds, docs.raised, h.declaredFields(t, "orders"))
			}
		})
	}
}

func TestTwoAdminsAddingFieldsBothStay(t *testing.T) {
	h, _, _ := changeHarness(t)
	for _, body := range []string{`{"add":{"a":"int"}}`, `{"add":{"b":"int"}}`} {
		if err := h.changeFields("orders", body); err != nil {
			t.Fatal(err)
		}
	}
	if got := h.declaredFields(t, "orders"); got["a"] != "int" || got["b"] != "int" || got["owner"] != "string" {
		t.Fatalf("fields %v", got)
	}
}

func TestAFieldChangeRunDuringAnotherOperationIsRefused(t *testing.T) {
	h, _, _ := changeHarness(t)
	before := h.declaredNow(t)
	_, release, err := h.svc.holdProject(context.Background(), mongoProject, OperationMongoUsers, requireActive)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := h.changeFields("orders", `{"add":{"a":"int"}}`); !errors.Is(err, ErrProjectOperationRunning) || h.declaredNow(t) != before {
		t.Fatalf("err %v declared %s", err, h.declaredNow(t))
	}
}

func TestAFieldAddedByAnotherAdminWithAnotherTypeIsNotOverwritten(t *testing.T) {
	h, docs, _ := changeHarness(t)
	err := h.changeFields("orders", `{"add":{"email":"int"}}`)
	if !errors.Is(err, ErrFieldDeclaredOtherwise) || h.declaredFields(t, "orders")["email"] != "string" || docs.raised != 0 {
		t.Fatalf("err %v fields %v", err, h.declaredFields(t, "orders"))
	}
}

func TestAFieldChangeThatAsksNothingNewClosesNobody(t *testing.T) {
	h, docs, events := changeHarness(t)
	for _, body := range []string{`{"add":{"email":"string"}}`, `{"remove":["ghost"]}`} {
		if err := h.changeFields("orders", body); err != nil {
			t.Fatal(err)
		}
	}
	if events.closes() || docs.raised != 0 {
		t.Fatalf("events %v raised %d", events.kinds, docs.raised)
	}
}

func TestAFieldChangeRefusesABadNameOrBodyAndFilesNothing(t *testing.T) {
	h, docs, _ := changeHarness(t)
	before := h.declaredNow(t)
	for _, body := range []string{``, `not json`, `null`, `{}`, `{"add":{},"remove":[]}`, `{"add":{"id":"string"}}`,
		`{"add":{"bad name":"string"}}`, `{"add":{"n":"money"}}`, `{"add":{` + manyFields(201) + `}}`,
		`{"add":{"a":"int"},"fields":{}}`, `{"remove":"email"}`} {
		if err := h.changeFields("orders", body); !errors.Is(err, ErrDocumentCollectionsInvalid) {
			t.Errorf("%.60s: %v", body, err)
		}
	}
	for name, want := range map[string]error{"ghost": ErrCollectionNotLive, "my-orders": ErrDocumentCollectionsInvalid} {
		if err := h.changeFields(name, `{"add":{"a":"int"}}`); !errors.Is(err, want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if h.declaredNow(t) != before || docs.raised != 0 {
		t.Fatalf("declared %s", h.declaredNow(t))
	}
}

func TestAFieldARuleNamesCannotBeTakenAway(t *testing.T) {
	h, docs, _ := changeHarness(t)
	docs.fakePermissionDocs[mongoProject] = []domain.TablePermissions{selectRule(ordersTable, selectByOwner)}
	before := h.declaredNow(t)
	if err := h.changeFields("orders", `{"remove":["owner"]}`); !errors.Is(err, ErrOrphanedPermissions) || h.declaredNow(t) != before {
		t.Fatalf("err %v declared %s", err, h.declaredNow(t))
	}
}

func TestAFieldChangeThatCannotBeFiledKeepsTheFields(t *testing.T) {
	h, _, _ := changeHarness(t)
	before := h.declaredNow(t)
	h.vault.failPuts(errors.New("no space left on device"))
	if err := h.changeFields("orders", `{"add":{"a":"int"}}`); err == nil {
		t.Fatal("a change that could not be filed was reported done")
	}
	h.vault.failPuts(nil)
	if h.declaredNow(t) != before {
		t.Fatalf("declared %s", h.declaredNow(t))
	}
}

func TestAFieldChangeThatStoppedHalfWayIsFinishedByTheNextTry(t *testing.T) {
	h, docs, events := changeHarness(t)
	// The server died after filing the fields and before the engine's record.
	next := `[{"name":"orders","fields":{"owner":"string"}},{"name":"items"}]`
	if err := h.vault.Put(documentCollectionsVaultPath(mongoProject), map[string]string{collectionsKey: next}); err != nil {
		t.Fatal(err)
	}
	if err := h.changeFields("orders", `{"remove":["email"]}`); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.record()[domain.CredentialCollectionsKey], "email") || !events.closes() || docs.raised != 2 {
		t.Fatalf("record %s events %v", h.record()[domain.CredentialCollectionsKey], events.kinds)
	}
}

func TestAPausedProjectChangesNoField(t *testing.T) {
	h, _, _ := changeHarness(t)
	inst, _ := h.store.FindByProjectID(mongoProject)
	inst.Status = string(domain.StatusPaused)
	if err := h.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	if err := h.changeFields("orders", `{"add":{"a":"int"}}`); !errors.Is(err, ErrProjectNotActive) {
		t.Fatalf("err %v", err)
	}
}
