//go:build integration

package service

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1260 on a real MOCO cluster: a table that takes longer to dump than the plan lets a statement run is
// still backed up, the customer's login keeps the limit, and a database that has the old server-wide limit
// is healed with no restart. The limit is lowered so that a small table passes it.
//
//	MOCO_IT_* of TestMOCOFinishedRunsFreeTheirDisks
func TestMOCOBackupOutlastsTheStatementLimit(t *testing.T) {
	kubeconfig := os.Getenv("MOCO_IT_KUBECONFIG")
	if kubeconfig == "" {
		t.Skip("MOCO_IT_KUBECONFIG is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	raw, err := k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: kubeconfig})
	if err != nil {
		t.Fatal(err)
	}
	client := raw.WithProjectAccess(k8s.ProjectAccess{ClusterRole: "cluster-admin", ServiceAccount: "default", Namespace: "default"})
	lab := newMOCOLabNamed(t, client, "mydel2", config.TierConfig{Instances: 1, StorageSize: "2Gi", CPU: "0.5", Memory: "1Gi",
		StatementTimeout: "100ms"})
	primary := k8s.MySQLPodName(lab.inst.Infra, 0)
	lab.sql(ctx, t, lab.namespace, lab.project, "CREATE TABLE app.slow (body VARCHAR(1000))",
		"INSERT INTO app.slow VALUES (HEX(RANDOM_BYTES(500)))")
	for range 18 {
		lab.sql(ctx, t, lab.namespace, lab.project, "INSERT INTO app.slow SELECT body FROM app.slow")
	}
	lab.sql(ctx, t, lab.namespace, lab.project, "CREATE USER 'cust'@'%' IDENTIFIED BY 'cust'", "GRANT ALL ON app.* TO 'cust'@'%'")
	customerLimit := func() string {
		out, err := client.ExecInPod(ctx, lab.namespace, primary, provisioner.MOCOMySQLContainer,
			[]string{"sh", "-c", "mysql -ucust -pcust -h127.0.0.1 -N -e 'SELECT @@SESSION.max_execution_time' 2>/dev/null"})
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}

	if got := customerLimit(); got != "100" {
		t.Fatalf("a new database gives the customer's login %s ms, want 100", got)
	}
	if err := lab.backupOnce(ctx, t); err != nil {
		t.Fatalf("a new database: %v", err)
	}

	lab.sql(ctx, t, lab.namespace, lab.project, "SET GLOBAL init_connect = ''", "SET GLOBAL max_execution_time = 100")
	if err := lab.mysql.HealStatementBudget(ctx, lab.namespace, lab.project); err != nil {
		t.Fatalf("heal: %v", err)
	}
	if got := customerLimit(); got != "100" {
		t.Fatalf("after the heal the customer's login has %s ms, want 100", got)
	}
	if err := lab.backupOnce(ctx, t); err != nil {
		t.Fatalf("a healed database: %v", err)
	}
}
