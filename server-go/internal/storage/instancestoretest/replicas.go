// Package instancestoretest is the contract every store that admits read replicas passes: the Postgres
// store, the file store and the in-memory fake run the same cases, so the fakes cannot drift (EXC-956).
package instancestoretest

import (
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Store is what the contract needs of a store.
type Store interface {
	storage.InstanceStore
	storage.ReplicaAdmitter
	storage.ReplicaReader
	storage.ReplicaPromoter
	storage.PromotionMarkLister
}

const (
	orgOne = "org-one"
	orgTwo = "org-two"
)

// Run runs the contract against fresh stores made by newStore.
func Run(t *testing.T, newStore func(t *testing.T) Store) {
	t.Helper()
	cases := map[string]func(*testing.T, Store){
		"a replica is admitted up to the limit":                   admitsUpToTheLimit,
		"a limit of none admits none":                             aLimitOfNoneAdmitsNone,
		"the limit is per source":                                 limitIsPerSource,
		"a source that is not a running primary is refused":       refusesUnsuitableSources,
		"a taken id is refused":                                   takenIDIsRefused,
		"a source with replicas is not claimed for teardown":      sourceWithReplicasIsNotClaimed,
		"a copying replica is claimed, a building primary is not": copyingReplicaIsClaimed,
		"a running replica is promoted to a standalone primary":   promotesARunningReplica,
		"only a running replica can be promoted":                  refusesUnpromotableRows,
		"a promotion needs a free project slot":                   promotionNeedsAFreeSlot,
		"a promotion files the backups it set up":                 promotionRecordsItsBackups,
		"only the rows marked as promoting are listed":            listsOnlyMarkedPromotions,
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) { run(t, newStore(t)) })
	}
}

func primary(id, org string) *domain.DatabaseInstance {
	return &domain.DatabaseInstance{ProjectID: id, ProjectName: id, OrgID: org, OwnerID: "u-1", Namespace: org + "-" + id,
		DBType: domain.PostgreSQL, Status: string(domain.StatusActive)}
}

func replica(id, org, source string) *domain.DatabaseInstance {
	inst := primary(id, org)
	inst.Kind, inst.SourceProjectID = domain.KindReadReplica, source
	return inst
}

func seed(t *testing.T, store Store, insts ...*domain.DatabaseInstance) {
	t.Helper()
	for _, inst := range insts {
		if err := store.Create(inst); err != nil {
			t.Fatalf("seed %s: %v", inst.ProjectID, err)
		}
	}
}

func admitsUpToTheLimit(t *testing.T, store Store) {
	seed(t, store, primary("src", orgOne))
	for _, id := range []string{"r1", "r2"} {
		if err := store.CreateReplicaWithinLimit(replica(id, orgOne, "src"), 2); err != nil {
			t.Fatalf("replica %s under a limit of 2: %v", id, err)
		}
	}
	if err := store.CreateReplicaWithinLimit(replica("r3", orgOne, "src"), 2); !errors.Is(err, storage.ErrReplicaLimitReached) {
		t.Fatalf("a third replica under a limit of 2: %v", err)
	}
	if found, _ := store.FindByProjectID("r3"); found != nil {
		t.Fatal("a refused replica was stored")
	}
	if held, _ := store.FindReplicasOf("src"); len(held) != 2 {
		t.Fatalf("replicas held = %d, want 2", len(held))
	}
}

func aLimitOfNoneAdmitsNone(t *testing.T, store Store) {
	seed(t, store, primary("src", orgOne))
	for _, limit := range []int{0, -1} {
		if err := store.CreateReplicaWithinLimit(replica("r1", orgOne, "src"), limit); !errors.Is(err, storage.ErrReplicaLimitReached) {
			t.Fatalf("limit %d: %v", limit, err)
		}
	}
}

func limitIsPerSource(t *testing.T, store Store) {
	seed(t, store, primary("a", orgOne), primary("b", orgOne))
	if err := store.CreateReplicaWithinLimit(replica("ra", orgOne, "a"), 1); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateReplicaWithinLimit(replica("rb", orgOne, "b"), 1); err != nil {
		t.Fatalf("another source's replica must not count: %v", err)
	}
}

func refusesUnsuitableSources(t *testing.T, store Store) {
	paused := primary("paused", orgOne)
	paused.Status = string(domain.StatusPaused)
	seed(t, store, primary("theirs", orgTwo), paused, primary("real", orgOne))
	seed(t, store, replica("middle", orgOne, "real"))
	cases := map[string]string{
		"no such source":      "ghost",
		"another org's":       "theirs",
		"a paused source":     "paused",
		"a replica as source": "middle",
	}
	for name, source := range cases {
		err := store.CreateReplicaWithinLimit(replica("r-"+source, orgOne, source), 5)
		if !errors.Is(err, storage.ErrReplicaSourceInvalid) {
			t.Errorf("%s: %v, want the source refused", name, err)
		}
	}
}

func takenIDIsRefused(t *testing.T, store Store) {
	seed(t, store, primary("src", orgOne), primary("taken", orgOne))
	if err := store.CreateReplicaWithinLimit(replica("taken", orgOne, "src"), 5); !errors.Is(err, storage.ErrProjectExists) {
		t.Fatalf("an id a project holds: %v", err)
	}
}

// A teardown claim and a replica create race on the source: the claim re-checks for replicas where it takes
// the source's row, so a replica that landed first stops it (EXC-956).
func sourceWithReplicasIsNotClaimed(t *testing.T, store Store) {
	seed(t, store, primary("src", orgOne), primary("lone", orgOne))
	if err := store.CreateReplicaWithinLimit(replica("r1", orgOne, "src"), 1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginDeletion("src", nil); !errors.Is(err, storage.ErrSourceHasReplicas) {
		t.Fatalf("claiming a source with a replica: %v", err)
	}
	if stored, _ := store.FindByProjectID("src"); stored == nil || stored.Status != string(domain.StatusActive) {
		t.Fatalf("the refused source changed: %+v", stored)
	}
	if _, err := store.BeginDeletion("lone", nil); err != nil {
		t.Fatalf("a source with no replica is claimed: %v", err)
	}
	if _, err := store.BeginDeletion("r1", nil); err != nil {
		t.Fatalf("a replica is claimed: %v", err)
	}
	if err := store.CreateReplicaWithinLimit(replica("r2", orgOne, "lone"), 5); !errors.Is(err, storage.ErrReplicaSourceInvalid) {
		t.Fatalf("a replica onto a source already being deleted: %v", err)
	}
}

// A replica's build copies a whole database and keeps its row moving, so the delete a user asks for must land
// at once; a primary's build still refuses it while it moves (EXC-956).
func copyingReplicaIsClaimed(t *testing.T, store Store) {
	seed(t, store, primary("src", orgOne))
	copying := replica("r1", orgOne, "src")
	copying.Status = string(domain.StatusProvisioning)
	building := primary("building", orgOne)
	building.Status = string(domain.StatusProvisioning)
	building.UpdatedAt = &domain.FlexTime{Time: time.Now()}
	copying.UpdatedAt = building.UpdatedAt
	seed(t, store, copying, building)
	if _, err := store.BeginDeletion("r1", nil); err != nil {
		t.Fatalf("a replica still copying: %v", err)
	}
	if stored, _ := store.FindByProjectID("r1"); stored == nil || stored.Status != string(domain.StatusDeleting) {
		t.Fatalf("the claimed replica is %+v", stored)
	}
	if _, err := store.BeginDeletion("building", nil); !errors.Is(err, storage.ErrProjectBusy) {
		t.Fatalf("a primary still building: %v", err)
	}
}

func promotesARunningReplica(t *testing.T, store Store) {
	seed(t, store, primary("src", orgOne), replica("r1", orgOne, "src"), replica("r2", orgOne, "src"))
	if err := store.PromoteReplica("r1", promotion(), 0); err != nil {
		t.Fatal(err)
	}
	got, _ := store.FindByProjectID("r1")
	if got.IsReadReplica() || got.SourceProjectID != "" || got.Username != promotedOwner || got.Status != string(domain.StatusActive) {
		t.Fatalf("promoted row %+v", got)
	}
	if held, _ := store.FindReplicasOf("src"); len(held) != 1 || held[0].ProjectID != "r2" {
		t.Fatalf("the source still lists %d replicas after one was promoted", len(held))
	}
	if err := store.PromoteReplica("r1", promotion(), 0); !errors.Is(err, storage.ErrNotAReplica) {
		t.Fatalf("a second promotion: %v", err)
	}
}

func refusesUnpromotableRows(t *testing.T, store Store) {
	building := replica("building", orgOne, "src")
	building.Status = string(domain.StatusProvisioning)
	failed := replica("failed", orgOne, "src")
	failed.Status = "FAILED"
	seed(t, store, primary("src", orgOne), building, failed)
	cases := map[string]struct {
		id   string
		want error
	}{
		"a primary":          {"src", storage.ErrNotAReplica},
		"a replica building": {"building", storage.ErrReplicaNotRunning},
		"a failed replica":   {"failed", storage.ErrReplicaNotRunning},
		"no such project":    {"ghost", storage.ErrProjectNotFound},
	}
	for name, c := range cases {
		if err := store.PromoteReplica(c.id, promotion(), 0); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if got, _ := store.FindByProjectID("building"); !got.IsReadReplica() {
		t.Error("a refused promotion changed the row")
	}
}

func promotionNeedsAFreeSlot(t *testing.T, store Store) {
	seed(t, store, primary("src", orgOne), primary("other", orgOne), replica("r1", orgOne, "src"))
	if err := store.PromoteReplica("r1", promotion(), 2); !errors.Is(err, storage.ErrOrgProjectLimitReached) {
		t.Fatalf("two projects held under a limit of 2: %v", err)
	}
	if got, _ := store.FindByProjectID("r1"); !got.IsReadReplica() {
		t.Fatal("a refused promotion changed the row")
	}
	if err := store.PromoteReplica("r1", promotion(), 3); err != nil {
		t.Fatalf("a free slot: %v", err)
	}
}

// promotedOwner is the owner login a promotion records.
const promotedOwner = "owner1"

func promotion() storage.Promotion { return storage.Promotion{OwnerUsername: promotedOwner} }

// A promotion that sets backups up files them on the row in the same step; one that does not leaves them unset.
func promotionRecordsItsBackups(t *testing.T, store Store) {
	seed(t, store, primary("src", orgOne), replica("r1", orgOne, "src"), replica("r2", orgOne, "src"))
	with := storage.Promotion{OwnerUsername: promotedOwner, Backup: &storage.PromotionBackup{Schedule: "0 2 * * *", RetentionDays: 7}}
	if err := store.PromoteReplica("r1", with, 0); err != nil {
		t.Fatal(err)
	}
	got, _ := store.FindByProjectID("r1")
	if got.BackupEnabled == nil || !*got.BackupEnabled || got.BackupSchedule != "0 2 * * *" || got.BackupRetentionDays == nil || *got.BackupRetentionDays != 7 {
		t.Errorf("backups on the row: %v %q %v", got.BackupEnabled, got.BackupSchedule, got.BackupRetentionDays)
	}
	if err := store.PromoteReplica("r2", promotion(), 0); err != nil {
		t.Fatal(err)
	}
	if without, _ := store.FindByProjectID("r2"); without.BackupEnabled != nil && *without.BackupEnabled {
		t.Errorf("a promotion with no backups enabled them: %v", without.BackupEnabled)
	}
}

func listsOnlyMarkedPromotions(t *testing.T, store Store) {
	marked, other := replica("r-marked", orgOne, "src"), replica("r-other", orgOne, "src")
	marked.CurrentStage = domain.StagePromoting
	other.CurrentStage = domain.StageCompleted
	seed(t, store, primary("src", orgOne), marked, other)
	listed, err := store.FindMarkedPromotions()
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].ProjectID != "r-marked" || listed[0].SourceProjectID != "src" {
		t.Fatalf("listed %v", listed)
	}
}
