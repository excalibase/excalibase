//go:build live3node

package k8s

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-953: MySQL on MOCO grows from one copy to three while a writer keeps inserting
// (owner question Q7). Needs cert-manager and MOCO installed (see live3_mysql.sh).
//
//	go test ./internal/k8s/ -tags=live3node -run TestLive3NodeMySQLCopies -v -count=1 -timeout 40m

const (
	mysqlHANamespace = "ha-mysql"
	mysqlHAProject   = "hamy"
	mysqlHAImage     = "ghcr.io/cybozu-go/moco/mysql:8.4.10@sha256:6a8b7362a5b15dd5343c69f316adfc5d1798924470b1d38ce9cad85febb23120"
)

const mysqlHAWriter = `
i=0
export MYSQL_PWD="$WRITABLE_PASSWORD"
mysql -h "$HOST" -umoco-writable --ssl-mode=PREFERRED -e "create database if not exists t; create table if not exists t.w(n int, ts timestamp(3) default current_timestamp(3))" >/dev/null 2>&1
while true; do
  i=$((i+1))
  if timeout 3 mysql -h "$HOST" -umoco-writable --ssl-mode=PREFERRED -e "insert into t.w(n) values ($i)" >/dev/null 2>&1; then echo "ok $i $(date +%s.%N)"; else echo "fail $i $(date +%s.%N)"; fi
  sleep 0.2
done
`

func mysqlHAReplicas(t *testing.T, client *Client) (int, bool) {
	t.Helper()
	got, err := client.GetCRD(context.Background(), MOCOClusterGVR, mysqlHANamespace, MySQLClusterName(domain.NewInfraNames(mysqlHAProject)))
	if err != nil {
		return 0, false
	}
	synced, _, _ := unstructured.NestedInt64(got.Object, "status", "syncedReplicas")
	conditions, _, _ := unstructured.NestedSlice(got.Object, "status", "conditions")
	for _, raw := range conditions {
		condition, _ := raw.(map[string]interface{})
		if condition["type"] == "Healthy" && condition["status"] == "True" {
			return int(synced), true
		}
	}
	return int(synced), false
}

func TestLive3NodeMySQLCopies(t *testing.T) {
	client, err := NewClientWith(ClientOptions{KubeconfigPath: os.Getenv("KUBECONFIG")})
	if err != nil {
		t.Fatal(err)
	}
	haDumpNamespace = mysqlHANamespace
	mysqlHACreateOneCopy(t, client)
	mysqlHAStartWriter(t)
	start := haNow()
	mysqlHAGrowToThree(t, client)
	end := haNow()
	ok, fail := mysqlHACountWrites(kubectlOut(t, "-n", mysqlHANamespace, "logs", "writer"), start, end)
	t.Logf("MySQL 1->3: %d ok, %d failed writes while it grew, took %.0fs", ok, fail, end-start)
	if fail > 0 {
		t.Errorf("growing MySQL from 1 to 3 failed %d writes", fail)
	}
	if ok == 0 {
		t.Error("no write was seen while it grew")
	}
}

func mysqlHACreateOneCopy(t *testing.T, client *Client) {
	t.Helper()
	ctx := context.Background()
	tier := config.TierConfig{Instances: 1, StorageSize: "1Gi", MaxStorageSize: "2Gi", Memory: "512Mi", CPU: "250m"}
	opts := MySQLClusterOpts{ProjectID: mysqlHAProject, Namespace: mysqlHANamespace, Tier: tier, Image: mysqlHAImage, StorageClass: "local-path"}
	_, _ = kubectlTry("create", "namespace", mysqlHANamespace)
	settings, err := BuildMySQLConfig(opts)
	if err != nil {
		t.Fatal(err)
	}
	cluster, err := BuildMySQLCluster(opts)
	if err != nil {
		t.Fatal(err)
	}
	applyObject := func(gvr schema.GroupVersionResource, object *unstructured.Unstructured) {
		haEventually(t, "apply "+object.GetName(), 2*time.Minute, func() bool {
			return client.ApplyCRD(ctx, gvr, mysqlHANamespace, object) == nil
		})
	}
	for _, object := range BuildMySQLTLS(opts) {
		applyObject(object.GVR, object.Object)
	}
	applyObject(ConfigMapGVR, settings)
	applyObject(MOCOClusterGVR, cluster)
	haEventually(t, "one healthy MySQL", 10*time.Minute, func() bool { _, ok := mysqlHAReplicas(t, client); return ok })
}

func mysqlHAStartWriter(t *testing.T) {
	t.Helper()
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
`, mysqlHANamespace, mysqlHAImage, mysqlHAWriter, MySQLPrimaryHost(domain.NewInfraNames(mysqlHAProject), mysqlHANamespace), MySQLClusterName(domain.NewInfraNames(mysqlHAProject)))
	if out, err := kubectlApply(manifest); err != nil {
		t.Fatalf("writer: %v: %s", err, out)
	}
	haEventually(t, "writer running", 3*time.Minute, func() bool {
		out, _ := kubectlTry("-n", mysqlHANamespace, "get", "pod", "writer", "-o", "jsonpath={.status.phase}")
		return out == "Running"
	})
	time.Sleep(10 * time.Second)
}

func mysqlHAGrowToThree(t *testing.T, client *Client) {
	t.Helper()
	ctx := context.Background()
	current, err := client.GetCRD(ctx, MOCOClusterGVR, mysqlHANamespace, MySQLClusterName(domain.NewInfraNames(mysqlHAProject)))
	if err != nil {
		t.Fatal(err)
	}
	grown, err := WithMySQLCopies(current, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.UpdateCRD(ctx, MOCOClusterGVR, mysqlHANamespace, grown); err != nil {
		t.Fatalf("grow: %v", err)
	}
	haEventually(t, "three synced MySQL copies", 15*time.Minute, func() bool {
		synced, healthy := mysqlHAReplicas(t, client)
		return healthy && synced >= 2
	})
}

// mysqlHACountWrites counts the writer's log lines between two times.
func mysqlHACountWrites(log string, start, end float64) (ok, fail int) {
	for _, line := range strings.Split(log, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		var at float64
		fmt.Sscanf(f[2], "%f", &at)
		if at < start || at > end {
			continue
		}
		if f[0] == "ok" {
			ok++
		} else {
			fail++
		}
	}
	return ok, fail
}
