//go:build live3node

package service

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-953, EXC-1012: a MySQL database grows from one copy to three through the
// product while a writer keeps inserting. Needs three nodes with cert-manager
// and MOCO installed. MYSQL_HA_IMAGE overrides the image.
//
//	go test ./internal/service/ -tags=live3node -run TestLive3NodeMySQLCopies -v -count=1 -timeout 40m

const (
	mysqlHANamespace = "ha-mysql"
	mysqlHAProject   = "hamy"
	mysqlHAImage     = "ghcr.io/cybozu-go/moco/mysql:8.4.10@sha256:6a8b7362a5b15dd5343c69f316adfc5d1798924470b1d38ce9cad85febb23120"
	// mysqlHALongestPause is above the measured pause of the primary switch and far below a stall.
	mysqlHALongestPause = 40 * time.Second
)

// The writer prints only what the server confirmed.
const mysqlHAWriter = `
i=0
export MYSQL_PWD="$WRITABLE_PASSWORD"
until mysql -h "$HOST" -umoco-writable -e "create database if not exists t; create table if not exists t.w(n int primary key)"; do sleep 1; done
while true; do
  i=$((i+1))
  if timeout 3 mysql -h "$HOST" -umoco-writable -e "insert into t.w(n) values ($i)" >/dev/null 2>&1; then echo "ok $i $(date +%s)"; fi
  sleep 0.2
done
`

func TestLive3NodeMySQLCopies(t *testing.T) {
	client, err := k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: os.Getenv("KUBECONFIG")})
	if err != nil {
		t.Fatal(err)
	}
	svc, inst := mysqlHACreateOneCopy(t, client)
	mysqlHAStartWriter(t)
	start := time.Now().Unix()
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause); err != nil {
		t.Fatalf("grow: %v", err)
	}
	mysqlHATendUntilDone(t, svc, client, inst)
	time.Sleep(20 * time.Second)
	confirmed, pause := mysqlHAWrites(t, start)
	t.Logf("MySQL 1->3: %d confirmed writes, longest pause %s", len(confirmed), pause)
	if pause > mysqlHALongestPause {
		t.Errorf("writes paused %s while the database grew", pause)
	}
	for n := range int64(3) {
		mysqlHACheckCopy(t, client, k8s.MySQLPodName(inst.Infra, n), confirmed)
	}
}

func mysqlHACreateOneCopy(t *testing.T, client *k8s.Client) (*ProvisioningService, *domain.DatabaseInstance) {
	t.Helper()
	ctx := context.Background()
	image := mysqlHAImage
	if override := os.Getenv("MYSQL_HA_IMAGE"); override != "" {
		image = override
	}
	opts := k8s.MySQLClusterOpts{ProjectID: mysqlHAProject, Namespace: mysqlHANamespace, Image: image, StorageClass: "local-path",
		Tier: config.TierConfig{Instances: 1, StorageSize: "1Gi", MaxStorageSize: "2Gi", Memory: "512Mi", CPU: "250m"}}
	_ = exec.Command("kubectl", "create", "namespace", mysqlHANamespace).Run()
	settings, err := k8s.BuildMySQLConfig(opts)
	if err != nil {
		t.Fatal(err)
	}
	cluster, err := k8s.BuildMySQLCluster(opts)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(gvr schema.GroupVersionResource, object *unstructured.Unstructured) {
		mysqlHAEventually(t, "apply "+object.GetName(), func() bool { return client.ApplyCRD(ctx, gvr, mysqlHANamespace, object) == nil })
	}
	for _, object := range k8s.BuildMySQLTLS(opts) {
		apply(object.GVR, object.Object)
	}
	apply(k8s.ConfigMapGVR, settings)
	apply(k8s.MOCOClusterGVR, cluster)
	inst := &domain.DatabaseInstance{ProjectID: mysqlHAProject, OrgID: "org1", DBType: domain.MySQL, Tier: domain.Standard,
		Namespace: mysqlHANamespace, Status: string(domain.StatusActive), Infra: domain.NewInfraNames(mysqlHAProject)}
	mysqlHAEventually(t, "one healthy MySQL", func() bool {
		got, err := client.GetCRD(ctx, k8s.MOCOClusterGVR, mysqlHANamespace, k8s.MySQLClusterName(inst.Infra))
		return err == nil && k8s.MySQLClusterHealthy(got)
	})
	return mysqlHAService(t, client, inst), inst
}

func mysqlHAService(t *testing.T, client *k8s.Client, inst *domain.DatabaseInstance) *ProvisioningService {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
	orgs := fakestore.NewOrgs()
	orgs.AddOrg("org1", domain.Standard)
	svc := NewProvisioningService(store, provisioner.NewFactory(provisioner.NewMySQLProvisioner(client)), client)
	svc.SetOrgStore(orgs)
	return svc
}

func mysqlHAStartWriter(t *testing.T) {
	t.Helper()
	names := domain.NewInfraNames(mysqlHAProject)
	manifest := fmt.Sprintf(`apiVersion: v1
kind: Pod
metadata: {name: writer, namespace: %s}
spec:
  containers:
  - name: w
    image: %s
    command: ["bash","-c"]
    args: [%q]
    env:
    - {name: HOST, value: %s}
    - {name: WRITABLE_PASSWORD, valueFrom: {secretKeyRef: {name: moco-%s, key: WRITABLE_PASSWORD}}}
`, mysqlHANamespace, mysqlHAImage, mysqlHAWriter, k8s.MySQLPrimaryHost(names, mysqlHANamespace), k8s.MySQLClusterName(names))
	apply := exec.Command("kubectl", "apply", "-f", "-")
	apply.Stdin = strings.NewReader(manifest)
	if out, err := apply.CombinedOutput(); err != nil {
		t.Fatalf("writer: %v: %s", err, out)
	}
	mysqlHAEventually(t, "the writer's first confirmed write", func() bool {
		out, _ := exec.Command("kubectl", "-n", mysqlHANamespace, "logs", "writer").Output()
		return strings.Contains(string(out), "ok ")
	})
}

// mysqlHATendUntilDone runs the platform's tick until three copies serve and nothing is left to roll.
func mysqlHATendUntilDone(t *testing.T, svc *ProvisioningService, client *k8s.Client, inst *domain.DatabaseInstance) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(20 * time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(DefaultLateSessionsEvery)
		if err := svc.TendCopiesFilling(ctx, inst); err != nil {
			t.Logf("tick: %v", err)
		}
		got, err := client.GetCRD(ctx, k8s.MOCOClusterGVR, mysqlHANamespace, k8s.MySQLClusterName(inst.Infra))
		if err != nil {
			continue
		}
		synced, _, _ := unstructured.NestedInt64(got.Object, "status", "syncedReplicas")
		if k8s.CopiesMarkOf(got) == k8s.CopiesSettled && synced >= 2 && k8s.MySQLClusterHealthy(got) && k8s.MySQLClusterRolledOut(got) {
			return
		}
	}
	t.Fatal("the database did not reach three copies")
}

// mysqlHAWrites is the rows confirmed, and the longest time between two of them since start.
func mysqlHAWrites(t *testing.T, start int64) ([]string, time.Duration) {
	t.Helper()
	log, err := exec.Command("kubectl", "-n", mysqlHANamespace, "logs", "writer").Output()
	if err != nil {
		t.Fatal(err)
	}
	var confirmed []string
	last, longest := start, int64(0)
	for _, line := range strings.Split(string(log), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != "ok" {
			continue
		}
		at, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			continue
		}
		confirmed = append(confirmed, fields[1])
		if at > start {
			longest, last = max(longest, at-last), at
		}
	}
	// A stall that never ended shows as the time since the last confirmed write.
	longest = max(longest, time.Now().Unix()-last-1)
	return confirmed, time.Duration(longest) * time.Second
}

// mysqlHACheckCopy wants every confirmed row on the copy, and the copy told to wait for copies.
func mysqlHACheckCopy(t *testing.T, client *k8s.Client, pod string, confirmed []string) {
	t.Helper()
	statement := "SELECT COUNT(*), @@GLOBAL.rpl_semi_sync_master_wait_no_slave FROM t.w WHERE n IN (" + strings.Join(confirmed, ",") + ")"
	out, err := client.ExecInPod(context.Background(), mysqlHANamespace, pod, "mysqld", []string{"mysql",
		"--defaults-extra-file=" + provisioner.MOCOAdminDefaultsFile, "--batch", "--skip-column-names", "-e", statement})
	if err != nil {
		t.Fatalf("%s: %v", pod, err)
	}
	if want := fmt.Sprintf("%d\t1", len(confirmed)); strings.TrimSpace(out) != want {
		t.Errorf("%s: rows and wait = %q, want %q", pod, strings.TrimSpace(out), want)
	}
}

func mysqlHAEventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Minute); time.Now().Before(deadline); time.Sleep(3 * time.Second) {
		if done() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}
