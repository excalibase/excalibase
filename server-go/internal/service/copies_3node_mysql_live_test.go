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
// product while a slow and a fast writer keep inserting. Needs three nodes with cert-manager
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

// A writer prints only what the server confirmed.
const mysqlHAWriter = `
i=0
export MYSQL_PWD="$WRITABLE_PASSWORD"
until mysql -h "$HOST" -umoco-writable -e "create database if not exists t; create table if not exists t.$TABLE(n int primary key)"; do sleep 1; done
while true; do
  i=$((i+1))
  if timeout 10 mysql -h "$HOST" -umoco-writable -e "insert into t.$TABLE(n) values ($i)" >/dev/null 2>&1; then echo "ok $i $(date +%s)"; fi
  sleep "$PAUSE"
done
`

// A slow writer gets stuck as a fast one does, so both are tried.
var mysqlHAWriters = []struct{ name, pause string }{{"slow", "2"}, {"fast", "0.2"}}

func mysqlHAImageInUse() string {
	if override := os.Getenv("MYSQL_HA_IMAGE"); override != "" {
		return override
	}
	return mysqlHAImage
}

func TestLive3NodeMySQLCopies(t *testing.T) {
	client, err := k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: os.Getenv("KUBECONFIG")})
	if err != nil {
		t.Fatal(err)
	}
	svc, inst := mysqlHACreateOneCopy(t, client)
	for _, writer := range mysqlHAWriters {
		mysqlHAStartWriter(t, writer.name, writer.pause)
	}
	start := time.Now().Unix()
	if err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause); err != nil {
		t.Fatalf("grow: %v", err)
	}
	mysqlHATendUntilDone(t, svc, client, inst)
	time.Sleep(20 * time.Second)
	for _, writer := range mysqlHAWriters {
		confirmed, pause := mysqlHAWrites(t, writer.name, start)
		t.Logf("MySQL 1->3, %s writer: %d confirmed writes, longest pause %s", writer.name, len(confirmed), pause)
		if pause > mysqlHALongestPause {
			t.Errorf("%s writes paused %s while the database grew", writer.name, pause)
		}
		mysqlHACheckCopies(t, client, inst, writer.name, confirmed)
	}
	got, err := client.GetCRD(context.Background(), k8s.MOCOClusterGVR, mysqlHANamespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil || k8s.CopiesMarkOf(got) != k8s.CopiesSettled {
		t.Errorf("the mark must be gone: %v", err)
	}
}

func mysqlHACreateOneCopy(t *testing.T, client *k8s.Client) (*ProvisioningService, *domain.DatabaseInstance) {
	t.Helper()
	ctx := context.Background()
	opts := k8s.MySQLClusterOpts{ProjectID: mysqlHAProject, Namespace: mysqlHANamespace, Image: mysqlHAImageInUse(), StorageClass: "local-path",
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

func mysqlHAStartWriter(t *testing.T, name, pause string) {
	t.Helper()
	names := domain.NewInfraNames(mysqlHAProject)
	manifest := fmt.Sprintf(`apiVersion: v1
kind: Pod
metadata: {name: %s, namespace: %s}
spec:
  containers:
  - name: w
    image: %s
    command: ["bash","-c"]
    args: [%q]
    env:
    - {name: TABLE, value: "%s"}
    - {name: PAUSE, value: "%s"}
    - {name: HOST, value: %s}
    - {name: WRITABLE_PASSWORD, valueFrom: {secretKeyRef: {name: moco-%s, key: WRITABLE_PASSWORD}}}
`, name, mysqlHANamespace, mysqlHAImageInUse(), mysqlHAWriter, name, pause, k8s.MySQLPrimaryHost(names, mysqlHANamespace), k8s.MySQLClusterName(names))
	apply := exec.Command("kubectl", "apply", "-f", "-")
	apply.Stdin = strings.NewReader(manifest)
	if out, err := apply.CombinedOutput(); err != nil {
		t.Fatalf("writer: %v: %s", err, out)
	}
	mysqlHAEventually(t, "the writer's first confirmed write", func() bool {
		out, _ := exec.Command("kubectl", "-n", mysqlHANamespace, "logs", name).Output()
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
func mysqlHAWrites(t *testing.T, name string, start int64) ([]string, time.Duration) {
	t.Helper()
	log, err := exec.Command("kubectl", "-n", mysqlHANamespace, "logs", name).Output()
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

// mysqlHAApplyLag is how long a copy has to apply a row it confirmed: semi-sync confirms on receipt.
const mysqlHAApplyLag = 30 * time.Second

// mysqlHARows counts the confirmed rows one copy holds, and says whether it was told to wait for copies.
func mysqlHARows(t *testing.T, client *k8s.Client, pod, table string, confirmed []string) (rows int, wait string) {
	t.Helper()
	statement := "SELECT COUNT(*), @@GLOBAL.rpl_semi_sync_master_wait_no_slave FROM t." + table + " WHERE n IN (" + strings.Join(confirmed, ",") + ")"
	out, err := client.ExecInPod(context.Background(), mysqlHANamespace, pod, "mysqld", []string{"mysql",
		"--defaults-extra-file=" + provisioner.MOCOAdminDefaultsFile, "--batch", "--skip-column-names", "-e", statement})
	if err != nil {
		t.Fatalf("%s: %v", pod, err)
	}
	count, wait, _ := strings.Cut(strings.TrimSpace(out), "\t")
	if rows, err = strconv.Atoi(count); err != nil {
		t.Fatalf("%s answered %q", pod, out)
	}
	return rows, wait
}

// mysqlHACheckCopies wants every confirmed row on every copy, and every copy told to wait for copies.
// It looks at all copies first and logs what each lacked then, so a row that was only late reads
// differently from a row that is lost.
func mysqlHACheckCopies(t *testing.T, client *k8s.Client, inst *domain.DatabaseInstance, table string, confirmed []string) {
	t.Helper()
	start := time.Now()
	var short []string
	for n := range int64(3) {
		pod := k8s.MySQLPodName(inst.Infra, n)
		rows, wait := mysqlHARows(t, client, pod, table, confirmed)
		t.Logf("%s writer, %s: %d of %d confirmed rows missing at the first look, %s in",
			table, pod, len(confirmed)-rows, len(confirmed), time.Since(start).Round(time.Millisecond))
		if wait != "1" {
			t.Errorf("%s was not told to wait for copies again: %q", pod, wait)
		}
		if rows != len(confirmed) {
			short = append(short, pod)
		}
	}
	for _, pod := range short {
		rows, _ := mysqlHARows(t, client, pod, table, confirmed)
		for rows != len(confirmed) && time.Since(start) < mysqlHAApplyLag {
			time.Sleep(200 * time.Millisecond)
			rows, _ = mysqlHARows(t, client, pod, table, confirmed)
		}
		if rows != len(confirmed) {
			t.Errorf("%s writer, %s: LOST: %d confirmed rows still missing after %s", table, pod, len(confirmed)-rows, mysqlHAApplyLag)
			continue
		}
		t.Logf("%s writer, %s: late, not lost: all there %s after the first look began", table, pod, time.Since(start).Round(time.Millisecond))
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
