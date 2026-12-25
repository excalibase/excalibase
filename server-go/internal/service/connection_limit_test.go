package service

import (
	"context"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// Bug 56: the tier table has no column for the connection limit, so a stored
// plan takes the built-in plan's, as the archive upload interval does.
func TestTierConfig_FreeAllows60ConnectionsFromTheStoredRowToo(t *testing.T) {
	svc := newRotationHarness(t).svc
	svc.SetFeatures(features.NewStatic())
	rows := map[domain.TierType]config.TierConfig{}
	for _, tier := range []domain.TierType{domain.Free, domain.Standard} {
		row := storedTier(t, tier)
		row.MaxConnections = 0 // the table has no such column
		rows[tier] = row
	}
	svc.SetTierStore(fakeTierStore{m: rows})
	free, err := svc.tierConfig(context.Background(), domain.Free)
	if err != nil || free.ConnectionLimit() != 60 {
		t.Fatalf("Free limit = %d, err %v; want 60", free.ConnectionLimit(), err)
	}
	standard, err := svc.tierConfig(context.Background(), domain.Standard)
	if err != nil || standard.ConnectionLimit() != 100 {
		t.Fatalf("Standard limit = %d, err %v; want 100", standard.ConnectionLimit(), err)
	}
}

// Bug 56, rule 3: the reconcile pass that gives an existing small database
// work_mem leaves its max_connections as it is, so nothing restarts.
func TestReconcileMemoryGuards_NeverMovesAnExistingDatabasesConnectionLimit(t *testing.T) {
	h := newRotationHarness(t)
	h.seedOlderCluster("512Mi", nil)
	if got, _ := h.clusterSetting("max_connections"); got != "100" {
		t.Fatalf("seed has %q, want 100", got)
	}
	report := h.svc.ReconcileMemoryGuards(context.Background())
	if len(report.Failed) != 0 || report.Updated != 1 {
		t.Fatalf("report = %+v", report)
	}
	if got, _ := h.clusterSetting("max_connections"); got != "100" {
		t.Errorf("max_connections = %q after the pass, want 100", got)
	}
	if got, _ := h.clusterSetting("work_mem"); got != "1MB" {
		t.Errorf("work_mem = %q, want the platform's 1MB", got)
	}
}

// A restore or a replica never runs fewer connections than the cluster it comes from.
func TestConnectionFloor_IsTheSourcesLiveLimit(t *testing.T) {
	h := newRotationHarness(t)
	h.seedOlderCluster("512Mi", nil) // 100
	got := connectionFloor(context.Background(), h.kube, rotNamespace, rotProject+"-postgres")
	if got != 100 {
		t.Errorf("floor under a source at 100 = %d", got)
	}
	sixty := k8s.BuildPostgreSQLCluster(k8s.PostgreSQLClusterOpts{ProjectID: rotProject, Infra: domain.NewInfraNames(rotProject), Namespace: rotNamespace,
		Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5", MaxConnections: 60}})
	h.kube.CRDs[rotNamespace+"/"+rotProject+"-postgres"] = sixty
	if got := connectionFloor(context.Background(), h.kube, rotNamespace, rotProject+"-postgres"); got != 60 {
		t.Errorf("floor under a source at 60 = %d", got)
	}
}

// A source that cannot be read (deleted project, API error) is not guessed
// low: the floor is Postgres's own 100, which no plan has ever exceeded.
func TestConnectionFloor_AnUnreadableSourceIsPostgresHundred(t *testing.T) {
	h := newRotationHarness(t)
	if got := connectionFloor(context.Background(), h.kube, "nowhere", "gone-postgres"); got != 100 {
		t.Errorf("floor of a missing source = %d, want 100", got)
	}
}

func renderedRestoreLimit(t *testing.T, plan config.TierConfig, floor int) string {
	t.Helper()
	target := restoreTarget{
		store: &domain.S3Credentials{Endpoint: "https://s3.example.test", Bucket: "b"},
		plan:  RestorePlan{Tier: domain.Free, Config: plan}, project: "new", namespace: "org-new", sourceArchive: "old",
	}
	src := &domain.DatabaseInstance{ProjectID: "old", DatabaseName: "app", Username: "owner"}
	if err := target.render(src, nil, clusterIdentity{atLeastConnections: floor}); err != nil {
		t.Fatalf("render: %v", err)
	}
	params, _, _ := unstructured.NestedStringMap(target.cluster.Object, "spec", "postgresql", "parameters")
	return params["max_connections"]
}

// Bug 56: restoring a database that has 100 gives a Free plan's restore 100,
// not the plan's 60: Postgres refuses to recover into fewer.
func TestRestoreRender_NeverStartsWithFewerConnectionsThanTheSource(t *testing.T) {
	free := config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5", StatementTimeout: "15s", MaxConnections: 60}
	if got := renderedRestoreLimit(t, free, 100); got != "100" {
		t.Errorf("restore of a source at 100 runs %s", got)
	}
	// Control: the same restore of a source at 60 keeps the plan's 60.
	if got := renderedRestoreLimit(t, free, 60); got != "60" {
		t.Errorf("restore of a source at 60 runs %s", got)
	}
}

func replicaLimitFor(t *testing.T, sourceLimit string) string {
	t.Helper()
	svc, kube, _ := builtReplicaSetup(t, func(src *domain.DatabaseInstance) { src.Tier = domain.Free })
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	key := source.Namespace + "/" + source.Infra.PostgresCluster()
	if sourceLimit != "" {
		cluster := k8s.BuildPostgreSQLCluster(k8s.PostgreSQLClusterOpts{ProjectID: source.ProjectID, Infra: source.Infra, Namespace: source.Namespace,
			Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5"}})
		_ = unstructured.SetNestedField(cluster.Object, sourceLimit, "spec", "postgresql", "parameters", "max_connections")
		kube.CRDs[key] = cluster
	} else {
		delete(kube.CRDs, key)
	}
	replica := createReplica(t, svc)
	built := kube.CRDs[replica.Namespace+"/"+replica.Infra.PostgresCluster()]
	if built == nil {
		t.Fatal("no replica cluster was applied")
	}
	params, _, _ := unstructured.NestedStringMap(built.Object, "spec", "postgresql", "parameters")
	return params["max_connections"]
}

// Bug 56: a replica never runs fewer connections than its primary, whatever plan it is built on.
func TestKubernetesReplicaBuild_NeverRunsFewerConnectionsThanItsPrimary(t *testing.T) {
	if got := replicaLimitFor(t, "100"); got != "100" {
		t.Errorf("replica of a primary at 100 runs %s", got)
	}
	// Control: a primary at 60 on a Free plan keeps the replica at the plan's 60.
	if got := replicaLimitFor(t, "60"); got != "60" {
		t.Errorf("replica of a primary at 60 runs %s, want 60", got)
	}
	if got := replicaLimitFor(t, ""); got != "100" {
		t.Errorf("replica of an unreadable primary runs %s, want Postgres's 100", got)
	}
}
