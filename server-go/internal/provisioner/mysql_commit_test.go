package provisioner

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// semiSyncRows is what the primary answers the commit probe with: the two
// variables MOCO sets (rpl_semi_sync_master_enabled and _wait_for_slave_count,
// verified on MOCO v0.37.0 with MySQL 8.4.10) and the count of semi-sync
// copies connected now.
func semiSyncRows(enabled string, waitFor, clients int) string {
	return "rpl_semi_sync_master_enabled\t" + enabled + "\n" +
		"rpl_semi_sync_master_wait_for_slave_count\t" + strconv.Itoa(waitFor) + "\n" +
		"Rpl_semi_sync_master_clients\t" + strconv.Itoa(clients) + "\n"
}

func TestCanCommit_ReadsTheSemiSyncState(t *testing.T) {
	cases := []struct {
		name    string
		out     string
		want    bool
		wantErr bool
	}{
		{"one copy, plugin has no variables", "", true, false},
		{"one copy, the answer of an unrelated query", "1\n", true, false},
		{"semi-sync off", semiSyncRows("OFF", 1, 0), true, false},
		{"3 copies, both connected", semiSyncRows("ON", 1, 2), true, false},
		{"3 copies, one down: writes still work", semiSyncRows("ON", 1, 1), true, false},
		{"growing 1 to 3, no copy connected yet", semiSyncRows("ON", 1, 0), false, false},
		{"3 copies, both down", semiSyncRows("ON", 1, 0), false, false},
		{"5 copies need 2, only 1 connected", semiSyncRows("ON", 2, 1), false, false},
		{"5 copies need 2, 2 connected", semiSyncRows("ON", 2, 2), true, false},
		{"enabled but the clients count is missing", "rpl_semi_sync_master_enabled\tON\nrpl_semi_sync_master_wait_for_slave_count\t1\n", false, true},
		{"enabled but a value is not a number", "rpl_semi_sync_master_enabled\tON\nrpl_semi_sync_master_wait_for_slave_count\tx\nRpl_semi_sync_master_clients\t0\n", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := canCommit(tc.out)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("canCommit = %v, %v; want %v, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

// primaryAnswers makes the primary answer the commit probe with out and nothing else.
func primaryAnswers(mock *k8s.MockClient, out string, err error) {
	mock.ExecAnswer = func(cmd []string) (string, error) {
		if strings.Contains(strings.Join(cmd, " "), "Rpl_semi_sync_master_clients") {
			return out, err
		}
		return "", nil
	}
}

func primaryTest(t *testing.T) (*k8s.MockClient, *MySQLProvisioner) {
	t.Helper()
	mock, prov := newMySQLTest(t)
	applyTestCluster(t, mock, mysqlStandard)
	_ = unstructured.SetNestedField(mock.CRDs[mysqlClusterKey].Object, int64(0), "status", "currentPrimaryIndex")
	return mock, prov
}

// Every statement that creates or changes a user, or grants, waits for a copy's
// answer while the primary is short of copies, and holds the lock every new
// login queues behind (MySQL bug 100643). None may be sent then.
func TestUserStatementsAreNotSentWhileTheCopiesFill(t *testing.T) {
	statements := map[string]func(*MySQLProvisioner) error{
		"set one password": func(p *MySQLProvisioner) error {
			return p.SetUserPassword(context.Background(), mysqlTestNS, mysqlTestProject, MySQLUserAuthAdmin, "pw")
		},
		"create the platform users": func(p *MySQLProvisioner) error {
			return p.EnsurePlatformUsers(context.Background(), mysqlTestNS, mysqlTestProject, "app", MySQLPasswords{Admin: "a", App: "b", AuthAdmin: "c", Watcher: "d"})
		},
		"grant the statement digests": func(p *MySQLProvisioner) error {
			return p.GrantQueryStats(context.Background(), mysqlTestNS, mysqlTestProject)
		},
	}
	for name, run := range statements {
		t.Run(name, func(t *testing.T) {
			mock, prov := primaryTest(t)
			primaryAnswers(mock, semiSyncRows("ON", 1, 0), nil)
			err := run(prov)
			if !errors.Is(err, ErrCopiesNotReady) {
				t.Fatalf("err = %v, want ErrCopiesNotReady", err)
			}
			if len(mock.ExecStdin) != 0 {
				t.Fatalf("statements were sent to a primary that cannot commit:\n%v", mock.ExecStdin)
			}
		})
		// Control: the same call, the same pod, only the copies connected.
		t.Run(name+" once a copy is connected", func(t *testing.T) {
			mock, prov := primaryTest(t)
			primaryAnswers(mock, semiSyncRows("ON", 1, 1), nil)
			if err := run(prov); err != nil {
				t.Fatalf("err = %v", err)
			}
			if len(mock.ExecStdin) != 1 {
				t.Fatalf("want the statements sent once, got %d", len(mock.ExecStdin))
			}
		})
	}
}

// A probe that cannot be answered proves nothing either way: nothing is sent,
// and the refusal is not the "copies are being added" answer.
func TestUserStatementsAreNotSentWhenTheProbeFails(t *testing.T) {
	mock, prov := primaryTest(t)
	primaryAnswers(mock, "", errors.New("exec: pod not found"))
	err := prov.SetUserPassword(context.Background(), mysqlTestNS, mysqlTestProject, MySQLUserApp, "pw")
	if err == nil || errors.Is(err, ErrCopiesNotReady) {
		t.Fatalf("err = %v, want a failure that is not ErrCopiesNotReady", err)
	}
	if len(mock.ExecStdin) != 0 {
		t.Fatalf("statements were sent after a failed probe: %v", mock.ExecStdin)
	}
}

func TestPrimaryCanCommit_AsksThePrimaryOverTheSocket(t *testing.T) {
	mock, prov := primaryTest(t)
	primaryAnswers(mock, semiSyncRows("ON", 1, 0), nil)
	ok, err := prov.PrimaryCanCommit(context.Background(), mysqlTestNS, mysqlTestProject)
	if err != nil || ok {
		t.Fatalf("PrimaryCanCommit = %v, %v", ok, err)
	}
	probe := execsMatching(mock, "Rpl_semi_sync_master_clients")
	if len(probe) != 1 || !strings.Contains(probe[0], "moco-admin-my.cnf") {
		t.Fatalf("probe commands %v", probe)
	}
	if !strings.Contains(mock.Calls[len(mock.Calls)-1], "moco-proj-my1-mysql-0") {
		t.Errorf("the probe did not run on the primary pod: %v", mock.Calls[len(mock.Calls)-1])
	}
}

// With the status in the answer a primary that stopped waiting can commit, so the probe has to ask for it.
func TestPrimaryCanCommit_AsksWhetherThePrimaryStillWaits(t *testing.T) {
	mock, prov := primaryTest(t)
	mock.ExecAnswer = func(cmd []string) (string, error) {
		rows := semiSyncRows("ON", 1, 0)
		if strings.Contains(strings.Join(cmd, " "), "'Rpl_semi_sync_master_status'") {
			rows += "Rpl_semi_sync_master_status\tOFF\n"
		}
		return rows, nil
	}
	ok, err := prov.PrimaryCanCommit(context.Background(), mysqlTestNS, mysqlTestProject)
	if err != nil || !ok {
		t.Fatalf("PrimaryCanCommit = %v, %v: a primary that does not wait commits", ok, err)
	}
}
