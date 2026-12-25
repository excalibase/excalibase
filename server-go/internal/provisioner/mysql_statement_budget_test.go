package provisioner

import (
	"context"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1260: an existing database is healed to the same words a new one is created with.
func TestTheHealWritesTheLimitANewDatabaseHas(t *testing.T) {
	want := k8s.MySQLStatementBudget(7)
	prefix := strings.TrimSuffix(want, "7)")
	if !strings.Contains(MySQLStatementBudgetHealSQL, "CONCAT('"+prefix+"', @@GLOBAL.max_execution_time, ')')") {
		t.Fatalf("heal SQL %q does not build %q", MySQLStatementBudgetHealSQL, want)
	}
}

func TestEveryInstanceIsHealed(t *testing.T) {
	mock, prov := primaryTest(t)
	var scripts int
	mock.ExecAnswer = func([]string) (string, error) {
		scripts++
		return dbscript.Done + "\n", nil
	}
	if err := prov.HealStatementBudget(context.Background(), mysqlTestNS, domain.NewInfraNames(mysqlTestProject)); err != nil {
		t.Fatal(err)
	}
	if scripts != mysqlStandard.Instances {
		t.Fatalf("instances healed = %d, want %d", scripts, mysqlStandard.Instances)
	}
}

// The single host's start script runs mysqld through a shell, where the value's parentheses must not be read.
func TestASingleHostStartsWithTheLimitQuoted(t *testing.T) {
	args, err := mysqlServerArgs(mysqlStandard)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(args, " ")
	if !strings.Contains(line, "--init-connect='"+k8s.MySQLStatementBudget(30000)+"'") || strings.Contains(line, "--max-execution-time") {
		t.Fatalf("args = %s", line)
	}
}
