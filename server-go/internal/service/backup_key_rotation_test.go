package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func newDefaultsService(t *testing.T, reload func() (string, string, bool)) *ProvisioningService {
	t.Helper()
	svc := &ProvisioningService{}
	if err := svc.SetBackupDefaults(&BackupDefaults{
		AccessKeyID: "boot-id", SecretAccessKey: "boot-secret", Endpoint: "https://acct.r2.cloudflarestorage.com", Bucket: "b", KeyReload: reload,
	}); err != nil {
		t.Fatal(err)
	}
	return svc
}

// EXC-1061: a key rotated in the platform's secret reaches the renewer without a restart.
func TestBackupStorageFollowsAKeyRotatedWhileRunning(t *testing.T) {
	current := [2]string{"boot-id", "boot-secret"}
	svc := newDefaultsService(t, func() (string, string, bool) { return current[0], current[1], true })
	if got, _ := svc.BackupStorage(); got.AccessKeyID != "boot-id" {
		t.Fatalf("key %q before the rotation", got.AccessKeyID)
	}
	current = [2]string{"new-id", "new-secret"}
	got, _ := svc.BackupStorage()
	if got.AccessKeyID != "new-id" || got.SecretAccessKey != "new-secret" {
		t.Fatalf("after the rotation: %q / %q", got.AccessKeyID, got.SecretAccessKey)
	}
	req := &domain.ProvisioningRequest{}
	svc.applyBackupDefaults(req, config.TierConfig{BackupEnabled: true})
	if req.Backup == nil || req.Backup.S3.AccessKeyID != "new-id" {
		t.Fatalf("a new project is given the old key: %+v", req.Backup)
	}
}

func TestBackupKeyFromFilesReadsBothValuesAndNeverAnswersHalfAKey(t *testing.T) {
	dir := t.TempDir()
	read := BackupKeyFromDir(dir)
	if _, _, ok := read(); ok {
		t.Fatal("an empty directory is a key")
	}
	write := func(name, value string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("access-key-id", "id\n")
	if _, _, ok := read(); ok {
		t.Fatal("half a key was accepted")
	}
	write("secret-access-key", " secret\n")
	if id, secret, ok := read(); !ok || id != "id" || secret != "secret" {
		t.Fatalf("read %q %q %v", id, secret, ok)
	}
	// Mid-update: the new id is there and the secret is gone: the last whole pair stands.
	write("access-key-id", "id-2")
	if err := os.Remove(filepath.Join(dir, "secret-access-key")); err != nil {
		t.Fatal(err)
	}
	if id, secret, ok := read(); !ok || id != "id" || secret != "secret" {
		t.Fatalf("a half-written update changed the key: %q %q %v", id, secret, ok)
	}
}

// Rotation: the renewer renews every login of the old key at once, and says how many remain, so the
// old key is deleted from Cloudflare only when none does.
func TestRenewalCountsTheLoginsStillOnAnOlderKey(t *testing.T) {
	lab := newRenewalLab(t)
	lab.project(t, "old", "ACTIVE", lab.now.Add(11*time.Hour))
	lab.project(t, "new", "ACTIVE", lab.now.Add(11*time.Hour))
	previous := platformStore()
	previous.SecretAccessKey = "the key before the rotation"
	lab.mock.Secrets["org-old/"+k8s.BackupCredentialsSecretName][k8s.BackupCredentialsIssuedByKey] = []byte(k8s.BackupKeyFingerprint(previous))

	report := lab.renewer.RenewDue(context.Background())
	if report.OnOlderKey != 1 {
		t.Fatalf("report %+v, want one login found on an older key", report)
	}
	if again := lab.renewer.RenewDue(context.Background()); again.OnOlderKey != 0 {
		t.Fatalf("after renewing: %+v, want none left", again)
	}
}

// A Secret updated between the read of the id and the read of the secret must not give the platform an
// old id with a new secret: the pair is read twice and used only when both reads agree.
func TestBackupKeyPairIsNeverReadHalfUpdated(t *testing.T) {
	reads := [][2]string{
		{"id-old", "secret-new"}, // the update lands between the two files
		{"id-new", "secret-new"},
		{"id-new", "secret-new"},
		{"id-new", "secret-new"},
	}
	next := 0
	read := backupKeyFromReader(func(name string) ([]byte, error) {
		pass := next / 2
		next++
		if name == "access-key-id" {
			return []byte(reads[pass][0]), nil
		}
		return []byte(reads[pass][1]), nil
	})
	if id, secret, ok := read(); ok {
		t.Fatalf("a mixed pair was accepted: %q %q", id, secret)
	}
	if id, secret, ok := read(); !ok || id != "id-new" || secret != "secret-new" {
		t.Fatalf("the settled pair: %q %q %v", id, secret, ok)
	}
}
