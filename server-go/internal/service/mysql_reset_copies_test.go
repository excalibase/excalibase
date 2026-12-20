package service

import (
	"context"
	"errors"
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// What the primary answers the commit probe with (MOCO's variables, checked on MOCO v0.37.0 with MySQL 8.4.10).
func primaryReports(mock *k8s.MockClient, enabled string, waitFor, clients int) {
	mock.ExecAnswer = func(cmd []string) (string, error) {
		if !strings.Contains(strings.Join(cmd, " "), "Rpl_semi_sync_master_clients") {
			return "", nil
		}
		return "rpl_semi_sync_master_enabled\t" + enabled + "\n" +
			"rpl_semi_sync_master_wait_for_slave_count\t" + strconv.Itoa(waitFor) + "\n" +
			"Rpl_semi_sync_master_clients\t" + strconv.Itoa(clients) + "\n", nil
	}
}

func vaultSnapshot(v *fakeVault) map[string]map[string]string {
	snapshot := make(map[string]map[string]string, len(v.data))
	for path, record := range v.data {
		snapshot[path] = maps.Clone(record)
	}
	return snapshot
}

func sameVault(a, b map[string]map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for path, record := range a {
		if !maps.Equal(record, b[path]) {
			return false
		}
	}
	return true
}

type mysqlResetHarness struct {
	svc      *ProvisioningService
	mock     *k8s.MockClient
	verifier *fakeRoleVerifier
	inst     *domain.DatabaseInstance
}

func newMySQLResetHarness(t *testing.T) *mysqlResetHarness {
	t.Helper()
	svc, store, mock := setupMySQLTest(t)
	verifier := &fakeRoleVerifier{}
	svc.SetCredentialVerifier(verifier)
	inst := provisionMySQL(t, svc, store, "")
	return &mysqlResetHarness{svc: svc, mock: mock, verifier: verifier, inst: inst}
}

// Growing 1 to 3 turns semi-sync on at the primary before the new copies are filled: until one connects, every
// commit waits, and an ALTER USER holds the lock new logins queue behind. The reset must not even start.
func TestResetWhileTheCopiesFillChangesNothing(t *testing.T) {
	h := newMySQLResetHarness(t)
	vault := h.svc.vault.(*fakeVault)
	before, statementsBefore, probesBefore := vaultSnapshot(vault), len(h.mock.ExecStdin), h.verifier.calls
	primaryReports(h.mock, "ON", 1, 0)

	creds, err := h.svc.RotateCredentialsTo(context.Background(), h.inst.ProjectID, "")
	if !errors.Is(err, ErrCopiesNotReady) {
		t.Fatalf("err = %v, want ErrCopiesNotReady", err)
	}
	if creds != nil {
		t.Errorf("a refused reset answered %+v", creds)
	}
	if !sameVault(before, vaultSnapshot(vault)) {
		t.Errorf("the vault changed although nothing was reset (a pending record would send the next retry down the wrong path)")
	}
	if len(h.mock.ExecStdin) != statementsBefore {
		t.Errorf("statements reached the primary: %v", h.mock.ExecStdin[statementsBefore:])
	}
	if h.verifier.calls != probesBefore {
		t.Errorf("the database was logged in to %d times for a reset that was refused", h.verifier.calls-probesBefore)
	}
}

func TestResetWhileTheCopiesFillAlsoRefusesAChosenPassword(t *testing.T) {
	h := newMySQLResetHarness(t)
	before := vaultSnapshot(h.svc.vault.(*fakeVault))
	primaryReports(h.mock, "ON", 1, 0)
	if _, err := h.svc.RotateCredentialsTo(context.Background(), h.inst.ProjectID, chosenOwnerPassword); !errors.Is(err, ErrCopiesNotReady) {
		t.Fatalf("err = %v, want ErrCopiesNotReady", err)
	}
	if !sameVault(before, vaultSnapshot(h.svc.vault.(*fakeVault))) {
		t.Errorf("the vault changed")
	}
}

// Paired controls: the same project, the same call, only the primary's answer differs.
func TestResetStillWorksWhenThePrimaryCanCommit(t *testing.T) {
	cases := map[string]func(*k8s.MockClient){
		"one copy, semi-sync off":        func(m *k8s.MockClient) { primaryReports(m, "OFF", 1, 0) },
		"copies ready":                   func(m *k8s.MockClient) { primaryReports(m, "ON", 1, 2) },
		"3 copies, one of them down":     func(m *k8s.MockClient) { primaryReports(m, "ON", 1, 1) },
		"no semi-sync variables at all":  func(m *k8s.MockClient) {},
		"5 copies, two down, two needed": func(m *k8s.MockClient) { primaryReports(m, "ON", 2, 2) },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			h := newMySQLResetHarness(t)
			setup(h.mock)
			if _, err := h.svc.RotateCredentialsTo(context.Background(), h.inst.ProjectID, ""); err != nil {
				t.Fatalf("reset refused: %v", err)
			}
		})
	}
}

// A probe nobody can answer is no proof the primary commits: nothing is changed, and the customer is not told that
// copies are being added.
func TestResetWhenThePrimaryCannotBeAskedChangesNothing(t *testing.T) {
	h := newMySQLResetHarness(t)
	vault := h.svc.vault.(*fakeVault)
	before := vaultSnapshot(vault)
	statementsBefore := len(h.mock.ExecStdin)
	h.mock.ExecAnswer = func(cmd []string) (string, error) {
		if strings.Contains(strings.Join(cmd, " "), "Rpl_semi_sync_master_clients") {
			return "", errors.New("pod not found")
		}
		return "", nil
	}
	_, err := h.svc.RotateCredentialsTo(context.Background(), h.inst.ProjectID, "")
	if err == nil || errors.Is(err, ErrCopiesNotReady) {
		t.Fatalf("err = %v, want a failure that is not ErrCopiesNotReady", err)
	}
	if !sameVault(before, vaultSnapshot(vault)) || len(h.mock.ExecStdin) != statementsBefore {
		t.Errorf("something changed")
	}
}

// stallingServer is the MySQL provisioner whose first password statement is sent but never seen to end, as one is that
// meets a primary which lost its copies between the check and the statement.
type stallingServer struct {
	*provisioner.MySQLProvisioner
	stalls int
	sent   []string
}

func (s *stallingServer) SetUserPassword(ctx context.Context, namespace, projectID, user, password string) error {
	s.sent = append(s.sent, user+"="+password)
	if s.stalls > 0 {
		s.stalls--
		return provisioner.ErrStatementUnconfirmed
	}
	return s.MySQLProvisioner.SetUserPassword(ctx, namespace, projectID, user, password)
}

// The race: a copy drops after the check. The statement may be waiting on the primary, so the password may be the new
// one or the old one. The new value is on record as pending before anything is sent, nothing else is touched, and the
// next reset finishes with that same value.
func TestAResetThatMeetsAStalledStatementIsFinishedByTheNextOne(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	verifier := &fakeRoleVerifier{}
	svc.SetCredentialVerifier(verifier)
	inst := provisionMySQL(t, svc, store, "")
	server := &stallingServer{MySQLProvisioner: svc.MySQLProvisioner(), stalls: 1}
	svc.factory = provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, ""), server)
	vault := svc.vault.(*fakeVault)
	recorded, _ := vault.Get(vaultCredentialPath(inst.ProjectID, roleAuthAdmin))
	recordedPassword := recorded["password"]
	// While the statement waits nothing logs in: neither the new password nor the recorded one.
	verifier.accept = func(string, string) error { return errors.New("login hangs") }

	primaryReports(mock, "ON", 1, 1)
	if _, err := svc.RotateCredentialsTo(context.Background(), inst.ProjectID, ""); err == nil {
		t.Fatal("a reset whose statement was not confirmed was reported as done")
	}
	pending, err := vault.Get(vaultPendingCredentialPath(inst.ProjectID, roleAuthAdmin))
	if err != nil || pending["state"] != pendingCredentialState || pending["password"] == "" {
		t.Fatalf("no pending record to finish from: %v %v", pending, err)
	}
	if current, _ := vault.Get(vaultCredentialPath(inst.ProjectID, roleAuthAdmin)); current["password"] != recordedPassword {
		t.Fatalf("the recorded password changed before anything was proved")
	}
	for _, role := range []string{roleApp, roleScheduler, roleReader, roleRuntime} {
		if _, filed := vault.data[vaultPendingCredentialPath(inst.ProjectID, role)]; filed {
			t.Errorf("%s was touched after the first role stalled", role)
		}
	}

	// The copies are ready, logins work again, the statement has landed: the retry finishes with the same password.
	verifier.accept = nil
	if _, err := svc.RotateCredentialsTo(context.Background(), inst.ProjectID, ""); err != nil {
		t.Fatalf("the retry did not finish the reset: %v", err)
	}
	finished, _ := vault.Get(vaultCredentialPath(inst.ProjectID, roleAuthAdmin))
	if finished["password"] != pending["password"] {
		t.Errorf("the retry minted a new password instead of finishing the pending one")
	}
	if _, left := vault.data[vaultPendingCredentialPath(inst.ProjectID, roleAuthAdmin)]; left {
		t.Errorf("the pending record was left behind")
	}
}

// The background pass that creates a missing login runs the same statements. While copies fill it sends nothing,
// does not count the project as failed (the next pass retries), and finishes once the primary can commit.
func TestBackgroundLoginReconcileWaitsForTheCopiesInsteadOfFailing(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	inst := provisionMySQL(t, svc, store, "")
	if err := svc.vault.Delete(vaultCredentialPath(inst.ProjectID, roleRuntime)); err != nil {
		t.Fatal(err)
	}
	before := len(mock.ExecStdin)

	primaryReports(mock, "ON", 1, 0)
	report := svc.ReconcileProjectRoles(context.Background())
	if report.Reconciled != 0 || len(report.Failed) != 0 {
		t.Fatalf("report while copies fill = %+v", report)
	}
	if len(mock.ExecStdin) != before {
		t.Fatalf("statements reached a primary that cannot commit: %v", mock.ExecStdin[before:])
	}

	primaryReports(mock, "ON", 1, 2)
	if report := svc.ReconcileProjectRoles(context.Background()); report.Reconciled != 1 || len(report.Failed) != 0 {
		t.Fatalf("report once the copies are ready = %+v", report)
	}
}

// A statement that was sent but not seen to end can still land. Even when the recorded password opens the database at
// this moment, the pending record is not rolled back: the statement may take effect afterwards, and the pending
// record is then the only place that holds the password the database will require.
func TestAStalledStatementNeverRollsBackThePendingRecord(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	verifier := &fakeRoleVerifier{}
	svc.SetCredentialVerifier(verifier)
	inst := provisionMySQL(t, svc, store, "")
	server := &stallingServer{MySQLProvisioner: svc.MySQLProvisioner(), stalls: 1}
	svc.factory = provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, ""), server)
	vault := svc.vault.(*fakeVault)
	recorded, _ := vault.Get(vaultCredentialPath(inst.ProjectID, roleAuthAdmin))
	// Only the recorded password opens the database: the stalled statement has not landed yet.
	verifier.accept = func(username, password string) error {
		if username == roleAuthAdmin && password != recorded["password"] {
			return errors.New("denied")
		}
		return nil
	}
	primaryReports(mock, "ON", 1, 1)

	_, err := svc.RotateCredentialsTo(context.Background(), inst.ProjectID, "")
	if !errors.Is(err, provisioner.ErrStatementUnconfirmed) {
		t.Fatalf("err = %v, want ErrStatementUnconfirmed", err)
	}
	if !strings.Contains(err.Error(), "may or may not have taken effect") {
		t.Errorf("the answer does not say the change may have taken effect: %v", err)
	}
	if _, kept := vault.data[vaultPendingCredentialPath(inst.ProjectID, roleAuthAdmin)]; !kept {
		t.Fatal("the pending record was rolled back although the statement may still land")
	}
}
