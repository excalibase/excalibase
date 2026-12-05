package service

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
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
func replicaSetup(t *testing.T, builder ReplicaBuilder) (*ProvisioningService, string) {
	t.Helper()
	svc, store, _ := setupProvisioningTest(t)
	setOrgTier(svc, "org1", domain.Standard)
	svc.SetBackgroundRunner(func(f func()) { f() })
	if builder != nil {
		svc.SetReplicaBuilder(builder)
	}
	source := &domain.DatabaseInstance{ProjectID: "proj-src0001", ProjectName: "shop", OrgID: "org1", OwnerID: "u1", Tier: domain.Standard,
		DBType: domain.PostgreSQL, Status: string(domain.StatusActive), Namespace: "org1-proj-src0001", Infra: domain.NewInfraNames("proj-src0001")}
	if err := store.Create(source); err != nil {
		t.Fatal(err)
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
		"another org": func(i *domain.DatabaseInstance) { i.OrgID = "org2" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			builder := &fakeReplicaBuilder{}
			svc, source := replicaSetup(t, builder)
			stored, _ := svc.store.FindByProjectID(source)
			change(stored)
			if err := svc.store.Update(stored); err != nil {
				t.Fatal(err)
			}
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
