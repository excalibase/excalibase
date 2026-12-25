package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	testR2Endpoint         = "https://acct.r2.cloudflarestorage.com"
	testLocalstackEndpoint = "http://localstack.localstack.svc.cluster.local:4566"
	testRestoreNamespace   = "org/dst"
)

func r2Storage() *domain.S3Credentials {
	return &domain.S3Credentials{
		AccessKeyID:     "r2-key",
		SecretAccessKey: "r2-secret",
		Endpoint:        testR2Endpoint,
		Bucket:          "excalibase-backups",
		Region:          "auto",
	}
}

func sourceInstance() *domain.DatabaseInstance {
	return &domain.DatabaseInstance{ProjectID: "src", OrgID: "org", Namespace: "org-src", Status: "ACTIVE", PostgresVersion: "17", StorageSize: "5Gi", Infra: domain.NewInfraNames("src")}
}

func restoredBarmanStore(t *testing.T, mock *k8s.MockClient) map[string]interface{} {
	t.Helper()
	obj, ok := mock.CRDs["org-dst/"+k8s.RecoverySourceObjectStoreName(domain.NewInfraNames("dst"))]
	if !ok {
		t.Fatalf("recovery source store not applied; CRDs=%v", mock.CRDs)
	}
	configuration, _, _ := unstructured.NestedMap(obj.Object, "spec", "configuration")
	return configuration
}

func TestK8sRestoreResolvesStoreFromBackupConfig(t *testing.T) {
	// Env must NOT influence the adapter — the backup config is the only source.
	t.Setenv("R2_ENDPOINT", testLocalstackEndpoint)
	t.Setenv("BACKUP_DEFAULT_ENDPOINT", testLocalstackEndpoint)
	t.Setenv("R2_ACCESS_KEY_ID", "env-key")

	mock := k8s.NewMockClient()
	adapter := newRestoreReadyAdapter(t, mock, &fakeRegistrar{})
	minter := &recordingMinter{}
	adapter.SetBackupCredentials(newTestIssuer(t, minter, newFakeObjectDeleter()))

	resp, err := adapter.Restore(context.Background(), sourceInstance(), domain.RestoreRequest{NewProjectName: "dst", TargetProjectID: "dst"})
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if resp.ProjectID != "dst" || resp.Status != "ACTIVE" {
		t.Errorf("response: %+v", resp)
	}

	if len(minter.parents) == 0 || minter.parents[0].AccessKeyID != "r2-key" || minter.parents[0].Endpoint != testR2Endpoint {
		t.Errorf("credentials must be derived from the backup config, got %+v", minter.parents)
	}
	secret := mock.Secrets["org-dst/"+k8s.RecoverySourceCredentialsSecretName]
	if string(secret["ACCESS_KEY_ID"]) != "tmp-src/cloud/" {
		t.Errorf("the namespace must hold the minted source credential, got %q", secret)
	}

	store := restoredBarmanStore(t, mock)
	if store["endpointURL"] != testR2Endpoint {
		t.Errorf("endpointURL: got %v, want %s", store["endpointURL"], testR2Endpoint)
	}
	if store["destinationPath"] != "s3://excalibase-backups/src" {
		t.Errorf("destinationPath: got %v", store["destinationPath"])
	}
}

func TestK8sRestoreUsesLocalstackOnlyWhenConfigured(t *testing.T) {
	cfg := r2Storage()
	cfg.Endpoint = testLocalstackEndpoint
	mock := k8s.NewMockClient()
	adapter := newRestoreReadyAdapter(t, mock, &fakeRegistrar{})
	adapter.storage = StaticBackupStorage(cfg)

	if _, err := adapter.Restore(context.Background(), sourceInstance(), domain.RestoreRequest{NewProjectName: "dst", TargetProjectID: "dst"}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if store := restoredBarmanStore(t, mock); store["endpointURL"] != testLocalstackEndpoint {
		t.Errorf("explicit localstack endpoint must be honoured, got %v", store["endpointURL"])
	}
}

func TestK8sRestoreFailsWhenStorageNotConfigured(t *testing.T) {
	t.Setenv("R2_ENDPOINT", testR2Endpoint)
	t.Setenv("R2_ACCESS_KEY_ID", "env-key")
	t.Setenv("R2_SECRET_ACCESS_KEY", "env-secret")

	for name, source := range map[string]BackupStorageSource{
		"nil source":   nil,
		"empty source": StaticBackupStorage(nil),
	} {
		t.Run(name, func(t *testing.T) {
			mock := k8s.NewMockClient()
			adapter := NewK8sBackupAdapter(mock, source)
			adapter.SetInstanceStore(emptyInstanceStore(t))
			adapter.SetProjectRegistrar(&fakeRegistrar{})

			_, err := adapter.Restore(context.Background(), sourceInstance(), domain.RestoreRequest{NewProjectName: "dst", TargetProjectID: "dst"})
			if !errors.Is(err, ErrBackupStorageNotConfigured) {
				t.Fatalf("err: got %v, want ErrBackupStorageNotConfigured", err)
			}
			if len(mock.Namespaces) != 0 || len(mock.CRDs) != 0 {
				t.Errorf("nothing must be created without storage config: ns=%v crds=%v", mock.Namespaces, mock.CRDs)
			}
		})
	}
}

// TestK8sRestoreStillProceedsForPlainPostgres pins that an ordinary Postgres
// project is restored without any DocumentDB setup.
func TestK8sRestoreStillProceedsForPlainPostgres(t *testing.T) {
	mock := k8s.NewMockClient()
	adapter := newRestoreReadyAdapter(t, mock, &fakeRegistrar{})

	src := sourceInstance()
	src.DocumentDB = false

	resp, err := adapter.Restore(context.Background(), src, domain.RestoreRequest{NewProjectName: "dst", TargetProjectID: "dst"})
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if resp.ProjectID != "dst" || resp.Status != "ACTIVE" {
		t.Errorf("response: %+v", resp)
	}
	if _, ok := mock.Secrets["org-dst/"+k8s.DocumentDBCredentialSecretName(domain.NewInfraNames("dst"))]; ok {
		t.Error("a plain project must get no gateway credential Secret")
	}
	if len(mock.DocumentDBServices) != 0 {
		t.Errorf("a plain project must get no gateway Service: %v", mock.DocumentDBServices)
	}
}

func TestK8sRestoreCarriesPITRTarget(t *testing.T) {
	mock := k8s.NewMockClient()
	adapter := newRestoreReadyAdapter(t, mock, &fakeRegistrar{})
	// CloudNativePG takes a restore point name only with a backup: the source's one is named for it.
	withSourceBackup(mock, cnpgBackup("only", "src-postgres", "completed", "20261007T120000"))

	_, err := adapter.Restore(context.Background(), sourceInstance(), domain.RestoreRequest{NewProjectName: "dst", TargetProjectID: "dst", TargetName: "before-drop"})
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	obj := mock.CRDs["org-dst/dst-postgres"]
	target, _, _ := unstructured.NestedMap(obj.Object, "spec", "bootstrap", "recovery", "recoveryTarget")
	if target["targetName"] != "before-drop" || target["backupID"] != "20261007T120000" {
		t.Errorf("recoveryTarget: got %v", target)
	}
}

// A physical restore can only start on the major the backup was taken on,
// and only the platform's image carries the allowlisted extensions, so the
// recovery cluster names that image rather than leaving the operator default.
func TestK8sRestorePinsTheSourceMajorsImage(t *testing.T) {
	mock := k8s.NewMockClient()
	adapter := newRestoreReadyAdapter(t, mock, &fakeRegistrar{})
	src := sourceInstance()
	src.PostgresVersion = "16"

	if _, err := adapter.Restore(context.Background(), src, domain.RestoreRequest{NewProjectName: "dst", TargetProjectID: "dst"}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	want, err := config.PostgresImage("16")
	if err != nil {
		t.Fatalf("resolve image: %v", err)
	}
	obj := mock.CRDs["org-dst/dst-postgres"]
	if got, _, _ := unstructured.NestedString(obj.Object, "spec", "imageName"); got != want {
		t.Errorf("imageName: got %q, want %q", got, want)
	}
}

func TestK8sRestoreRefusesAnUnknownSourceMajor(t *testing.T) {
	for _, major := range []string{"", "13"} {
		mock := k8s.NewMockClient()
		adapter := newRestoreReadyAdapter(t, mock, &fakeRegistrar{})
		src := sourceInstance()
		src.PostgresVersion = major

		if _, err := adapter.Restore(context.Background(), src, domain.RestoreRequest{NewProjectName: "dst", TargetProjectID: "dst"}); err == nil {
			t.Errorf("major %q: restore guessed an image", major)
		}
		if len(mock.Namespaces) != 0 || len(mock.CRDs) != 0 {
			t.Errorf("major %q: nothing may be created: ns=%v crds=%v", major, mock.Namespaces, mock.CRDs)
		}
	}
}

// A restored project is a new project with its own public name, and its
// certificate has to carry that name for verify-full to work.
func TestK8sRestoreCertificateNamesTheRestoredProjectsPublicHost(t *testing.T) {
	mock := k8s.NewMockClient()
	adapter := newRestoreReadyAdapter(t, mock, &fakeRegistrar{})
	adapter.SetPublicDomainSuffix("db.example.com")

	if _, err := adapter.Restore(context.Background(), sourceInstance(), domain.RestoreRequest{NewProjectName: "dst", TargetProjectID: "dst"}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	obj := mock.CRDs["org-dst/dst-postgres"]
	names, _, _ := unstructured.NestedStringSlice(obj.Object, "spec", "certificates", "serverAltDNSNames")
	if len(names) != 1 || names[0] != "dst.db.example.com" {
		t.Errorf("serverAltDNSNames: got %v", names)
	}
}

// The copy lives in its own namespace, and provisioning resolves the address from another one: without the namespace
// the name does not resolve and every probe of the restored database failed.
func TestK8sRestoreRegistersAddressesInTheCopysNamespace(t *testing.T) {
	registrar := &fakeRegistrar{}
	adapter := newRestoreReadyAdapter(t, k8s.NewMockClient(), registrar)

	if _, err := adapter.Restore(context.Background(), sourceInstance(), domain.RestoreRequest{NewProjectName: "dst", TargetProjectID: "dst"}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if len(registrar.calls) == 0 {
		t.Fatal("the copy was not registered")
	}
	row := registrar.calls[0]
	names := domain.NewInfraNames("dst")
	if want := names.PostgresService("rw") + ".org-dst.svc.cluster.local"; row.Host != want {
		t.Errorf("Host = %q, want %q", row.Host, want)
	}
	if want := names.PostgresService("r") + ".org-dst.svc.cluster.local"; row.ReadOnlyHost != want {
		t.Errorf("ReadOnlyHost = %q, want %q", row.ReadOnlyHost, want)
	}
}
