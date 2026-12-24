package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-654: a project created before the feature turns statistics on from its
// page; its cluster gains the settings once and keeps its own.
func TestEnableQueryStatsAddsTheSettingsToTheCluster(t *testing.T) {
	svc, _, mock := setupClusterChangeTest(t)
	if err := svc.EnableQueryStats(context.Background(), testOpsDB); err != nil {
		t.Fatal(err)
	}
	cluster := opsCluster(t, mock)
	if !k8s.ClusterHasQueryStats(cluster) {
		t.Fatal("statistics not on")
	}
	if clusterField(t, cluster, "postgresql", "parameters", "work_mem") != "4MB" {
		t.Error("the tenant's settings were lost")
	}
}

// statsPrimary is a cluster whose primary runs what the service sends with run.
type statsPrimary struct {
	*k8s.MockClient
	run roleSQLExecer
}

func (p statsPrimary) ExecInPodStdin(ctx context.Context, _, _, _ string, cmd []string, stdin string) (string, error) {
	return p.run(ctx, cmd, stdin)
}

func reportPrimary(t *testing.T, mock *k8s.MockClient) {
	t.Helper()
	cluster := opsCluster(t, mock)
	if err := unstructured.SetNestedField(cluster.Object, testOpsDBPostgres+"-1", "status", "currentPrimary"); err != nil {
		t.Fatal(err)
	}
	if err := mock.ApplyCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, cluster); err != nil {
		t.Fatal(err)
	}
}

// EXC-1254: dropping the public schema drops the extension, and CloudNativePG
// creates it again only after a restart; the settings alone are not "on".
func TestEnableQueryStatsCreatesADroppedExtensionWithoutARestart(t *testing.T) {
	svc, _, mock := setupClusterChangeTest(t)
	if err := svc.EnableQueryStats(context.Background(), testOpsDB); err != nil {
		t.Fatal(err)
	}
	reportPrimary(t, mock)
	var ran []string
	svc.k8sClient = statsPrimary{MockClient: mock, run: func(_ context.Context, cmd []string, _ string) (string, error) {
		ran = append(ran, strings.Join(cmd, " "))
		return "", nil
	}}
	updates := countCalls(mock, "UpdateCRD:")
	if err := svc.EnableQueryStats(context.Background(), testOpsDB); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(ran, func(c string) bool {
		return strings.Contains(c, "CREATE EXTENSION IF NOT EXISTS pg_stat_statements SCHEMA public")
	}) {
		t.Errorf("the extension was not created: %v", ran)
	}
	if countCalls(mock, "UpdateCRD:") != updates {
		t.Error("the cluster was written again")
	}
}

func TestEnableQueryStatsReportsAFailedExtensionCreate(t *testing.T) {
	svc, _, mock := setupClusterChangeTest(t)
	if err := svc.EnableQueryStats(context.Background(), testOpsDB); err != nil {
		t.Fatal(err)
	}
	reportPrimary(t, mock)
	refused := errors.New("no schema public")
	svc.k8sClient = statsPrimary{MockClient: mock, run: func(context.Context, []string, string) (string, error) {
		return "", refused
	}}
	if err := svc.EnableQueryStats(context.Background(), testOpsDB); !errors.Is(err, refused) {
		t.Errorf("err = %v", err)
	}
}

// Without the schema there is nowhere to put the extension: the answer says what to do.
func TestEnableQueryStatsWithoutAPublicSchemaSaysToCreateIt(t *testing.T) {
	svc, _, mock := setupClusterChangeTest(t)
	if err := svc.EnableQueryStats(context.Background(), testOpsDB); err != nil {
		t.Fatal(err)
	}
	reportPrimary(t, mock)
	svc.k8sClient = statsPrimary{MockClient: mock, run: func(context.Context, []string, string) (string, error) {
		return "", errors.New(`exec: command terminated with exit code 1 (stderr: ERROR:  schema "public" does not exist)`)
	}}
	if err := svc.EnableQueryStats(context.Background(), testOpsDB); !errors.Is(err, ErrQueryStatsNoPublicSchema) {
		t.Errorf("err = %v", err)
	}
}

// A second call does not touch the cluster, so it cannot restart it again.
func TestEnableQueryStatsOnAClusterThatHasThemChangesNothing(t *testing.T) {
	svc, _, mock := setupClusterChangeTest(t)
	if err := svc.EnableQueryStats(context.Background(), testOpsDB); err != nil {
		t.Fatal(err)
	}
	reportPrimary(t, mock)
	updates := countCalls(mock, "UpdateCRD:")
	if err := svc.EnableQueryStats(context.Background(), testOpsDB); err != nil {
		t.Fatal(err)
	}
	if countCalls(mock, "UpdateCRD:") != updates {
		t.Error("the cluster was written again")
	}
}

func countCalls(mock *k8s.MockClient, prefix string) int {
	n := 0
	for _, call := range mock.Calls {
		if strings.HasPrefix(call, prefix) {
			n++
		}
	}
	return n
}

// isDigestGrant: the script is the grant, followed by the line that proves it ran.
func isDigestGrant(stdin string) bool {
	return strings.HasPrefix(stdin, provisioner.MySQLQueryStatsGrantSQL)
}

func TestEnableQueryStatsOnMySQLGrantsTheDigests(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	inst := provisionMySQL(t, svc, store, "")
	before := len(mock.ExecStdin)
	if err := svc.EnableQueryStats(context.Background(), inst.ProjectID); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(mock.ExecStdin[before:], isDigestGrant) {
		t.Errorf("stdin %v", mock.ExecStdin[before:])
	}
}

// A MySQL project created with the feature on can be read from the start.
func TestProvisionMySQLWithQueryStatsGrantsTheDigests(t *testing.T) {
	for _, on := range []bool{false, true} {
		svc, store, mock := setupMySQLTest(t)
		svc.SetQueryStats(on)
		provisionMySQL(t, svc, store, "")
		if got := slices.ContainsFunc(mock.ExecStdin, isDigestGrant); got != on {
			t.Errorf("feature %v: grant ran = %v", on, got)
		}
	}
}

// A copy restored while the feature is on is created like a new project.
func TestK8sRestoreWithQueryStatsTurnsThemOn(t *testing.T) {
	for _, on := range []bool{false, true} {
		mock := k8s.NewMockClient()
		adapter := newRestoreReadyAdapter(t, mock, &fakeRegistrar{})
		adapter.SetQueryStats(on)
		if _, err := adapter.Restore(context.Background(), sourceInstance(), domain.RestoreRequest{NewProjectName: "dst", TargetProjectID: "dst"}); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		if got := k8s.ClusterHasQueryStats(mock.CRDs["org-dst/dst-postgres"]); got != on {
			t.Errorf("feature %v: restored cluster statistics = %v", on, got)
		}
	}
}
