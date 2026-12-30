package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1372: what takes something away closes open subscriptions, and who reads
// a collection is set by the server in one step.

func (f fakePermissionDocs) BumpPermissionVersion(context.Context, string) error { return nil }

func (f fakePermissionDocs) ReplaceReadRules(_ context.Context, projectID, table string, rules []domain.TablePermission) error {
	kept := []domain.TablePermissions{}
	for _, entry := range f[projectID] {
		if entry.Table == table {
			entry.Select = nil
		}
		if len(entry.Select)+len(entry.Insert)+len(entry.Update)+len(entry.Delete) > 0 {
			kept = append(kept, entry)
		}
	}
	for _, rule := range rules {
		kept = append(kept, domain.TablePermissions{Table: rule.Table, Role: rule.Role, Select: rule.Definition})
	}
	f[projectID] = kept
	return nil
}

// versionedDocs counts version raises and can fail them or the replacement.
type versionedDocs struct {
	fakePermissionDocs
	raised     int
	failRaise  int // the raise with this number fails
	replaceErr error
}

func (v *versionedDocs) BumpPermissionVersion(ctx context.Context, _ string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	v.raised++
	if v.raised == v.failRaise {
		return errors.New("store down")
	}
	return nil
}

func (v *versionedDocs) ReplaceReadRules(ctx context.Context, projectID, table string, rules []domain.TablePermission) error {
	if v.replaceErr != nil {
		return v.replaceErr
	}
	return v.fakePermissionDocs.ReplaceReadRules(ctx, projectID, table, rules)
}

const twoCollections = `[{"name":"orders","fields":{"owner":"string","email":"string"}},{"name":"items"}]`

func changeHarness(t *testing.T) (*mongoUsersHarness, *versionedDocs, *policyEvents) {
	t.Helper()
	h := newMongoUsersHarness(t).withEngine()
	docs := &versionedDocs{fakePermissionDocs: fakePermissionDocs{}}
	h.svc.SetDocumentPermissions(docs)
	if err := h.declare(twoCollections); err != nil {
		t.Fatal(err)
	}
	events := &policyEvents{}
	h.svc.SetProjectEventPublisher(events)
	return h, docs, events
}

func (p *policyEvents) closes() bool { return slices.Contains(p.kinds, domain.PermissionChangeKind) }

func TestWhatIsTakenAwayClosesOpenSubscriptions(t *testing.T) {
	cases := map[string]func(*mongoUsersHarness) error{
		"field taken out": func(h *mongoUsersHarness) error {
			return h.declare(`[{"name":"orders","fields":{"owner":"string"}},{"name":"items"}]`)
		},
		"field retyped": func(h *mongoUsersHarness) error {
			return h.declare(`[{"name":"orders","fields":{"owner":"string","email":"int"}},{"name":"items"}]`)
		},
		"collection taken out": func(h *mongoUsersHarness) error {
			return h.declare(`[{"name":"orders","fields":{"owner":"string","email":"string"}}]`)
		},
		"emptied":            func(h *mongoUsersHarness) error { return h.declare(`[]`) },
		"off without a rule": func(h *mongoUsersHarness) error { return h.switchOff("items") },
	}
	for name, act := range cases {
		t.Run(name, func(t *testing.T) {
			h, docs, events := changeHarness(t)
			if err := act(h); err != nil {
				t.Fatal(err)
			}
			if !events.closes() || docs.raised != 2 {
				t.Fatalf("events %v, version raised %d times", events.kinds, docs.raised)
			}
		})
	}
}

func TestAnAdditionClosesNobody(t *testing.T) {
	h, docs, events := changeHarness(t)
	err := h.declare(`[{"name":"orders","fields":{"owner":"string","email":"string","n":"int"}},{"name":"items"},{"name":"notes"}]`)
	if err == nil {
		err = h.switchOn("logs", ownerFields)
	}
	if err != nil || events.closes() || docs.raised != 0 {
		t.Fatalf("err %v events %v raised %d", err, events.kinds, docs.raised)
	}
}

func TestAVersionThatCannotBeRaisedFilesNothing(t *testing.T) {
	h, docs, _ := changeHarness(t)
	docs.failRaise = 1
	if err := h.switchOff("items"); err == nil || !strings.Contains(h.declaredNow(t), `"items"`) {
		t.Fatalf("err %v declared %s", err, h.declaredNow(t))
	}
}

func TestASecondRaiseThatFailsStillTellsTheEngineAndASecondTryFinishes(t *testing.T) {
	h, docs, events := changeHarness(t)
	docs.failRaise = 2
	if err := h.switchOff("items"); err == nil || !events.closes() {
		t.Fatalf("err %v events %v", err, events.kinds)
	}
	events.kinds = nil
	if err := h.switchOff("items"); err != nil || !events.closes() {
		t.Fatalf("again: %v events %v", err, events.kinds)
	}
}

func TestSwitchingOnACollectionThatIsOnChangesNothing(t *testing.T) {
	h, docs, _ := changeHarness(t)
	docs.fakePermissionDocs[mongoProject] = []domain.TablePermissions{selectRule(ordersTable, selectAll)}
	before := h.declaredNow(t)
	err := h.switchOn("orders", `{"fields":{"secret":"string"}}`)
	if !errors.Is(err, ErrCollectionAlreadyLive) || h.declaredNow(t) != before || len(docs.fakePermissionDocs[mongoProject]) != 1 {
		t.Fatalf("err %v declared %s", err, h.declaredNow(t))
	}
}

func readersOfOrders(docs *versionedDocs) string {
	var roles []string
	for _, entry := range docs.fakePermissionDocs[mongoProject] {
		if entry.Table == ordersTable && entry.Select != nil {
			roles = append(roles, entry.Role)
		}
	}
	slices.Sort(roles)
	return strings.Join(roles, ",")
}

func (h *mongoUsersHarness) readers(name, readers string) error {
	return h.svc.SetDocumentReaders(context.Background(), mongoProject, name, readers)
}

func TestWhoReadsIsReplacedFromWhatIsThereNow(t *testing.T) {
	h, docs, events := changeHarness(t)
	docs.fakePermissionDocs[mongoProject] = []domain.TablePermissions{
		{Table: ordersTable, Role: "editor", Select: []byte(selectByOwner), Insert: []byte(`{}`)},
		selectRule(itemsTable, selectAll)}
	for _, step := range [][2]string{{"public", "anon,user"}, {"users", "user"}, {"public", "anon,user"}, {"nobody", ""}} {
		if err := h.readers("orders", step[0]); err != nil || readersOfOrders(docs) != step[1] {
			t.Fatalf("%s: %v, read by %q", step[0], err, readersOfOrders(docs))
		}
	}
	if !events.closes() || len(docs.fakePermissionDocs[mongoProject]) != 2 {
		t.Fatalf("other rules changed: %+v events %v", docs.fakePermissionDocs[mongoProject], events.kinds)
	}
}

func TestSettingReadersRefusals(t *testing.T) {
	h, docs, events := changeHarness(t)
	for _, c := range []struct {
		name, readers string
		want          error
	}{{"orders", "everyone", ErrDocumentCollectionsInvalid}, {"orders", "", ErrDocumentCollectionsInvalid},
		{"ghost", "public", ErrCollectionNotLive}} {
		if err := h.readers(c.name, c.readers); !errors.Is(err, c.want) {
			t.Errorf("%s %q: %v", c.name, c.readers, err)
		}
	}
	docs.replaceErr = errors.New("no space left on device")
	if err := h.readers("orders", "public"); err == nil || readersOfOrders(docs) != "" || events.closes() {
		t.Fatalf("a failed save: %v, read by %q, events %v", err, readersOfOrders(docs), events.kinds)
	}
	_, release, err := h.svc.holdProject(context.Background(), mongoProject, OperationMongoUsers, requireActive)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := h.readers("orders", "public"); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("while another operation runs: %v", err)
	}
}

func TestARuleOfADroppedTableDoesNotBlockTheFirstSwitch(t *testing.T) {
	h := newMongoUsersHarness(t)
	docs := fakePermissionDocs{mongoProject: {selectRule("public.customers", selectAll)}}
	h.svc.SetDocumentPermissions(docs)
	h.sqlTables("", nil)
	check, err := h.svc.DocumentLiveCheck(context.Background(), mongoProject)
	if err != nil || len(check.SQLTables)+len(check.EdgeTables)+len(check.SQLFunctions) != 0 {
		t.Fatalf("check %+v %v", check, err)
	}
	if err := h.switchOn("orders", ownerFields); err != nil || len(docs[mongoProject]) != 0 {
		t.Fatalf("err %v rules %+v", err, docs[mongoProject])
	}
}

func TestAnEdgeFunctionsTablesAreNamedAsSuchAndNeverToBeDropped(t *testing.T) {
	h := newMongoUsersHarness(t)
	h.svc.SetDocumentPermissions(fakePermissionDocs{})
	h.sqlTables("table:nosql.todos\n", nil)
	check, err := h.svc.DocumentLiveCheck(context.Background(), mongoProject)
	if err != nil || len(check.SQLTables) != 0 || !slices.Equal(check.EdgeTables, []string{"nosql.todos"}) {
		t.Fatalf("check %+v %v", check, err)
	}
	err = h.switchOn("orders", ownerFields)
	if !errors.Is(err, ErrSQLStillServed) || !strings.Contains(err.Error(), "edge function") || strings.Contains(strings.ToLower(err.Error()), "drop") {
		t.Fatalf("refusal: %v", err)
	}
}

// recordWriteFails is a vault that takes the declaration and not the record.
type recordWriteFails struct{ *fakeVault }

func (v recordWriteFails) Put(path string, data map[string]string) error {
	if path == documentRecordVaultPath(mongoProject) {
		return errors.New("no space left on device")
	}
	return v.fakeVault.Put(path, data)
}

func TestASwitchThatStoppedHalfWayIsFinishedByTheNextTry(t *testing.T) {
	for name, act := range map[string]func(*mongoUsersHarness) error{
		"on":            func(h *mongoUsersHarness) error { return h.switchOn("notes", ownerFields) },
		"field removed": func(h *mongoUsersHarness) error { return h.declare(`[{"name":"orders"},{"name":"items"}]`) },
	} {
		t.Run(name, func(t *testing.T) {
			h, _, events := changeHarness(t)
			if _, err := h.sync(); err != nil {
				t.Fatal(err)
			}
			h.svc.SetVault(recordWriteFails{h.vault})
			if err := act(h); err == nil {
				t.Fatal("reported done")
			}
			h.svc.SetVault(h.vault)
			events.kinds = nil
			_ = act(h)
			record := h.vault.data[documentRecordVaultPath(mongoProject)]
			if record[domain.CredentialCollectionsKey] != h.declaredNow(t) {
				t.Fatalf("the engine still holds %s", record[domain.CredentialCollectionsKey])
			}
			if name == "field removed" && !events.closes() {
				t.Fatalf("events %v", events.kinds)
			}
		})
	}
}

func TestTheSyncThatNarrowsARecordClosesOpenSubscriptions(t *testing.T) {
	h, _, events := changeHarness(t)
	if _, err := h.sync(); err != nil {
		t.Fatal(err)
	}
	h.svc.SetVault(recordWriteFails{h.vault})
	if err := h.declare(`[{"name":"orders"},{"name":"items"}]`); err == nil {
		t.Fatal("reported done")
	}
	h.svc.SetVault(h.vault)
	events.kinds = nil
	if _, err := h.sync(); err != nil || !events.closes() {
		t.Fatalf("sync %v events %v", err, events.kinds)
	}
}
