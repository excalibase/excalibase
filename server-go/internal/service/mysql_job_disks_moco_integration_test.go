//go:build integration

package service

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1176 on a real MOCO cluster: a scheduled, a manual, a failed and a
// restore run give their work volumes back after one sweep, and the backup
// list and every status read the same as before it.
//
//	MOCO_IT_KUBECONFIG=... MOCO_IT_S3_CLUSTER=... MOCO_IT_S3_HOST=... \
//	MOCO_IT_S3_KEY=... MOCO_IT_S3_SECRET=... MOCO_IT_BUCKET=... \
//	go test -tags=integration ./internal/service/ -run TestMOCOFinishedRunsFreeTheirDisks -v -timeout 40m
func TestMOCOFinishedRunsFreeTheirDisks(t *testing.T) {
	kubeconfig := os.Getenv("MOCO_IT_KUBECONFIG")
	if kubeconfig == "" {
		t.Skip("MOCO_IT_KUBECONFIG is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Minute)
	defer cancel()
	raw, err := k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: kubeconfig})
	if err != nil {
		t.Fatal(err)
	}
	client := raw.WithProjectAccess(k8s.ProjectAccess{ClusterRole: "cluster-admin", ServiceAccount: "default", Namespace: "default"})
	lab := newMOCOLab(t, client, 1)
	lab.inst.Infra = domain.NewInfraNames(lab.project)
	instances, _ := storage.NewFileSystemStore(t.TempDir())
	if err := instances.Create(lab.inst); err != nil {
		t.Fatal(err)
	}
	sweep := NewMySQLBackupWaitSweep(lab.mysql, instances, NewLeadership(AlwaysLeader{}))

	scheduled := awaitScheduledRun(ctx, t, lab)
	show(t, kubeconfig, lab.namespace, "scheduled run done, BEFORE the sweep")
	if got := workClaims(t, kubeconfig, lab.namespace); len(got) != 1 {
		t.Fatalf("work volumes after the scheduled run = %v", got)
	}
	first := answers(ctx, t, lab, scheduled)
	sweep.Sweep(ctx)
	awaitNoWorkClaims(t, kubeconfig, lab.namespace)
	show(t, kubeconfig, lab.namespace, "scheduled run, AFTER the sweep")
	if after := answers(ctx, t, lab, scheduled); !maps.Equal(first, after) {
		t.Errorf("answers changed:\nbefore %v\nafter  %v", first, after)
	}

	lab.backup(ctx, t)
	failed := failOneRun(ctx, t, lab)
	show(t, kubeconfig, lab.namespace, "manual and failed runs, BEFORE the sweep")
	// The manual run and the failed run's two attempts; the CronJob's history
	// limit of one has already removed the scheduled Job.
	if got := workClaims(t, kubeconfig, lab.namespace); len(got) != 3 {
		t.Fatalf("work volumes before = %v", got)
	}
	before := answers(ctx, t, lab, scheduled, failed)

	sweep.Sweep(ctx)
	awaitNoWorkClaims(t, kubeconfig, lab.namespace)
	// The Job controller must not replace a pod of a finished Job.
	time.Sleep(time.Minute)
	show(t, kubeconfig, lab.namespace, "AFTER the sweep")
	if got := workClaims(t, kubeconfig, lab.namespace); len(got) != 0 {
		t.Errorf("work volumes after = %v", got)
	}
	if after := answers(ctx, t, lab, scheduled, failed); !maps.Equal(before, after) {
		t.Errorf("answers changed:\nbefore %v\nafter  %v", before, after)
	} else {
		t.Logf("answers, the same before and after: %v", after)
	}

	restoreAndSweep(ctx, t, kubeconfig, lab, instances, sweep, scheduled)
}

// awaitScheduledRun puts the schedule two minutes ahead and waits for MOCO's
// CronJob to run it by itself.
func awaitScheduledRun(ctx context.Context, t *testing.T, lab *mocoLab) string {
	t.Helper()
	schedule := fmt.Sprintf("%d * * * *", time.Now().UTC().Add(2*time.Minute).Minute())
	if _, err := lab.mysql.EnsureBackupSchedule(ctx, lab.namespace, lab.project, schedule); err != nil {
		t.Fatal(err)
	}
	var id string
	poller := provisioner.NewPoller(5*time.Second, 8*time.Minute)
	err := poller.WaitUntilReady(ctx, "scheduled run", func(ctx context.Context) (bool, error) {
		refs, err := lab.adapter.List(ctx, lab.inst)
		if err != nil {
			return false, nil
		}
		for _, ref := range refs {
			if ref.Type == backupTypeScheduled && ref.Status == backupStatusCompleted {
				id = ref.ID
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// failOneRun starts a manual run with a wrong store key and waits for it to
// fail, then puts the right key back.
func failOneRun(ctx context.Context, t *testing.T, lab *mocoLab) string {
	t.Helper()
	good := map[string][]byte{"AWS_ACCESS_KEY_ID": []byte(lab.store.AccessKeyID), "AWS_SECRET_ACCESS_KEY": []byte(lab.store.SecretAccessKey),
		"AWS_REGION": []byte(lab.store.Region)}
	bad := maps.Clone(good)
	bad["AWS_SECRET_ACCESS_KEY"] = []byte("not-the-key")
	if err := lab.client.UpdateSecret(ctx, lab.namespace, k8s.MySQLBackupAccessName, bad); err != nil {
		t.Fatal(err)
	}
	ref, err := lab.adapter.TriggerManual(ctx, lab.inst)
	if err != nil {
		t.Fatal(err)
	}
	err = lab.adapter.poller.WaitUntilReady(ctx, "failed run", func(ctx context.Context) (bool, error) {
		status, err := lab.adapter.BackupStatusOf(ctx, lab.inst, ref.ID)
		return err == nil && status == backupStatusFailed, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := lab.client.UpdateSecret(ctx, lab.namespace, k8s.MySQLBackupAccessName, good); err != nil {
		t.Fatal(err)
	}
	return ref.ID
}

// answers is what the platform says about the project's backups.
func answers(ctx context.Context, t *testing.T, lab *mocoLab, ids ...string) map[string]string {
	t.Helper()
	refs, err := lab.adapter.List(ctx, lab.inst)
	if err != nil {
		t.Fatal(err)
	}
	said := map[string]string{}
	for _, ref := range refs {
		said[ref.ID] = strings.Join([]string{ref.Type, ref.Status, ref.StartedAt, ref.Error}, "|")
	}
	for _, id := range ids {
		status, err := lab.adapter.BackupStatusOf(ctx, lab.inst, id)
		if err != nil {
			t.Fatal(err)
		}
		said["status of "+id] = status
	}
	return said
}

func restoreAndSweep(ctx context.Context, t *testing.T, kubeconfig string, lab *mocoLab, instances storage.InstanceStore,
	sweep *MySQLBackupWaitSweep, backupID string) {
	t.Helper()
	backups, _, err := lab.adapter.catalog(ctx, lab.inst)
	if err != nil {
		t.Fatal(err)
	}
	var point time.Time
	for _, backup := range completedMySQLBackups(backups) {
		if backup.ID == backupID {
			point = backup.At
		}
	}
	project := lab.project + "r"
	namespace := "org1-" + project
	t.Cleanup(func() { lab.cleanup(t, namespace) })
	if err := lab.client.CreateProjectNamespace(ctx, namespace, "org1"); err != nil {
		t.Fatal(err)
	}
	lab.writeStaticAccess(t, namespace, k8s.MySQLRestoreSourceAccessName)
	image, _ := config.MySQLImage(config.DefaultMySQLVersion())
	opts := k8s.MySQLClusterOpts{ProjectID: project, Namespace: namespace, Tier: lab.plan, Image: image}
	source := k8s.MySQLRestoreSource{Namespace: lab.namespace, ProjectID: lab.project, Point: point, CredentialsSecret: k8s.MySQLRestoreSourceAccessName}
	job := k8s.MySQLBackupOpts{ProjectID: project, Namespace: namespace, Plan: lab.plan, Disk: lab.plan.StorageSize, Store: lab.mysql.BackupStore(lab.store)}
	if err := lab.mysql.ApplyRestoredCluster(ctx, opts, source, job); err != nil {
		t.Fatal(err)
	}
	if err := lab.mysql.AwaitRestored(ctx, lab.adapter.poller, namespace, project, 1); err != nil {
		t.Fatal(err)
	}
	if err := instances.Create(&domain.DatabaseInstance{ProjectID: project, OrgID: "org1", Namespace: namespace, DBType: domain.MySQL,
		DeploymentMode: domain.ModeK8s, Status: string(domain.StatusActive), Tier: domain.Standard}); err != nil {
		t.Fatal(err)
	}
	show(t, kubeconfig, namespace, "restored, BEFORE the sweep")
	if got := workClaims(t, kubeconfig, namespace); len(got) != 1 {
		t.Fatalf("restore work volumes before = %v", got)
	}
	sweep.Sweep(ctx)
	awaitNoWorkClaims(t, kubeconfig, namespace)
	show(t, kubeconfig, namespace, "restored, AFTER the sweep")
	if err := lab.mysql.AwaitRestored(ctx, lab.adapter.poller, namespace, project, 1); err != nil {
		t.Errorf("the restored cluster after the sweep: %v", err)
	}
}

func kubectl(t *testing.T, kubeconfig string, args ...string) string {
	t.Helper()
	out, err := exec.Command("kubectl", append([]string{"--kubeconfig", kubeconfig}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("kubectl %v: %v: %s", args, err, out)
	}
	return string(out)
}

func show(t *testing.T, kubeconfig, namespace, title string) {
	t.Helper()
	t.Logf("=== %s\n%s", title, kubectl(t, kubeconfig, "-n", namespace, "get", "jobs,pods,pvc"))
}

func workClaims(t *testing.T, kubeconfig, namespace string) []string {
	t.Helper()
	found := []string{}
	for _, name := range strings.Fields(kubectl(t, kubeconfig, "-n", namespace, "get", "pvc", "-o", "jsonpath={.items[*].metadata.name}")) {
		if strings.HasSuffix(name, "-work") {
			found = append(found, name)
		}
	}
	return found
}

func awaitNoWorkClaims(t *testing.T, kubeconfig, namespace string) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Minute); len(workClaims(t, kubeconfig, namespace)) > 0; time.Sleep(3 * time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("work volumes still bound: %v", workClaims(t, kubeconfig, namespace))
		}
	}
}
