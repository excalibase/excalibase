//go:build live

package k8s_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/k3s"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/k3smirror"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1108: a safety backup whose work volume no server can hold. A CSI driver
// that reports capacity and has none makes the real scheduler say what a full
// server makes it say; no driver has to run.

const (
	noRoomDriver    = "full.disk.test"
	noRoomClass     = "full"
	noRoomNamespace = "org1-proj1"
)

type liveRecords struct {
	storage.BackupRecordStore
	status map[string]string
}

func (r *liveRecords) Save(_ context.Context, record *domain.BackupRecord) error {
	r.status[record.ID] = record.Status
	return nil
}

func (r *liveRecords) UpdateStatus(_ context.Context, id, status string) error {
	r.status[id] = status
	return nil
}

func startFullDiskCluster(ctx context.Context, t *testing.T) (*k8s.Client, kubernetes.Interface) {
	t.Helper()
	if err := imagepull.EnsureLocal(ctx, testimages.K3S1316); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (*k3s.K3sContainer, error) {
		return k3s.Run(ctx, testimages.K3S1316, k3smirror.Option())
	}, containerstart.Terminate)
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatalf("k3s start: %v", err)
	}
	kubeconfig, err := container.GetKubeConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, kubeconfig, 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	restCfg, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	return client, kubernetes.NewForConfigOrDie(restCfg)
}

func seedFullDisk(ctx context.Context, t *testing.T, client *k8s.Client, cs kubernetes.Interface, names domain.InfraNames) {
	t.Helper()
	yes, no := true, false
	waitForPod := storagev1.VolumeBindingWaitForFirstConsumer
	_, err := cs.StorageV1().CSIDrivers().Create(ctx, &storagev1.CSIDriver{
		ObjectMeta: metav1.ObjectMeta{Name: noRoomDriver},
		Spec:       storagev1.CSIDriverSpec{StorageCapacity: &yes, AttachRequired: &no},
	}, metav1.CreateOptions{})
	if err == nil {
		_, err = cs.StorageV1().StorageClasses().Create(ctx, &storagev1.StorageClass{
			ObjectMeta: metav1.ObjectMeta{Name: noRoomClass}, Provisioner: noRoomDriver, VolumeBindingMode: &waitForPod,
		}, metav1.CreateOptions{})
	}
	if err == nil {
		_, err = cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: noRoomNamespace}}, metav1.CreateOptions{})
	}
	if err != nil {
		t.Fatal(err)
	}
	cron := k8s.MockMOCOBackupCronJob(noRoomNamespace, k8s.MySQLClusterName(names), testimages.K3S1316, "https://s3.example")
	volume := map[string]interface{}{"name": "work", "ephemeral": map[string]interface{}{"volumeClaimTemplate": map[string]interface{}{
		"spec": map[string]interface{}{"accessModes": []interface{}{"ReadWriteOnce"}, "storageClassName": noRoomClass,
			"resources": map[string]interface{}{"requests": map[string]interface{}{"storage": "5Gi"}}}}}}
	if err := unstructured.SetNestedSlice(cron.Object, []interface{}{volume}, "spec", "jobTemplate", "spec", "template", "spec", "volumes"); err != nil {
		t.Fatal(err)
	}
	_ = unstructured.SetNestedField(cron.Object, true, "spec", "suspend")
	if err := client.ApplyCRD(ctx, k8s.ServiceAccountGVR, noRoomNamespace, k8s.BuildMySQLBackupServiceAccount(noRoomNamespace)); err != nil {
		t.Fatal(err)
	}
	if err := client.ApplyCRD(ctx, k8s.CronJobGVR, noRoomNamespace, cron); err != nil {
		t.Fatal(err)
	}
}

// assertNothingLeft waits for the garbage collector: no Job, pod or claim.
func assertNothingLeft(ctx context.Context, t *testing.T, cs kubernetes.Interface) {
	t.Helper()
	var left int
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
		jobs, jobsErr := cs.BatchV1().Jobs(noRoomNamespace).List(ctx, metav1.ListOptions{})
		pods, podsErr := cs.CoreV1().Pods(noRoomNamespace).List(ctx, metav1.ListOptions{})
		claims, claimsErr := cs.CoreV1().PersistentVolumeClaims(noRoomNamespace).List(ctx, metav1.ListOptions{})
		if err := errors.Join(jobsErr, podsErr, claimsErr); err != nil {
			t.Fatal(err)
		}
		if left = len(jobs.Items) + len(pods.Items) + len(claims.Items); left == 0 {
			return
		}
	}
	t.Errorf("%d jobs, pods and claims left behind", left)
}

// Run with: go test ./internal/k8s/ -tags=live -run TestK3sMySQLBackupWithoutDisk -v -timeout 30m
func TestK3sMySQLBackupWithoutDisk(t *testing.T) {
	ctx := context.Background()
	client, cs := startFullDiskCluster(ctx, t)
	names := domain.NewInfraNames("proj1")
	seedFullDisk(ctx, t, client, cs, names)

	records := &liveRecords{status: map[string]string{}}
	adapter := service.NewMySQLBackupAdapter(service.MySQLBackupAdapterConfig{
		Kube: client, MySQL: provisioner.NewMySQLProvisioner(client), Records: records,
	})
	inst := &domain.DatabaseInstance{ProjectID: "proj1", Infra: names, Namespace: noRoomNamespace, DBType: domain.MySQL}

	started := time.Now()
	_, err := adapter.TakeSafetyBackup(ctx, inst)
	took := time.Since(started)
	if !errors.Is(err, service.ErrNoRoomForRestoreBackup) {
		t.Fatalf("after %s: %v, want ErrNoRoomForRestoreBackup", took, err)
	}
	if took < 2*time.Minute || took > 3*time.Minute {
		t.Errorf("took %s, want just over 2 minutes", took)
	}
	t.Logf("refused after %s", took)
	assertNothingLeft(ctx, t, cs)
	for id, status := range records.status {
		if status != "FAILED" {
			t.Errorf("record %s is %s", id, status)
		}
	}

	// A run nobody removes ends by its deadline, and takes its pod with it.
	cron, err := client.GetCRD(ctx, k8s.CronJobGVR, noRoomNamespace, k8s.MySQLBackupCronJobName(names))
	if err != nil {
		t.Fatal(err)
	}
	job, err := k8s.BuildManualMySQLBackupJob(cron, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(k8s.SetJobDeadline(job, 30*time.Second), client.ApplyCRD(ctx, k8s.JobGVR, noRoomNamespace, job)); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(2 * time.Second) {
		live, err := cs.BatchV1().Jobs(noRoomNamespace).Get(ctx, job.GetName(), metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			t.Fatal(err)
		}
		pods, err := cs.CoreV1().Pods(noRoomNamespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(live.Status.Conditions) > 0 && live.Status.Active == 0 && len(pods.Items) == 0 {
			t.Logf("deadline ended the job: %s", live.Status.Conditions[0].Reason)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("still active: %+v", live.Status)
		}
	}
}
