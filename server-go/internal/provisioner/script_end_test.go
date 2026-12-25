package provisioner

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// A half script to list a login's sessions lists none: that is not "it has no sessions".
func TestAnUnfinishedSessionListNeverEndsAsDone(t *testing.T) {
	for name, half := range map[string]string{"the list": "PROCESSLIST WHERE USER", "the kill": "KILL 11"} {
		t.Run(name, func(t *testing.T) {
			query := func(_ context.Context, statements string) (string, error) {
				if strings.Contains(statements, half) {
					return "", nil
				}
				return "11\n" + dbscript.Done + "\n", nil
			}
			if err := endMySQLSessions(context.Background(), query, "someone"); !errors.Is(err, dbscript.ErrUnfinished) {
				t.Fatalf("%v", err)
			}
		})
	}
}

// halfMySQL is a primary whose client got half of each script: exit 0, nothing printed.
type halfMySQL struct{ *k8s.MockClient }

func (halfMySQL) ExecInPodStdin(context.Context, string, string, string, []string, string) (string, error) {
	return "", nil
}

func (halfMySQL) ExecInPod(context.Context, string, string, string, []string) (string, error) {
	return "", nil
}

// An empty answer to "can a write be confirmed" is not yes.
func TestAnEmptyCommitProbeAnswerIsNotYes(t *testing.T) {
	mock, prov := primaryTest(t)
	prov.client = halfMySQL{mock}
	ok, err := prov.PrimaryCanCommit(context.Background(), mysqlTestNS, mysqlTestProject)
	if ok || !errors.Is(err, dbscript.ErrUnfinished) {
		t.Fatalf("%v, %v", ok, err)
	}
}

// Users, passwords and revokes: half of them applied is not done.
func TestUnfinishedMySQLAccountStatementsAreAnError(t *testing.T) {
	mock, prov := primaryTest(t)
	primaryAnswers(mock, "", nil)
	half := halfMySQL{mock}
	prov.client = half
	err := prov.EnsurePlatformUsers(context.Background(), mysqlTestNS, mysqlTestProject, "app", MySQLPasswords{Admin: "a", App: "b", AuthAdmin: "c", Watcher: "d"})
	if err == nil {
		t.Fatal("half a script set the platform users")
	}
}
