package k8s

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func withLimit(plan config.TierConfig, limit int) config.TierConfig {
	plan.MaxConnections = limit
	return plan
}

func sixtyPlan() config.TierConfig   { return withLimit(smallPostgresPlan, 60) }
func hundredPlan() config.TierConfig { return withLimit(largePostgresPlan, 100) }

func wantConnections(t *testing.T, cluster *unstructured.Unstructured, want string) {
	t.Helper()
	if got := clusterParams(t, cluster)["max_connections"]; got != want {
		t.Errorf("max_connections = %q, want %q", got, want)
	}
}

// Bug 56: a new database on the smallest plan allows 60 connections, any other
// plan 100, and a plan that names none keeps Postgres's own 100.
func TestANewClusterTakesItsPlansConnectionLimit(t *testing.T) {
	wantConnections(t, clusterOf(sixtyPlan(), nil), "60")
	wantConnections(t, clusterOf(hundredPlan(), nil), "100")
	wantConnections(t, clusterOf(smallPostgresPlan, nil), "100")
}

// The same builder makes a DocumentDB cluster.
func TestANewDocumentDBClusterOnTheSmallPlanAllows60(t *testing.T) {
	opts := clusterOpts("p1", "org-p1")
	opts.Tier = sixtyPlan()
	opts.DocumentDB = true
	wantConnections(t, BuildPostgreSQLCluster(opts), "60")
}

// A tenant cannot name the limit, in the request or by any other setting.
func TestTheTenantCannotChooseTheConnectionLimit(t *testing.T) {
	wantConnections(t, clusterOf(sixtyPlan(), map[string]string{"max_connections": "500"}), "60")
}

// A restore never starts with fewer connections than its source had (Postgres
// refuses to recover then), and a replica never fewer than its primary.
func TestARestoreAndAReplicaNeverRunFewerConnectionsThanTheirSource(t *testing.T) {
	opts := clusterOpts("p1", "org-p1")
	opts.Tier = sixtyPlan()
	opts.AtLeastConnections = 100
	wantConnections(t, BuildPostgreSQLCluster(opts), "100")

	restored, err := BuildRestoreCluster(restoreOf(opts))
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	wantConnections(t, restored, "100")

	opts.AtLeastConnections = 60
	wantConnections(t, BuildPostgreSQLCluster(opts), "60")
	opts.Tier = hundredPlan()
	wantConnections(t, BuildPostgreSQLCluster(opts), "100")
}

func TestAReplicaOfAPrimaryWith100Has100(t *testing.T) {
	opts := clusterOpts("replica", "org-replica")
	opts.Tier = sixtyPlan()
	opts.AtLeastConnections = 100
	replica, err := BuildReadReplicaCluster(ReadReplicaOpts{
		Cluster: opts, SourceProjectID: "src", SourceNamespace: "org-src", SourceInfra: domain.NewInfraNames("src"),
		StreamingUser: "streamer", PasswordSecret: "pw", CASecret: "ca",
	})
	if err != nil {
		t.Fatalf("replica: %v", err)
	}
	wantConnections(t, replica, "100")
}

// Bug 56, rule 3: nothing a platform upgrade does to a database that exists
// moves its limit, so no restart is asked of a customer who uses more than 60.
func TestAnExistingClusterIsNotMovedToTheNewLimit(t *testing.T) {
	existing := olderCluster(nil)
	wantConnections(t, existing, "100")

	t.Run("the reconcile pass", func(t *testing.T) {
		guarded, _ := WithClusterMemoryGuard(existing)
		wantConnections(t, guarded, "100")
		guarded, _ = WithMemoryGuard(existing, sixtyPlan())
		wantConnections(t, guarded, "100")
	})
	t.Run("a plan change to the same plan", func(t *testing.T) {
		wantConnections(t, WithTier(existing, sixtyPlan(), "5Gi"), "100")
	})
	t.Run("a plan change to a smaller plan", func(t *testing.T) {
		big := clusterOf(hundredPlan(), nil)
		wantConnections(t, WithTier(big, sixtyPlan(), "5Gi"), "100")
	})
	t.Run("a change of the tenant's settings", func(t *testing.T) {
		wantConnections(t, WithTenantParameters(existing, map[string]string{"work_mem": "8MB"}), "100")
	})
	t.Run("adding copies", func(t *testing.T) {
		three := withLimit(smallPostgresPlan, 60)
		three.Instances = 3
		wantConnections(t, WithTierReady(existing, three, "5Gi", 3), "100")
	})
	t.Run("a major upgrade", func(t *testing.T) {
		backed := clusterOpts("p1", "org-p1")
		backed.Tier = smallPostgresPlan
		backed.Backup = &BackupOpts{Bucket: "b", SecretName: "s", Schedule: "0 0 * * *", RetentionDays: 7}
		upgraded := BuildPostgreSQLCluster(backed)
		if err := SetClusterArchive(upgraded, "excalibase/postgresql:18", "store-18", "server-18"); err != nil {
			t.Fatalf("SetClusterArchive: %v", err)
		}
		wantConnections(t, upgraded, "100")
	})
}

// A plan change rolls the pods anyway, so a move to a plan that allows more
// takes the plan's number; a move to one that allows fewer never lowers it.
func TestAPlanChangeMayRaiseTheLimitButNeverLowerIt(t *testing.T) {
	free := clusterOf(sixtyPlan(), nil)
	wantConnections(t, free, "60")
	wantConnections(t, WithTier(free, hundredPlan(), "50Gi"), "100")
	wantConnections(t, WithTier(free, sixtyPlan(), "5Gi"), "60")

	standard := clusterOf(hundredPlan(), nil)
	wantConnections(t, WithTier(standard, sixtyPlan(), "5Gi"), "100")
}

func TestAClusterWithNoLimitOfItsOwnIsTreatedAsPostgresHundred(t *testing.T) {
	bare := clusterOf(sixtyPlan(), nil)
	unstructured.RemoveNestedField(bare.Object, "spec", "postgresql", "parameters", "max_connections")
	if got := ClusterConnectionLimit(bare); got != 100 {
		t.Errorf("limit of a cluster that names none = %d, want 100", got)
	}
	if got := ClusterConnectionLimit(clusterOf(sixtyPlan(), nil)); got != 60 {
		t.Errorf("limit = %d, want 60", got)
	}
}
