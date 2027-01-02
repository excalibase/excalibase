//go:build live

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
)

// EXC-956: the whole read replica flow through the service on a real cluster: create a replica of a running
// primary, write on the primary and read the row on the replica, promote it by hand, and prove what a promoted
// database must have: logins of its own that work, backups scheduled and taken, and rotation that works.
//
//	go test ./internal/service/ -tags=live -run TestLiveReadReplicaFlow -v -count=1 -timeout 45m

// authFailed is what postgres answers a wrong password with. A refusal for any other reason (a restart, a missing
// role, a broken exec) proves nothing about the password.
const authFailed = "password authentication failed"

// podPsqlVerifier proves a password the way a client would, from inside the database's own pod: the platform's
// service address does not resolve outside the cluster. It returns psql's own error.
type podPsqlVerifier struct{ client k8s.KubeClient }

func (v podPsqlVerifier) VerifyRole(ctx context.Context, inst *domain.DatabaseInstance, username, password, _ string) error {
	_, err := v.client.ExecInPod(ctx, inst.Namespace, inst.Infra.PostgresPrimaryPod(), postgresContainer,
		[]string{"env", "PGPASSWORD=" + password, "psql", "-h", "127.0.0.1", "-U", username, "-d", inst.DatabaseName, "-tAc", "SELECT 1"})
	if err != nil {
		return fmt.Errorf("login %s: %w", username, err)
	}
	return nil
}

// replicaFlowTiers sizes the Free plan for one small replica and a second project slot, so the flow fits a
// one-node test cluster.
type replicaFlowTiers struct{}

func (replicaFlowTiers) GetTierConfig(_ context.Context, tier domain.TierType) (config.TierConfig, bool, error) {
	plan, err := config.GetTierConfig(tier)
	if err != nil {
		return config.TierConfig{}, false, err
	}
	plan.MaxReplicas, plan.MaxProjects, plan.StorageSize = 1, 3, "1Gi"
	return plan, true, nil
}

func (replicaFlowTiers) ListTierConfigs(context.Context) (map[domain.TierType]config.TierConfig, error) {
	return nil, errors.New("not used")
}

func (replicaFlowTiers) UpsertTierConfig(context.Context, domain.TierType, config.TierConfig, *int) (int, error) {
	return 0, errors.New("not used")
}

func TestLiveReadReplicaFlow(t *testing.T) {
	lab := startFailureLab(t)
	lab.svc.SetTierStore(replicaFlowTiers{})
	lab.svc.SetFeatures(features.NewStatic())
	lab.svc.SetCredentialVerifier(podPsqlVerifier{client: lab.doc.client})
	lab.svc.UseKubernetesReplicaBuilder()

	sourceID, _ := lab.activeProject(t, "replicaflow")
	source := lab.row(t, sourceID)
	if filed, err := lab.svc.HasReaderLogin(sourceID); err != nil || !filed {
		t.Fatalf("the source has no read-only login (%v): a replica serves reads through it", err)
	}
	replica := replicaFlowStreams(t, lab, source)
	sourceLogins := lab.loginsOf(t, source.ProjectID)
	promoted, err := lab.svc.PromoteReadReplica(lab.ctx, source.ProjectID, replica.ProjectID)
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	if promoted.IsReadReplica() {
		t.Fatalf("the promoted row is still a replica: %s", promoted.Kind)
	}
	promoted.DatabaseName = source.DatabaseName
	t.Run("the promoted database takes writes of its own", func(t *testing.T) { replicaFlowWrites(t, lab, source, promoted) })
	t.Run("the vault logins work and the source's passwords do not", func(t *testing.T) {
		lab.expectLoginsWork(t, promoted, sourceLogins)
	})
	t.Run("backups are scheduled and the first one completes", func(t *testing.T) { lab.expectBackups(t, promoted) })
	t.Run("password rotation works", func(t *testing.T) { lab.expectRotation(t, promoted) })
	t.Run("the platform's roles sign in and Studio's pool opens", func(t *testing.T) { lab.expectPlatformLogins(t, promoted) })
	t.Run("a pause and resume leaves it reachable from outside", func(t *testing.T) { lab.expectPublishedAfterResume(t, promoted) })
}

// loginsOf is every credential record the project has filed, by vault path.
func (lab *failureLab) loginsOf(t *testing.T, projectID string) map[string]map[string]string {
	t.Helper()
	paths, err := lab.vault.Vault.List(vaultCredentialPrefix(projectID))
	if err != nil {
		t.Fatalf("list the logins of %s: %v", projectID, err)
	}
	records := map[string]map[string]string{}
	for _, path := range paths {
		record, err := lab.vault.Vault.Get(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		records[path[strings.LastIndex(path, "/")+1:]] = record
	}
	return records
}

func replicaFlowWrites(t *testing.T, lab *failureLab, source, promoted *domain.DatabaseInstance) {
	if got := lab.sql(t, promoted, "SELECT pg_is_in_recovery()"); got != "f" {
		t.Fatalf("the promoted database is still in recovery: %q", got)
	}
	lab.sql(t, promoted, "INSERT INTO flow VALUES (2)")
	if got := lab.sql(t, promoted, "SELECT count(*) FROM flow"); got != "2" {
		t.Errorf("the promoted database holds %q rows, want 2", got)
	}
	if got := lab.sql(t, source, "SELECT count(*) FROM flow"); got != "1" {
		t.Errorf("a write on the promoted database reached its source: %q rows", got)
	}
}

// expectLoginsWork opens the promoted database with every password filed under it, and with none of the source's.
func (lab *failureLab) expectLoginsWork(t *testing.T, promoted *domain.DatabaseInstance, sourceLogins map[string]map[string]string) {
	t.Helper()
	filed := lab.loginsOf(t, promoted.ProjectID)
	if len(filed) == 0 || filed[roleReader] == nil {
		t.Fatalf("the promoted project files %d logins and no reader: %v", len(filed), flowLoginRoles(filed))
	}
	verifier := podPsqlVerifier{client: lab.doc.client}
	opened := []string{}
	for role, record := range filed {
		if record[recordPasswordKey] == "" || signsByCertificate(record) {
			continue
		}
		opened = append(opened, role)
		if err := verifier.VerifyRole(lab.ctx, promoted, record[recordUsernameKey], record[recordPasswordKey], ""); err != nil {
			t.Errorf("the filed %s login does not open the promoted database: %v", role, err)
		}
		if old := sourceLogins[role][recordPasswordKey]; old != "" && old == record[recordPasswordKey] {
			t.Errorf("the promoted %s login still has the source's password", role)
		} else if old != "" {
			requireAuthRefusal(t, verifier.VerifyRole(lab.ctx, promoted, record[recordUsernameKey], old, ""), "the source's "+role+" password")
		}
	}
	t.Logf("logins proved on the promoted database: %v", opened)
	if len(opened) < 2 || filed[roleReader][recordPasswordKey] == "" {
		t.Errorf("only %v were proved: the owner and the reader at least must be", opened)
	}
}

func signsByCertificate(record map[string]string) bool {
	_, err := tenantcert.FromRecord(record)
	return err == nil
}

func flowLoginRoles(records map[string]map[string]string) []string {
	keys := make([]string, 0, len(records))
	for key := range records {
		keys = append(keys, key)
	}
	return keys
}

func (lab *failureLab) expectBackups(t *testing.T, promoted *domain.DatabaseInstance) {
	t.Helper()
	name := promoted.Infra.ScheduledBackup()
	if _, err := lab.doc.client.GetCRD(lab.ctx, k8s.CNPGScheduledBackupGVR, promoted.Namespace, name); err != nil {
		t.Fatalf("the promoted database has no ScheduledBackup %s: %v", name, err)
	}
	adapter := NewK8sBackupAdapter(lab.doc.client, StaticBackupStorage(lab.backup.store))
	eventuallyLive(t, "the promoted database's first backup", 10*time.Minute, func() bool {
		refs, err := adapter.List(lab.ctx, promoted)
		if err != nil {
			t.Fatalf("list backups: %v", err)
		}
		for _, ref := range refs {
			if ref.Status == backupStatusFailed {
				t.Fatalf("a backup of the promoted database failed: %+v", ref)
			}
			if ref.Status == backupStatusCompleted {
				return true
			}
		}
		return false
	})
}

// expectRotation rotates the promoted project's passwords and shows the new ones open the database and the old do not.
func (lab *failureLab) expectRotation(t *testing.T, promoted *domain.DatabaseInstance) {
	t.Helper()
	before := lab.loginsOf(t, promoted.ProjectID)
	if _, err := lab.svc.RotateCredentials(lab.ctx, promoted.ProjectID); err != nil {
		t.Fatalf("rotate the promoted database's credentials: %v", err)
	}
	after := lab.loginsOf(t, promoted.ProjectID)
	verifier := podPsqlVerifier{client: lab.doc.client}
	rotated := []string{}
	for role, record := range after {
		old := before[role][recordPasswordKey]
		if record[recordPasswordKey] == "" || old == "" || signsByCertificate(record) {
			continue
		}
		if err := verifier.VerifyRole(lab.ctx, promoted, record[recordUsernameKey], record[recordPasswordKey], ""); err != nil {
			t.Errorf("the rotated %s login does not open the database: %v", role, err)
		}
		rotated = append(rotated, role)
		if record[recordPasswordKey] == old {
			t.Errorf("the %s password was not rotated", role)
		} else {
			requireAuthRefusal(t, verifier.VerifyRole(lab.ctx, promoted, record[recordUsernameKey], old, ""), "the "+role+" password from before the rotation")
		}
	}
	t.Logf("logins rotated and proved: %v", rotated)
	if len(rotated) < 2 {
		t.Errorf("only %v were rotated", rotated)
	}
}

func (lab *failureLab) sql(t *testing.T, inst *domain.DatabaseInstance, statement string) string {
	t.Helper()
	out, err := lab.doc.client.ExecInPod(lab.ctx, inst.Namespace, inst.Infra.PostgresPrimaryPod(), postgresContainer,
		[]string{"psql", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", inst.DatabaseName, "-tAc", statement})
	if err != nil {
		t.Fatalf("psql on %s: %v\n%s", inst.ProjectID, err, out)
	}
	return strings.TrimSpace(out)
}

func replicaFlowStreams(t *testing.T, lab *failureLab, source *domain.DatabaseInstance) *domain.DatabaseInstance {
	replica, err := lab.svc.CreateReadReplica(lab.ctx, source.ProjectID, ReplicaRequest{Name: "flow replica"})
	if err != nil {
		t.Fatalf("create the replica: %v", err)
	}
	eventuallyLive(t, "the replica running", 15*time.Minute, func() bool {
		row := lab.row(t, replica.ProjectID)
		if row != nil && row.Status == replicaFailed {
			t.Fatalf("the replica failed to build: %s", row.FailureReason)
		}
		return row != nil && row.Status == string(domain.StatusActive)
	})
	replica = lab.row(t, replica.ProjectID)
	replica.DatabaseName = source.DatabaseName

	lab.sql(t, source, "CREATE TABLE flow(n int PRIMARY KEY); INSERT INTO flow VALUES (1)")
	eventuallyLive(t, "the row on the replica", 3*time.Minute, func() bool {
		out, err := lab.doc.client.ExecInPod(lab.ctx, replica.Namespace, replica.Infra.PostgresPrimaryPod(), postgresContainer,
			[]string{"psql", "-U", "postgres", "-d", source.DatabaseName, "-tAc", "SELECT count(*) FROM flow"})
		return err == nil && strings.TrimSpace(out) == "1"
	})
	if got := lab.sql(t, replica, "SELECT pg_is_in_recovery()"); got != "t" {
		t.Fatalf("the replica is not in recovery: %q", got)
	}
	replicaFlowKeepsItsAuthority(t, lab, source, replica)
	return replica
}

// requireAuthRefusal fails unless the database refused the password for being wrong.
func requireAuthRefusal(t *testing.T, err error, what string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s opens the promoted database", what)
	} else if !strings.Contains(err.Error(), authFailed) {
		t.Errorf("%s was refused, but not as a wrong password: %v", what, err)
	}
}
