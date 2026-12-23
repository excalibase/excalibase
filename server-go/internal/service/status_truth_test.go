package service

// A status must not say running or active while the world lacks what the word
// promises: the pod, every copy, the certificate of the address. Each case builds a
// world with one of them missing, runs the operation a customer runs, and reads
// the status they are shown. Each has a control: the same operation in a whole
// world does reach the status, so a refusal for another reason proves nothing.
//
// statusTruthKnown lists the cases that claim too much today. It may only shrink.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var statusTruthKnown = map[string]string{
	"database whose pods are gone":             "AFTER-ROUND:L39 the stored status is returned; no read looks at the cluster",
	"app whose address has no certificate yet": "EXC-1057 the app reads ACTIVE; only the deploy answer says addressReady=false",
}

const (
	truthBuildLimit = 2 * time.Second
	truthProject    = "proj-truth"
	truthNamespace  = "ns-proj-truth"
)

type statusCase struct {
	name string
	// claim runs the operation and returns the status the customer reads;
	// whole says whether the world has everything the word promises.
	claim func(t *testing.T, whole bool) string
}

func TestNoStatusClaimsMoreThanTheWorldHas(t *testing.T) {
	cases := []statusCase{
		{"new database whose pod never becomes ready", createdStatus(domain.Free, 1)},
		{"new database whose third copy never becomes ready", createdStatus(domain.Standard, 3)},
		{"resumed database with no ready instance", resumedStatus},
		{"app whose rollout never converges", deployedStatus},
		{"app whose address has no certificate yet", addressStatus},
		{"database whose pods are gone", readStatusWithoutPods},
	}
	seen := map[string]bool{}
	for _, tc := range cases {
		seen[tc.name] = true
		t.Run(tc.name, tc.judge)
	}
	for name, why := range statusTruthKnown {
		if !seen[name] {
			t.Errorf("statusTruthKnown lists %q, which no case covers", name)
		}
		if !strings.HasPrefix(why, "EXC-") && !strings.HasPrefix(why, "AFTER-ROUND:") {
			t.Errorf("%q needs a ticket or an AFTER-ROUND line, has %q", name, why)
		}
	}
}

func (tc statusCase) judge(t *testing.T) {
	if got := tc.claim(t, true); got != string(domain.StatusActive) {
		t.Fatalf("control: a whole world reads %q, want ACTIVE", got)
	}
	claims := tc.claim(t, false) == string(domain.StatusActive)
	why, known := statusTruthKnown[tc.name]
	if claims && !known {
		t.Errorf("reads ACTIVE although the world lacks what that promises")
	}
	if !claims && known {
		t.Errorf("no longer claims too much: remove it from statusTruthKnown (%s)", why)
	}
}

// createdStatus creates a database whose last copy is ready only in a whole world.
func createdStatus(tier domain.TierType, copies int) func(*testing.T, bool) string {
	return func(t *testing.T, whole bool) string {
		t.Helper()
		store, err := storage.NewFileSystemStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		kube := &worldMissing{MockClient: k8s.NewMockClient()}
		if !whole {
			kube.unreadyPod = fmt.Sprintf("-%d", copies)
		}
		kube.WildcardPodReady = true
		kube.AutoReconcileClusters = true
		kube.WildcardSecret = map[string][]byte{"username": []byte("app"), "password": []byte("x"), "dbname": []byte("app")}
		kube.Capacity = threeRoomyNodes()
		svc := NewProvisioningService(store, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(kube, "")), kube)
		svc.SetOrgStore(testOrgs())
		if err := svc.SetBackupDefaults(&BackupDefaults{AccessKeyID: "k", SecretAccessKey: "s", Endpoint: "https://s3.example.com", Bucket: "b"}); err != nil {
			t.Fatal(err)
		}
		svc.SetBackupCredentials(newTestIssuer(t, &recordingMinter{}, newFakeObjectDeleter()))
		svc.SetVault(newFakeVault())
		setOrgTier(svc, "org", tier)
		svc.buildTimeout = truthBuildLimit
		resp, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
			ProjectName: "truth", OrgID: "org", DBType: domain.PostgreSQL, PostgresVersion: "17", Copies: &copies})
		if err != nil {
			t.Fatalf("provision: %v", err)
		}
		inst, err := store.FindByProjectID(resp.ProjectID)
		if err != nil || inst == nil {
			t.Fatalf("no row for %s: %v (%+v)", resp.ProjectID, err, resp)
		}
		if whole && inst.Status != string(domain.StatusActive) {
			t.Logf("%s %s: %s", inst.CurrentStage, inst.CurrentStep, inst.FailureReason)
		}
		return inst.Status
	}
}

// threeRoomyNodes is the three-server shape a three-copy database needs.
func threeRoomyNodes() k8s.ClusterCapacity {
	capacity := roomyCluster
	capacity.Nodes = nil
	for _, name := range []string{"n1", "n2", "n3"} {
		node := roomyCluster.Nodes[0]
		node.Name = name
		capacity.Nodes = append(capacity.Nodes, node)
	}
	return capacity
}

// worldMissing is the mock cluster with one pod that stays unready.
type worldMissing struct {
	*k8s.MockClient
	unreadyPod string // suffix of the pod's name
}

func (w *worldMissing) IsPodReady(ctx context.Context, namespace, name string) (bool, error) {
	if w.unreadyPod != "" && strings.HasSuffix(name, w.unreadyPod) {
		return false, nil
	}
	return w.MockClient.IsPodReady(ctx, namespace, name)
}

// resumedStatus resumes a paused database; only a whole world reports a ready instance.
func resumedStatus(t *testing.T, whole bool) string {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ready := int64(0)
	if whole {
		ready = 1
	}
	kube := k8s.NewMockClient()
	kube.Capacity = roomyCluster
	cluster := domain.NewInfraNames(truthProject).PostgresCluster()
	kube.CRDs[truthNamespace+"/"+cluster] = &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": cluster, "namespace": truthNamespace},
		"spec":     map[string]any{"instances": int64(1)},
		"status":   map[string]any{"readyInstances": ready},
	}}
	if err := store.Create(&domain.DatabaseInstance{ProjectID: truthProject, OrgID: "org-truth", Namespace: truthNamespace,
		DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Status: string(domain.StatusPaused)}); err != nil {
		t.Fatal(err)
	}
	svc := NewPauseService(PauseServiceConfig{
		Instances: store,
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{
			domain.ModeK8s: impatientPauser{provisioner.NewPostgreSQLProvisioner(kube, "")}},
		Backups: &fakeBackupTrigger{},
	})
	resumeErr := svc.Resume(context.Background(), truthProject)
	if whole && resumeErr != nil {
		t.Fatalf("control resume: %v", resumeErr)
	}
	inst, err := store.FindByProjectID(truthProject)
	if err != nil {
		t.Fatal(err)
	}
	return inst.Status
}

// impatientPauser bounds the real resume wait, which the service detaches from the caller.
type impatientPauser struct {
	*provisioner.PostgreSQLProvisioner
}

func (p impatientPauser) Resume(ctx context.Context, namespace, projectID string) error {
	ctx, cancel := context.WithTimeout(ctx, truthBuildLimit)
	defer cancel()
	return p.PostgreSQLProvisioner.Resume(ctx, namespace, projectID)
}

// deployedStatus deploys an app whose rollout converges only in a whole world.
func deployedStatus(t *testing.T, whole bool) string {
	t.Helper()
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	if !whole {
		kube.AppRolloutErr = map[string]error{rolloutKey(app, testDeployNamespace): fmt.Errorf("%w: never ready", k8s.ErrAppRollout)}
	}
	if _, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1"); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	return recordedAppStatus(t, deploys, app)
}

// addressStatus deploys an app with a public address whose certificate verifies
// only in a whole world, and reads the app as a list or page shows it.
func addressStatus(t *testing.T, whole bool) string {
	t.Helper()
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	kube.HostCerts = map[string]k8s.CertificateState{testDeployNamespace + "/" + app.Name: {Ready: whole}}
	if _, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1"); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	return recordedAppStatus(t, deploys, app)
}

// recordedAppStatus is what the deploy wrote on the app, which every list and page shows.
func recordedAppStatus(t *testing.T, deploys *fakeDeployStore, app *apphost.App) string {
	t.Helper()
	status, ok := deploys.appStatusRecorded(app.ID)
	if !ok {
		return app.Status
	}
	return status
}

// readStatusWithoutPods reads a database stored as ACTIVE, with or without its pods.
func readStatusWithoutPods(t *testing.T, whole bool) string {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(&domain.DatabaseInstance{ProjectID: truthProject, OrgID: "org-truth", Namespace: truthNamespace,
		DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Status: string(domain.StatusActive)}); err != nil {
		t.Fatal(err)
	}
	kube := k8s.NewMockClient()
	kube.WildcardPodReady = whole
	inst, err := NewProvisioningService(store, provisioner.NewFactory(), kube).GetInstance(truthProject)
	if err != nil {
		t.Fatal(err)
	}
	return inst.Status
}
