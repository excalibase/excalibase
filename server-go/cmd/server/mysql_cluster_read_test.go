package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// EXC-1012: the read of a MySQL project's cluster, through the real router and
// the real MCP server over the real service; only the cluster is simulated.

// copiesRecording adds the copies record the offline store lacks.
type copiesRecording struct{ *fakestore.Instances }

func (s copiesRecording) UpdateCopiesIfStatus(id string, copies int, expected string) error {
	inst := s.Items[id]
	if inst == nil {
		return storage.ErrProjectNotFound
	}
	if inst.Status != expected {
		return storage.ErrProjectStatusChanged
	}
	inst.Copies = &copies
	return nil
}

func (s copiesRecording) FillCopiesIfUnset(id string, copies int) (bool, error) {
	s.Items[id].Copies = &copies
	return true, nil
}

// oneCopyMySQL makes matrixProjectA a running one-copy MySQL database of a
// Standard organization on a simulated three-server cluster.
func oneCopyMySQL(t *testing.T, instances *fakestore.Instances, orgs *fakestore.Orgs) (*service.ProvisioningService, *k8s.MockClient) {
	t.Helper()
	return oneCopyMySQLOn(t, instances, orgs, copiesRecording{instances})
}

// oneCopyMySQLOn is oneCopyMySQL over a store that records more than the read needs.
func oneCopyMySQLOn(t *testing.T, instances *fakestore.Instances, orgs *fakestore.Orgs, store storage.InstanceStore,
	between ...func(*k8s.MockClient) k8s.KubeClient) (*service.ProvisioningService, *k8s.MockClient) {
	t.Helper()
	mock := k8s.NewMockClient()
	mock.ExecAnswer = func(cmd []string) (string, error) {
		if strings.Contains(cmd[len(cmd)-1], "= OFF") {
			return "0\n", nil
		}
		return "1\n", nil
	}
	for i := range 3 {
		mock.Capacity.Nodes = append(mock.Capacity.Nodes, k8s.NodeCapacity{Name: fmt.Sprintf("n%d", i), AllocatableCPUMilli: 8000, AllocatableMemBytes: 32 << 30})
	}
	orgs.AddOrg(matrixOrgA, domain.Standard)
	var kube k8s.KubeClient = mock
	for _, wrap := range between {
		kube = wrap(mock)
	}
	svc := service.NewProvisioningService(store, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(kube, ""), provisioner.NewMySQLProvisioner(kube)), kube)
	svc.SetOrgStore(orgs)
	svc.SetFeatures(features.NewStatic())
	svc.SetBackgroundRunner(func(func()) {})

	one := 1
	namespace := "ns-mysql"
	instances.Items[matrixProjectA] = &domain.DatabaseInstance{ProjectID: matrixProjectA, OrgID: matrixOrgA, DBType: domain.MySQL, Tier: domain.Standard,
		Namespace: namespace, Status: "ACTIVE", MySQLVersion: config.DefaultMySQLVersion(), Copies: &one, Infra: domain.NewInfraNames(matrixProjectA)}
	image, err := config.MySQLImage(config.DefaultMySQLVersion())
	if err != nil {
		t.Fatal(err)
	}
	cluster, err := k8s.BuildMySQLCluster(k8s.MySQLClusterOpts{ProjectID: matrixProjectA, Namespace: namespace, Image: image,
		Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := mock.ApplyCRD(context.Background(), k8s.MOCOClusterGVR, namespace, cluster); err != nil {
		t.Fatal(err)
	}
	return svc, mock
}

func mysqlReplicas(mock *k8s.MockClient) int64 {
	cluster := mock.CRDs["ns-mysql/"+k8s.MySQLClusterName(domain.NewInfraNames(matrixProjectA))]
	replicas, _, _ := unstructured.NestedInt64(cluster.Object, "spec", "replicas")
	return replicas
}

func TestMySQLClusterRead_AnswersThroughTheRealRouter(t *testing.T) {
	var mock *k8s.MockClient
	server, _ := mcpServerTweaked(t, features.NewStatic(features.All()...), func(deps *handlerDeps, instances *fakestore.Instances, orgs *fakestore.Orgs) {
		var svc *service.ProvisioningService
		svc, mock = oneCopyMySQL(t, instances, orgs)
		deps.provHandler = handler.NewProvisioningHandler(svc, orgs)
	})
	read := func(token, project string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, server.URL+"/api/provision/"+project+"/cluster", nil)
		req.RequestURI = ""
		req.Header.Set("Authorization", "Bearer "+testutil.FixtureToken(token))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		var body map[string]any
		_ = json.NewDecoder(res.Body).Decode(&body)
		return res.StatusCode, body
	}

	code, got := read(mcpViewPAT, matrixProjectA)
	if code != http.StatusOK {
		t.Fatalf("a viewer reading a MySQL database: %d %v", code, got)
	}
	want := map[string]any{"instances": 1.0, "maxCopies": 3.0, "growRestartsPrimary": true, "copiesFilling": false,
		"storageSize": "5Gi", "cpu": "0.5", "memory": "1Gi", "serverless": false, "serverlessOffered": false,
		"storageUsedBytes": nil, "canChange": false, "parameters": map[string]any{}, "tunableParameters": []any{}}
	for field, value := range want {
		if fmt.Sprint(got[field]) != fmt.Sprint(value) {
			t.Errorf("%s = %v, want %v", field, got[field], value)
		}
	}
	if code, got := read(mcpViewPAT, matrixProjectB); code != http.StatusNotFound {
		t.Errorf("another organization's project: %d %v", code, got)
	}
	if mysqlReplicas(mock) != 1 {
		t.Error("a read changed the cluster")
	}
}

func TestMySQLCopiesOverMCP_AskFirstThenGrow(t *testing.T) {
	var mock *k8s.MockClient
	server, _ := mcpServerTweaked(t, features.NewStatic(features.All()...), func(deps *handlerDeps, instances *fakestore.Instances, orgs *fakestore.Orgs) {
		var svc *service.ProvisioningService
		svc, mock = oneCopyMySQL(t, instances, orgs)
		orgs.AddMember(matrixOrgA, matrixDevID, domain.OrgRoleAdmin)
		deps.provHandler = handler.NewProvisioningHandler(svc, orgs)
	})
	admin, err := mcpConnect(t, server.URL+"/mcp", mcpDevPAT)
	if err != nil {
		t.Fatal(err)
	}
	// The tool that reads the database must not tell an agent that MySQL is refused.
	listed, err := admin.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, offered := range listed.Tools {
		if offered.Name == "get_database_info" && strings.Contains(offered.Description, "a MySQL project") {
			t.Errorf("get_database_info still says MySQL is refused: %s", offered.Description)
		}
	}
	args := map[string]any{"project_id": matrixProjectA, "copies": 3}
	first := mcpCall(t, admin, "set_database_copies", args)
	asked, _ := first.StructuredContent.(map[string]any)
	token, _ := asked["confirmationToken"].(string)
	if first.IsError || token == "" || mysqlReplicas(mock) != 1 {
		t.Fatalf("the first call must ask and change nothing: %s (replicas %d)", mcpText(first), mysqlReplicas(mock))
	}
	args["confirmation_token"] = token
	second := mcpCall(t, admin, "set_database_copies", args)
	grown, _ := second.StructuredContent.(map[string]any)
	if second.IsError || mysqlReplicas(mock) != 3 || grown["copiesFilling"] != true {
		t.Fatalf("the confirmed call must grow: %s (replicas %d)", mcpText(second), mysqlReplicas(mock))
	}
	info := mcpCall(t, admin, "get_database_info", map[string]any{"project_id": matrixProjectA})
	seen, _ := info.StructuredContent.(map[string]any)
	if info.IsError || seen["copiesFilling"] != true || seen["instances"] != 3.0 || seen["maxCopies"] != 3.0 {
		t.Errorf("get_database_info: %s", mcpText(info))
	}
	// MySQL never goes back down: the answer is that, not a request for consent to remove copies.
	down := mcpCall(t, admin, "set_database_copies", map[string]any{"project_id": matrixProjectA, "copies": 1})
	if !down.IsError || strings.Contains(mcpText(down), "accept_removing_copies") || mysqlReplicas(mock) != 3 {
		t.Errorf("lowering a MySQL database: %s (replicas %d)", mcpText(down), mysqlReplicas(mock))
	}
}
