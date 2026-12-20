package provisioner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// hangingStatements is a primary whose statements never answer: the state a statement is in while it waits for a
// copy's confirmation (it cannot be killed there either: checked on MySQL 8.4.10, KILL leaves the thread waiting).
type hangingStatements struct{ *k8s.MockClient }

func (h hangingStatements) ExecInPodStdin(ctx context.Context, _, _, _ string, _ []string, _ string) (string, error) {
	<-ctx.Done()
	return "", fmt.Errorf("exec: %w", ctx.Err())
}

func TestAStatementThatDoesNotAnswerGivesUpAndSaysItIsUnconfirmed(t *testing.T) {
	mock, _ := primaryTest(t)
	prov := NewMySQLProvisioner(hangingStatements{mock})
	prov.statementTimeout = 50 * time.Millisecond
	primaryAnswers(mock, semiSyncRows("ON", 1, 1), nil)

	started := time.Now()
	err := prov.SetUserPassword(context.Background(), mysqlTestNS, mysqlTestProject, MySQLUserApp, "pw")
	if !errors.Is(err, ErrStatementUnconfirmed) {
		t.Fatalf("err = %v, want ErrStatementUnconfirmed", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("gave up after %s", elapsed)
	}
	if errors.Is(err, ErrCopiesNotReady) || strings.Contains(err.Error(), "pw") {
		t.Errorf("err = %v", err)
	}
}

// The client in the pod ends too, so our own give-up does not leave a mysql process behind in the server's container.
func TestStatementsRunUnderATimeoutInsideThePod(t *testing.T) {
	mock, prov := primaryTest(t)
	primaryAnswers(mock, semiSyncRows("ON", 1, 1), nil)
	if err := prov.SetUserPassword(context.Background(), mysqlTestNS, mysqlTestProject, MySQLUserApp, "pw"); err != nil {
		t.Fatal(err)
	}
	last := mock.ExecCommands[len(mock.ExecCommands)-1]
	if !strings.HasPrefix(last, "timeout ") || !strings.Contains(last, " mysql ") {
		t.Errorf("statement command %q does not run under timeout", last)
	}
}
