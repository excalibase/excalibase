package service

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type fakeReplicaBuilder struct {
	mu     sync.Mutex
	built  []string
	source []string
	err    error
}

func (b *fakeReplicaBuilder) BuildReplica(_ context.Context, replica, source *domain.DatabaseInstance) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.built = append(b.built, replica.ProjectID)
	b.source = append(b.source, source.ProjectID)
	return b.err
}

// replicaSetup is a service with a running Postgres source of org1 on a plan that allows replicas.
// A change is applied to the source before it is stored, as the store keeps some fields on update.
func replicaSetup(t *testing.T, builder ReplicaBuilder, changes ...func(*domain.DatabaseInstance)) (*ProvisioningService, string) {
	t.Helper()
	svc, store, _ := setupProvisioningTest(t)
	setOrgTier(svc, "org1", domain.Standard)
	svc.SetBackgroundRunner(func(f func()) { f() })
	if builder != nil {
		svc.SetReplicaBuilder(builder)
	}
	source := &domain.DatabaseInstance{ProjectID: "proj-src0001", ProjectName: "shop", OrgID: "org1", OwnerID: "u1", Tier: domain.Standard,
		DBType: domain.PostgreSQL, Status: string(domain.StatusActive), Namespace: "org1-proj-src0001", Infra: domain.NewInfraNames("proj-src0001")}
	for _, change := range changes {
		change(source)
	}
	if err := store.Create(source); err != nil {
		t.Fatal(err)
	}
	// A running source has its namespace; one the API server does not know is a source that is gone.
	if kube, ok := svc.k8sClient.(*k8s.MockClient); ok {
		if kube.Namespaces == nil {
			kube.Namespaces = map[string]bool{}
		}
		kube.Namespaces[source.Namespace] = true
	}
	return svc, source.ProjectID
}

func TestAReplicaIsAdmittedInTheSourcesOrgAndHandedToTheBuilder(t *testing.T) {
	builder := &fakeReplicaBuilder{}
	svc, source := replicaSetup(t, builder)

	replica, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "reports", OwnerID: "u-admin"})
	if err != nil {
		t.Fatal(err)
	}
	if !replica.IsReadReplica() || replica.SourceProjectID != source || replica.OrgID != "org1" || replica.OwnerID != "u-admin" ||
		replica.DBType != domain.PostgreSQL || replica.ProjectName != "reports" || replica.ProjectID == source {
		t.Fatalf("replica row = %+v", replica)
	}
	if replica.Infra.PostgresCluster() == "" || replica.Infra.PostgresCluster() == domain.NewInfraNames(source).PostgresCluster() {
		t.Fatalf("a replica has names of its own: %+v", replica.Infra)
	}
	if len(builder.built) != 1 || builder.built[0] != replica.ProjectID || builder.source[0] != source {
		t.Fatalf("builder saw %v from %v", builder.built, builder.source)
	}
	if held, _ := svc.store.CountOrgProjects("org1"); held != 1 {
		t.Fatalf("slots held = %d, a replica takes none", held)
	}
}

func TestAReplicaBuildThatFailsLeavesTheRowFailedWithTheReason(t *testing.T) {
	svc, source := replicaSetup(t, &fakeReplicaBuilder{err: errors.New("no capacity")})
	replica, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "r"})
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := svc.store.FindByProjectID(replica.ProjectID)
	if stored == nil || stored.Status != "FAILED" || stored.FailureReason == "" {
		t.Fatalf("stored replica = %+v, want FAILED with a reason", stored)
	}
}

func TestWithNoBuilderNothingIsAdmitted(t *testing.T) {
	svc, source := replicaSetup(t, nil)
	if _, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "r"}); !errors.Is(err, ErrReplicaBuilderUnavailable) {
		t.Fatalf("err = %v, want builder unavailable", err)
	}
	if replicas, _ := svc.store.(interface {
		FindReplicasOf(string) ([]*domain.DatabaseInstance, error)
	}).FindReplicasOf(source); len(replicas) != 0 {
		t.Fatalf("a row was left behind: %v", replicas)
	}
}

func TestASourceThatIsNotSuitableIsRefusedBeforeAnyRow(t *testing.T) {
	cases := map[string]func(*domain.DatabaseInstance){
		"paused":      func(i *domain.DatabaseInstance) { i.Status = string(domain.StatusPaused) },
		"mysql":       func(i *domain.DatabaseInstance) { i.DBType = domain.MySQL },
		"a replica":   func(i *domain.DatabaseInstance) { i.Kind, i.SourceProjectID = domain.KindReadReplica, "proj-other" },
		"no database": func(i *domain.DatabaseInstance) { i.NoDatabase = true },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			builder := &fakeReplicaBuilder{}
			svc, source := replicaSetup(t, builder, change)
			_, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "r"})
			if !errors.Is(err, domain.ErrReplicaSourceUnsuitable) {
				t.Fatalf("err = %v, want unsuitable", err)
			}
			if len(builder.built) != 0 {
				t.Fatal("the builder ran for an unsuitable source")
			}
		})
	}
	svc, _ := replicaSetup(t, &fakeReplicaBuilder{})
	if _, err := svc.CreateReadReplica(context.Background(), "proj-nope", ReplicaRequest{Name: "r"}); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("no such source: %v", err)
	}
}

func TestThePlansReplicaLimitIsPerSource(t *testing.T) {
	svc, source := replicaSetup(t, &fakeReplicaBuilder{})
	if _, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "one"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "two"}); !errors.Is(err, ErrReplicaLimitReached) {
		t.Fatalf("a second replica on a plan of one: %v", err)
	}
	free, freeSource := replicaSetup(t, &fakeReplicaBuilder{})
	setOrgTier(free, "org1", domain.Free)
	if _, err := free.CreateReadReplica(context.Background(), freeSource, ReplicaRequest{Name: "r"}); !errors.Is(err, ErrReplicaLimitReached) {
		t.Fatalf("a plan with no replicas: %v", err)
	}
}

func TestASourceWithReplicasCannotBeDeletedUntilTheyAreGone(t *testing.T) {
	svc, source := replicaSetup(t, &fakeReplicaBuilder{})
	replica, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "r"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := svc.ScheduleDeletion(ctx, source, DeprovisionOptions{}); !errors.Is(err, ErrSourceHasReplicas) {
		t.Fatalf("scheduled deletion: %v, want the source refused", err)
	}
	if err := svc.Deprovision(ctx, source); !errors.Is(err, ErrSourceHasReplicas) {
		t.Fatalf("deprovision: %v, want the source refused", err)
	}
	if stored, _ := svc.store.FindByProjectID(source); stored == nil || stored.Status != string(domain.StatusActive) {
		t.Fatalf("the refused source changed: %+v", stored)
	}
	// The replica itself may be deleted at once.
	if _, err := svc.ScheduleDeletion(ctx, replica.ProjectID, DeprovisionOptions{}); errors.Is(err, ErrSourceHasReplicas) {
		t.Fatalf("a replica was refused as a source: %v", err)
	}
}

// blindToReplicas is a store that reads no replicas, as a store racing another caller sees none yet.
type blindToReplicas struct{ storage.InstanceStore }

func (b blindToReplicas) FindReplicasOf(string) ([]*domain.DatabaseInstance, error) { return nil, nil }

func (b blindToReplicas) CreateReplicaWithinLimit(replica *domain.DatabaseInstance, limit int) error {
	return b.InstanceStore.(storage.ReplicaAdmitter).CreateReplicaWithinLimit(replica, limit)
}

func TestThePlansLimitIsEnforcedWhereTheRowIsWrittenNotOnAStaleCount(t *testing.T) {
	svc, source := replicaSetup(t, &fakeReplicaBuilder{})
	svc.store = blindToReplicas{svc.store}
	if _, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "one"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "two"}); !errors.Is(err, ErrReplicaLimitReached) {
		t.Fatalf("a second replica when the count read none: %v, want the limit", err)
	}
}

// storeOf hides everything of a store but the plain interface.
type plainStore struct{ storage.InstanceStore }

func TestAStoreThatCannotCountReplicasFailsClosed(t *testing.T) {
	svc, source := replicaSetup(t, &fakeReplicaBuilder{})
	svc.store = plainStore{svc.store}
	if _, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "r"}); !errors.Is(err, ErrReplicaStoreUnsupported) {
		t.Fatalf("create: %v, want the store refused", err)
	}
	if err := svc.Deprovision(context.Background(), source); !errors.Is(err, ErrReplicaStoreUnsupported) {
		t.Fatalf("a delete cannot know there are no replicas: %v, want refused", err)
	}
	if stored, _ := svc.store.FindByProjectID(source); stored == nil || stored.Status != string(domain.StatusActive) {
		t.Fatalf("the source changed: %+v", stored)
	}
}

func TestASourceWithAReplicaScheduledForDeletionSaysWhenItsGraceEnds(t *testing.T) {
	svc, source := replicaSetup(t, &fakeReplicaBuilder{})
	replica, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "r"})
	if err != nil {
		t.Fatal(err)
	}
	due := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	stored, _ := svc.store.FindByProjectID(replica.ProjectID)
	stored.Status, stored.DeletionDueAt = string(domain.StatusPendingDeletion), &due
	if err := svc.store.Update(stored); err != nil {
		t.Fatal(err)
	}
	err = svc.Deprovision(context.Background(), source)
	if !errors.Is(err, ErrSourceHasReplicas) {
		t.Fatalf("a source whose replica waits out its grace: %v, want still refused", err)
	}
	for _, want := range []string{replica.ProjectID, "scheduled for deletion", "2026-12-20T10:00:00Z"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q lacks %q", err.Error(), want)
		}
	}
}

func TestAReplicaNameIsTrimmedAndBoundedAndTheDefaultFits(t *testing.T) {
	svc, source := replicaSetup(t, &fakeReplicaBuilder{})
	for name, want := range map[string]error{"   ": ErrInvalidReplicaName, strings.Repeat("x", 101): ErrInvalidReplicaName} {
		if _, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: name}); !errors.Is(err, want) {
			t.Errorf("name %.10q: %v, want %v", name, err, want)
		}
	}
	trimmed, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "  reports  "})
	if err != nil || trimmed.ProjectName != "reports" {
		t.Fatalf("trimmed = %+v, %v", trimmed, err)
	}
	longSvc, longSource := replicaSetup(t, &fakeReplicaBuilder{}, func(i *domain.DatabaseInstance) { i.ProjectName = strings.Repeat("y", 100) })
	derived, err := longSvc.CreateReadReplica(context.Background(), longSource, ReplicaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(derived.ProjectName) > domain.MaxProjectNameLength {
		t.Fatalf("a default name of %d characters", utf8.RuneCountInString(derived.ProjectName))
	}
}

func TestSweepingDueDeletionsTearsReplicasDownBeforeTheirSources(t *testing.T) {
	h := newGraceHarness(t)
	ctx := context.Background()
	builder := &fakeReplicaBuilder{}
	h.svc.SetReplicaBuilder(builder)
	h.svc.SetBackgroundRunner(func(f func()) { f() })
	setOrgTier(h.svc, "org1", domain.Standard)
	replica, err := h.svc.CreateReadReplica(ctx, graceProject, ReplicaRequest{Name: "r"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{replica.ProjectID, graceProject} {
		stored, _ := h.store.FindByProjectID(id)
		due := h.now.Add(-time.Hour)
		stored.Status, stored.DeletionDueAt = string(domain.StatusPendingDeletion), &due
		if err := h.store.Update(stored); err != nil {
			t.Fatal(err)
		}
	}
	report := h.svc.RunDueDeletions(ctx)
	if len(report.Failed) != 0 || len(report.Deleted) != 2 || report.Deleted[0] != replica.ProjectID {
		t.Fatalf("report = %+v, want the replica first and nothing failed", report)
	}
	if h.row(t) != nil {
		t.Fatal("the source is still there once its replica is gone")
	}
}

func TestADefaultReplicaNameOfABlankNamedSourceHasNoLeadingSpace(t *testing.T) {
	svc, source := replicaSetup(t, &fakeReplicaBuilder{}, func(i *domain.DatabaseInstance) { i.ProjectName = "" })
	replica, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{})
	if err != nil || replica.ProjectName != "replica" {
		t.Fatalf("name %q, %v, want \"replica\"", replica.ProjectName, err)
	}
}

func TestASweepWaitsForAReplicaThatIsNotDueYetWithoutFailingTheSource(t *testing.T) {
	h := newGraceHarness(t)
	ctx := context.Background()
	h.svc.SetReplicaBuilder(&fakeReplicaBuilder{})
	h.svc.SetBackgroundRunner(func(f func()) { f() })
	setOrgTier(h.svc, "org1", domain.Standard)
	replica, err := h.svc.CreateReadReplica(ctx, graceProject, ReplicaRequest{Name: "r"})
	if err != nil {
		t.Fatal(err)
	}
	schedule := map[string]time.Duration{graceProject: -time.Hour, replica.ProjectID: time.Hour}
	for id, offset := range schedule {
		stored, _ := h.store.FindByProjectID(id)
		due := h.now.Add(offset)
		stored.Status, stored.DeletionDueAt = string(domain.StatusPendingDeletion), &due
		if err := h.store.Update(stored); err != nil {
			t.Fatal(err)
		}
	}
	report := h.svc.RunDueDeletions(ctx)
	if len(report.Failed) != 0 || len(report.Deleted) != 0 {
		t.Fatalf("report = %+v, want the source left waiting, not failed", report)
	}
	if h.row(t) == nil {
		t.Fatal("the source went while its replica still streams")
	}
}

// flakyReplicaStore fails the replica reads, the admission or the update on demand, and otherwise defers to the real store.
type flakyReplicaStore struct {
	storage.InstanceStore
	listErr, admitErr, updateErr error
	hideRows                     bool
}

func (f flakyReplicaStore) FindReplicasOf(sourceID string) ([]*domain.DatabaseInstance, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.InstanceStore.(storage.ReplicaReader).FindReplicasOf(sourceID)
}

func (f flakyReplicaStore) CreateReplicaWithinLimit(replica *domain.DatabaseInstance, limit int) error {
	if f.admitErr != nil {
		return f.admitErr
	}
	return f.InstanceStore.(storage.ReplicaAdmitter).CreateReplicaWithinLimit(replica, limit)
}

func (f flakyReplicaStore) Update(inst *domain.DatabaseInstance) error {
	if f.updateErr != nil {
		return f.updateErr
	}
	return f.InstanceStore.Update(inst)
}

func (f flakyReplicaStore) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	if f.updateErr != nil {
		return f.updateErr
	}
	return f.InstanceStore.UpdateIfStatus(inst, expected)
}

func (f flakyReplicaStore) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	inst, err := f.InstanceStore.FindByProjectID(id)
	if f.hideRows && inst != nil && inst.IsReadReplica() {
		return nil, nil
	}
	return inst, err
}

func TestListReadReplicasAnswersForItsProjectOnly(t *testing.T) {
	svc, source := replicaSetup(t, &fakeReplicaBuilder{})
	replica, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "r"})
	if err != nil {
		t.Fatal(err)
	}
	listed, err := svc.ListReadReplicas(source)
	if err != nil || len(listed) != 1 || listed[0].ProjectID != replica.ProjectID {
		t.Fatalf("listed %v, %v", listed, err)
	}
	if _, err := svc.ListReadReplicas("proj-nope"); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("an unknown project: %v", err)
	}
	svc.store = flakyReplicaStore{InstanceStore: svc.store, listErr: errors.New("db down")}
	if _, err := svc.ListReadReplicas(source); !errors.Is(err, ErrProjectStoreUnavailable) {
		t.Fatalf("a store that fails: %v, want unavailable", err)
	}
}

func TestACreateIsRefusedWhenItsStepsCannotBeAnswered(t *testing.T) {
	ctx := context.Background()
	t.Run("the source's org is unknown", func(t *testing.T) {
		svc, source := replicaSetup(t, &fakeReplicaBuilder{}, func(i *domain.DatabaseInstance) { i.OrgID = "org-ghost" })
		if _, err := svc.CreateReadReplica(ctx, source, ReplicaRequest{}); !errors.Is(err, ErrOrgTierUnresolved) {
			t.Fatalf("%v, want the plan unresolved", err)
		}
	})
	t.Run("the org's owner is suspended", func(t *testing.T) {
		svc, source := replicaSetup(t, &fakeReplicaBuilder{})
		svc.SetOrgGuard(orgguard.New(svc.store, func(context.Context) (map[string]bool, error) { return map[string]bool{"org1": true}, nil }))
		if _, err := svc.CreateReadReplica(ctx, source, ReplicaRequest{}); !errors.Is(err, orgguard.ErrOrgSuspended) {
			t.Fatalf("%v, want the suspension", err)
		}
	})
	t.Run("the store fails to write", func(t *testing.T) {
		svc, source := replicaSetup(t, &fakeReplicaBuilder{})
		svc.store = flakyReplicaStore{InstanceStore: svc.store, admitErr: errors.New("disk full at 10.0.0.1")}
		if _, err := svc.CreateReadReplica(ctx, source, ReplicaRequest{}); !errors.Is(err, ErrProjectStoreUnavailable) {
			t.Fatalf("%v, want unavailable", err)
		}
	})
	t.Run("the source stopped running between the check and the write", func(t *testing.T) {
		svc, source := replicaSetup(t, &fakeReplicaBuilder{})
		svc.store = flakyReplicaStore{InstanceStore: svc.store, admitErr: storage.ErrReplicaSourceInvalid}
		if _, err := svc.CreateReadReplica(ctx, source, ReplicaRequest{}); !errors.Is(err, domain.ErrReplicaSourceUnsuitable) {
			t.Fatalf("%v, want the source unsuitable", err)
		}
	})
	t.Run("the source is gone", func(t *testing.T) {
		svc, _ := replicaSetup(t, &fakeReplicaBuilder{})
		if _, err := svc.CreateReadReplica(ctx, "proj-nope", ReplicaRequest{}); !errors.Is(err, ErrProjectNotFound) {
			t.Fatalf("%v", err)
		}
	})
}

func TestAFailedBuildIsLoggedEvenWhenItsRowCannotBeMarked(t *testing.T) {
	cases := map[string]struct {
		wrap       func(storage.InstanceStore) storage.InstanceStore
		wantLogged string
	}{
		"the row cannot be read": {
			wrap: func(s storage.InstanceStore) storage.InstanceStore {
				return flakyReplicaStore{InstanceStore: s, hideRows: true}
			},
		},
		"the update cannot be kept": {
			wrap: func(s storage.InstanceStore) storage.InstanceStore {
				return flakyReplicaStore{InstanceStore: s, updateErr: errors.New("db down")}
			},
			wantLogged: "record the failure",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) { checkFailedBuildLogged(t, c.wrap, c.wantLogged) })
	}
}

// checkFailedBuildLogged runs a create whose build fails on a store that cannot mark the row, and checks what
// was logged and what the row kept.
func checkFailedBuildLogged(t *testing.T, wrap func(storage.InstanceStore) storage.InstanceStore, wantLogged string) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	builder := &fakeReplicaBuilder{err: errors.New("no capacity")}
	svc, source := replicaSetup(t, builder)
	svc.store = wrap(svc.store)
	replica, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "r"})
	if err != nil || replica.Status != domain.StatusProvisioning || len(builder.built) != 1 {
		t.Fatalf("the create still answers as admitted: %+v, %v, built %v", replica, err, builder.built)
	}
	output := logged.String()
	for _, want := range []string{"did not build: no capacity", wantLogged} {
		if !strings.Contains(output, want) {
			t.Errorf("no %q line in %q", want, output)
		}
	}
	if strings.Contains(output, "background work panicked") {
		t.Errorf("the failure path panicked: %q", output)
	}
	if wantLogged == "" {
		return
	}
	if stored, _ := svc.store.FindByProjectID(replica.ProjectID); stored == nil || stored.Status != domain.StatusProvisioning {
		t.Errorf("a row whose update failed changed: %+v", stored)
	}
}

func TestADeleteNamesAReplicaWithNoGraceDateWithoutOne(t *testing.T) {
	svc, source := replicaSetup(t, &fakeReplicaBuilder{})
	replica, err := svc.CreateReadReplica(context.Background(), source, ReplicaRequest{Name: "r"})
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := svc.store.FindByProjectID(replica.ProjectID)
	stored.Status = string(domain.StatusPendingDeletion)
	if err := svc.store.Update(stored); err != nil {
		t.Fatal(err)
	}
	err = svc.Deprovision(context.Background(), source)
	if !errors.Is(err, ErrSourceHasReplicas) || strings.Contains(err.Error(), "stays until") {
		t.Fatalf("%v, want the replica named and no date", err)
	}
}
