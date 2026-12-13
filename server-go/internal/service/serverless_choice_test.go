package service

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// fakeSwitch stands in for the warm pool's leased switch.
type fakeSwitch struct {
	cannotSleep error
	setErr      error
	woken       int
	set         []bool
	asleep      bool
}

func (f *fakeSwitch) CanSleep(*unstructured.Unstructured, string) error { return f.cannotSleep }
func (f *fakeSwitch) Wake(context.Context, *unstructured.Unstructured) error {
	f.woken++
	f.asleep = false
	return nil
}
func (f *fakeSwitch) SetServerless(_ context.Context, _ *unstructured.Unstructured, _ string, on bool) error {
	if f.setErr != nil {
		return f.setErr
	}
	f.set = append(f.set, on)
	return nil
}

func serverlessChoice(v bool) *bool { return &v }

func provisionWith(t *testing.T, tier domain.TierType, offered bool, choice *bool, copies int) (*k8s.MockClient, error) {
	t.Helper()
	svc, _, mock := setupProvisioningTest(t)
	setOrgTier(svc, "org1", tier)
	withHA(svc)
	if offered {
		svc.SetServerlessSwitch(&fakeSwitch{})
	}
	req := copiesRequest("org1", domain.PostgreSQL, &copies)
	req.ServerlessChoice = choice
	_, err := svc.Provision(context.Background(), req)
	return mock, err
}

func createdServerless(t *testing.T, mock *k8s.MockClient) bool {
	t.Helper()
	for _, cluster := range mock.CRDs {
		if cluster.GetKind() == "Cluster" {
			return cluster.GetLabels()[k8s.ServerlessLabel] == "true"
		}
	}
	t.Fatal("no cluster was created")
	return false
}

func TestFreeDatabasesAreServerlessByDefaultWhenOffered(t *testing.T) {
	mock, err := provisionWith(t, domain.Free, true, nil, 1)
	if err != nil || !createdServerless(t, mock) {
		t.Fatalf("free default: err %v", err)
	}
}

func TestFreeFallsBackToAlwaysOnWhenServerlessIsNotOffered(t *testing.T) {
	mock, err := provisionWith(t, domain.Free, false, nil, 1)
	if err != nil || createdServerless(t, mock) {
		t.Fatalf("free without serverless: err %v", err)
	}
}

func TestPaidPlansDefaultToAlwaysOn(t *testing.T) {
	mock, err := provisionWith(t, domain.Standard, true, nil, 1)
	if err != nil || createdServerless(t, mock) {
		t.Fatalf("paid default: err %v", err)
	}
}

func TestAFreeUserMayChooseAlwaysOnAndAPaidUserServerless(t *testing.T) {
	mock, err := provisionWith(t, domain.Free, true, serverlessChoice(false), 1)
	if err != nil || createdServerless(t, mock) {
		t.Fatalf("free chose always-on: err %v", err)
	}
	mock, err = provisionWith(t, domain.Standard, true, serverlessChoice(true), 1)
	if err != nil || !createdServerless(t, mock) {
		t.Fatalf("paid chose serverless: err %v", err)
	}
}

func TestChoosingServerlessIsRefusedWhenNotOffered(t *testing.T) {
	_, err := provisionWith(t, domain.Free, false, serverlessChoice(true), 1)
	if !errors.Is(err, ErrServerlessUnavailable) {
		t.Fatalf("got %v", err)
	}
}

func TestChoosingServerlessIsRefusedForMoreThanOneCopy(t *testing.T) {
	_, err := provisionWith(t, domain.Standard, true, serverlessChoice(true), 2)
	if !errors.Is(err, ErrServerlessOneCopy) {
		t.Fatalf("got %v", err)
	}
}

func TestTheFreeDefaultSkipsADatabaseThatCannotSleep(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	setOrgTier(svc, "org1", domain.Standard)
	withHA(svc)
	svc.SetServerlessSwitch(&fakeSwitch{})
	copies := 2
	req := copiesRequest("org1", domain.PostgreSQL, &copies)
	if _, err := svc.Provision(context.Background(), req); err != nil || createdServerless(t, mock) {
		t.Fatalf("err %v", err)
	}
	svc, _, mock = setupProvisioningTest(t)
	setOrgTier(svc, "org1", domain.Free)
	svc.SetServerlessSwitch(&fakeSwitch{})
	req = copiesRequest("org1", domain.PostgreSQL, nil)
	req.DocumentDB = true
	if _, err := svc.Provision(context.Background(), req); err != nil && !errors.Is(err, ErrServerlessPostgresOnly) {
		t.Logf("document database: %v", err)
	}
	for _, cluster := range mock.CRDs {
		if cluster.GetKind() == "Cluster" && cluster.GetLabels()[k8s.ServerlessLabel] == "true" {
			t.Fatal("a DocumentDB database was made serverless by default")
		}
	}
}

func TestMySQLRefusesServerlessAndNeverDefaultsToIt(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	setOrgTier(svc, "org1", domain.Free)
	svc.SetServerlessSwitch(&fakeSwitch{})
	req := copiesRequest("org1", domain.MySQL, nil)
	req.ServerlessChoice = serverlessChoice(true)
	if err := svc.resolveServerless(&req, domain.Free, 1); !errors.Is(err, ErrServerlessPostgresOnly) {
		t.Fatalf("got %v", err)
	}
	req.ServerlessChoice = nil
	if err := svc.resolveServerless(&req, domain.Free, 1); err != nil || req.Serverless {
		t.Fatalf("mysql default: err %v serverless %v", err, req.Serverless)
	}
}

func switchableProject(t *testing.T, sw *fakeSwitch) *ProvisioningService {
	t.Helper()
	svc, _, _ := setupClusterChangeTest(t)
	svc.SetServerlessSwitch(sw)
	return svc
}

func TestSetServerlessMovesTheProjectThroughTheSwitch(t *testing.T) {
	sw := &fakeSwitch{}
	svc := switchableProject(t, sw)
	if err := svc.SetServerless(context.Background(), testOpsDB, true); err != nil || len(sw.set) != 1 || !sw.set[0] {
		t.Fatalf("err %v, set %v", err, sw.set)
	}
}

func TestSetServerlessIsRefusedWhenNotOffered(t *testing.T) {
	svc, _, _ := setupClusterChangeTest(t)
	for _, on := range []bool{true, false} {
		if err := svc.SetServerless(context.Background(), testOpsDB, on); !errors.Is(err, ErrServerlessUnavailable) {
			t.Fatalf("on=%v: %v", on, err)
		}
	}
}

func TestSetServerlessRefusesADatabaseThePoolCannotKeep(t *testing.T) {
	sw := &fakeSwitch{cannotSleep: errors.New("three copies")}
	svc := switchableProject(t, sw)
	err := svc.SetServerless(context.Background(), testOpsDB, true)
	if !errors.Is(err, ErrServerlessNotPossible) || len(sw.set) != 0 {
		t.Fatalf("err %v, set %v", err, sw.set)
	}
}

func TestSetServerlessOffWakesASleepingDatabaseFirst(t *testing.T) {
	sw := &fakeSwitch{}
	svc, _, mock := setupClusterChangeTest(t)
	svc.SetServerlessSwitch(sw)
	restarted := 0
	svc.restartWatchers = func(context.Context, *domain.DatabaseInstance) error { restarted++; return nil }
	cluster := opsCluster(t, mock)
	cluster.SetLabels(map[string]string{k8s.ServerlessLabel: "true"})
	cluster.SetAnnotations(map[string]string{k8s.FencedInstancesAnnotation: `["*"]`})
	if err := mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, cluster); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetServerless(context.Background(), testOpsDB, false); err != nil {
		t.Fatal(err)
	}
	if sw.woken != 1 || restarted != 1 || len(sw.set) != 1 || sw.set[0] {
		t.Fatalf("woken %d, restarted %d, set %v", sw.woken, restarted, sw.set)
	}
}

func TestSetServerlessOffLeavesAnAwakeDatabaseUnwoken(t *testing.T) {
	sw := &fakeSwitch{}
	svc, _, mock := setupClusterChangeTest(t)
	svc.SetServerlessSwitch(sw)
	cluster := opsCluster(t, mock)
	cluster.SetLabels(map[string]string{k8s.ServerlessLabel: "true"})
	if err := mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, cluster); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetServerless(context.Background(), testOpsDB, false); err != nil || sw.woken != 0 || len(sw.set) != 1 {
		t.Fatalf("err %v, woken %d, set %v", err, sw.woken, sw.set)
	}
}

func TestSetServerlessIsANoOpWhenTheProjectAlreadyHasThatMode(t *testing.T) {
	sw := &fakeSwitch{}
	svc := switchableProject(t, sw)
	if err := svc.SetServerless(context.Background(), testOpsDB, false); err != nil || len(sw.set) != 0 {
		t.Fatalf("err %v, set %v", err, sw.set)
	}
}

func TestSetServerlessIsRefusedOnADatabaseAnotherOperationHolds(t *testing.T) {
	sw := &fakeSwitch{}
	svc := switchableProject(t, sw)
	release, claimed, err := svc.Claim(context.Background(), testOpsDB, OperationCopies)
	if err != nil || !claimed {
		t.Fatal(err)
	}
	defer release()
	if err := svc.SetServerless(context.Background(), testOpsDB, true); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("got %v", err)
	}
}

func TestClusterSettingsSayWhetherServerlessIsOnAndOffered(t *testing.T) {
	sw := &fakeSwitch{}
	svc, _, mock := setupClusterChangeTest(t)
	settings, err := svc.ClusterSettings(context.Background(), testOpsDB)
	if err != nil || settings.Serverless || settings.ServerlessOffered {
		t.Fatalf("not offered: %+v, %v", settings, err)
	}
	svc.SetServerlessSwitch(sw)
	cluster := opsCluster(t, mock)
	cluster.SetLabels(map[string]string{k8s.ServerlessLabel: "true"})
	if err := mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, cluster); err != nil {
		t.Fatal(err)
	}
	settings, err = svc.ClusterSettings(context.Background(), testOpsDB)
	if err != nil || !settings.Serverless || !settings.ServerlessOffered {
		t.Fatalf("offered and on: %+v, %v", settings, err)
	}
	sw.cannotSleep = errors.New("no")
	cluster = opsCluster(t, mock)
	cluster.SetLabels(nil)
	_ = mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, cluster)
	if settings, _ = svc.ClusterSettings(context.Background(), testOpsDB); settings.ServerlessOffered {
		t.Fatal("offered for a database the pool cannot keep")
	}
}

func TestTheFreeDefaultNeverPicksADatabaseThePoolCannotKeep(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	svc.SetServerlessSwitch(&fakeSwitch{})
	two := copiesRequest("org1", domain.PostgreSQL, nil)
	if err := svc.resolveServerless(&two, domain.Free, 2); err != nil || two.Serverless {
		t.Fatalf("two copies: err %v serverless %v", err, two.Serverless)
	}
	one := copiesRequest("org1", domain.PostgreSQL, nil)
	if err := svc.resolveServerless(&one, domain.Free, 1); err != nil || !one.Serverless {
		t.Fatalf("one copy: err %v serverless %v", err, one.Serverless)
	}
}
