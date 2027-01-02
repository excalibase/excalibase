package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// provisionAt runs the provision that is refused while the org is full.
func provisionAt(svc *ProvisioningService, org string) error {
	_, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		PostgresVersion: "17", ProjectName: "second", OrgID: org, DBType: domain.PostgreSQL,
	})
	return err
}

func seedProject(t *testing.T, store storage.InstanceStore, id, name, org, status string) {
	t.Helper()
	if err := store.Create(&domain.DatabaseInstance{ProjectID: id, ProjectName: name, OrgID: org, Tier: domain.Free, Status: status}); err != nil {
		t.Fatalf("seed %s: %v", name, err)
	}
}

// EXC-1096 B: the refusal names the customer's own projects that hold the slots, with their state, and
// nothing else: not a failed project (it holds no slot), not another org's project, no org or project id.
func TestLimitRefusalNamesTheProjectsHoldingTheSlots(t *testing.T) {
	svc, store, _ := setupProvisioningTest(t)
	seedProject(t, store, "proj-secret-id1", "shop", "org-secret", "ACTIVE")
	seedProject(t, store, "proj-broken-id2", "broken-attempt", "org-secret", string(domain.StageFailed))
	seedProject(t, store, "proj-theirs-id3", "other-customer-db", "org1", "ACTIVE")

	err := provisionAt(svc, "org-secret")

	var limit *OrgProjectLimitError
	if !errors.As(err, &limit) {
		t.Fatalf("Provision = %v, want *OrgProjectLimitError", err)
	}
	want := `Your plan allows 1 project and it is in use by "shop" (running); delete one to free a slot, or write to support`
	if err.Error() != want {
		t.Fatalf("refusal = %q, want %q", err.Error(), want)
	}
	for _, leak := range []string{"org-secret", "proj-secret-id1", "broken-attempt", "other-customer-db", "FREE", "ACTIVE"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("the refusal must not carry %q: %q", leak, err)
		}
	}
	if limit.Limit != 1 || limit.Tier != domain.Free || len(limit.Holders) != 1 {
		t.Fatalf("refusal carries %+v", limit)
	}
}

// Every producer of a limit refusal says the same sentence for the same holders.
func TestLimitRefusalSentenceIsTheSameOnEveryPath(t *testing.T) {
	svc, store, _ := setupProvisioningTest(t)
	seedProject(t, store, "proj-one-id0001", "shop", "org1", "ACTIVE")
	ctx := context.Background()

	provision := provisionAt(svc, "org1")
	early := svc.EnsureOrgCanTakeProject(ctx, "org1")
	_, restore := svc.restoreSlotLimit(ctx, &domain.DatabaseInstance{ProjectID: "proj-other-id002", OrgID: "org1"})
	limit, _, _ := svc.OrgProjectLimit(ctx, "org1")
	empty := svc.ProjectLimitSentence(ctx, "org1", limit)

	for name, got := range map[string]string{"provision": errText(provision), "early check": errText(early), "restore": errText(restore), "empty create": empty} {
		if got != provision.Error() {
			t.Fatalf("%s says %q, provision says %q", name, got, provision.Error())
		}
	}
	if !strings.Contains(empty, `"shop" (running)`) {
		t.Fatalf("the sentence must name the holder: %q", empty)
	}
}

func errText(err error) string {
	if err == nil {
		return "<no error>"
	}
	return err.Error()
}

// Several holders are listed with their own states; a long list is cut.
func TestLimitSentenceListsHoldersAndCutsALongList(t *testing.T) {
	two := (&OrgProjectLimitError{Limit: 2, Holders: []storage.SlotHolder{{Name: "shop", Status: "ACTIVE"}, {Name: "blog", Status: "PAUSED"}}}).Error()
	if want := `Your plan allows 2 projects and they are in use by "shop" (running) and "blog" (paused); delete one to free a slot, or write to support`; two != want {
		t.Fatalf("two holders = %q, want %q", two, want)
	}
	var many []storage.SlotHolder
	for range 14 {
		many = append(many, storage.SlotHolder{Name: "p", Status: "ACTIVE"})
	}
	long := (&OrgProjectLimitError{Limit: 14, Holders: many}).Error()
	if !strings.Contains(long, "and 4 more") || strings.Count(long, `"p"`) != 10 {
		t.Fatalf("a long list must show 10 and count the rest: %q", long)
	}
	none := (&OrgProjectLimitError{Limit: 1}).Error()
	if want := "Your plan allows 1 project and it is in use; delete one to free a slot, or write to support"; none != want {
		t.Fatalf("no holders = %q, want %q", none, want)
	}
}

// A store that cannot list the holders still refuses, in the same words without names.
func TestLimitRefusalStillRefusesWhenTheHoldersCannotBeRead(t *testing.T) {
	svc, store, _ := setupProvisioningTest(t)
	seedProject(t, store, "proj-secret-id1", "shop", "org-secret", "ACTIVE")
	svc.store = noHolderStore{svc.store}

	err := provisionAt(svc, "org-secret")

	var limit *OrgProjectLimitError
	if !errors.As(err, &limit) || len(limit.Holders) != 0 || strings.Contains(err.Error(), "shop") {
		t.Fatalf("Provision = %v, want the refusal without names", err)
	}
}

// noHolderStore hides OrgSlotHolders, as a store that does not implement it.
type noHolderStore struct{ storage.InstanceStore }

// A FAILED project does not count against the plan: the failed attempt does not keep a Free org out of
// its next create (the case of EXC-1096), and a project in use still does.
func TestAFailedProjectDoesNotBlockANewCreate(t *testing.T) {
	f := newRetryFixture(t) // org1 (Free, one project) now holds one FAILED project

	if err := provisionAt(f.svc, "org1"); err != nil {
		t.Fatalf("a failed project must not hold the Free slot: %v", err)
	}
	if err := provisionAt(f.svc, "org1"); !errors.Is(err, storage.ErrOrgProjectLimitReached) {
		t.Fatalf("the new project holds the slot now, got %v", err)
	}
}

// Retrying the failed project takes a slot again, so a full org is refused with the sentence naming the
// project in the way, and the project stays FAILED.
func TestRetryOfAFailedProjectNeedsAFreeSlot(t *testing.T) {
	f := newRetryFixture(t)
	if err := provisionAt(f.svc, "org1"); err != nil {
		t.Fatalf("the replacement: %v", err)
	}

	_, err := f.retry()

	var limit *OrgProjectLimitError
	if !errors.As(err, &limit) || len(limit.Holders) != 1 {
		t.Fatalf("retry on a full org = %v, want the limit refusal naming one project", err)
	}
	if row := f.row(t); row.Status != rowFailed {
		t.Fatalf("a refused retry must leave the project FAILED, got %s", row.Status)
	}
}

// The single-host retry takes its slot in the same write that moves the row out of FAILED.
func TestRetryOfAFailedSingleHostProjectNeedsAFreeSlot(t *testing.T) {
	f, host := newHostRetryFixture(t, nil)
	host.failWith = nil
	if err := provisionAt(f.svc, "org1"); err != nil {
		t.Fatalf("the replacement: %v", err)
	}

	_, err := f.retry()

	var limit *OrgProjectLimitError
	if !errors.As(err, &limit) || len(limit.Holders) != 1 {
		t.Fatalf("retry on a full org = %v, want the limit refusal naming one project", err)
	}
	if row := f.row(t); row.Status != rowFailed || host.built != 1 {
		t.Fatalf("a refused retry must leave the project FAILED and build nothing: %s, built %d", row.Status, host.built)
	}
}

// The replica limit names support, not a plan nobody can choose (EXC-1640).
func TestTheReplicaLimitNamesAWayOutThatExists(t *testing.T) {
	for limit, want := range map[int]string{
		0: "Your plan does not include read replicas; write to support if you need one",
		1: "Your plan allows 1 read replica for this database and it is in use; delete one to free a slot, or write to support",
	} {
		if got := (&ReplicaLimitError{Limit: limit}).Error(); got != want {
			t.Errorf("limit %d: %q, want %q", limit, got, want)
		}
	}
}

// A kept backup that does not fit is not something freeing space or a plan choice can end; its data can be downloaded.
func TestAKeptBackupWithoutRoomNamesTheDownload(t *testing.T) {
	if !strings.HasSuffix(HeldRestoreNoSpaceReason, "the backup is still kept. Download it and load it yourself into a database with a larger disk") {
		t.Errorf("reason = %q", HeldRestoreNoSpaceReason)
	}
}
