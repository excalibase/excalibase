package service

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

var ourOwn = regexp.MustCompile(`node-\d|\d\s?(Mi|Gi|m\b)|\d free|allocatable|few minutes`)

type roomReport struct {
	asked   string
	refused bool
}

func heardRoom(svc *ProvisioningService) *[]roomReport {
	heard := &[]roomReport{}
	svc.OnNoRoom(func(asked string, refused bool) { *heard = append(*heard, roomReport{asked, refused}) })
	return heard
}

// heardOnly says the one report is the words asked, followed by the size it was for.
func heardOnly(heard []roomReport, want roomReport) bool {
	return len(heard) == 1 && heard[0].refused == want.refused && strings.HasPrefix(heard[0].asked, want.asked+" (")
}

func assertAsked(t *testing.T, err error, asked string) {
	t.Helper()
	if err == nil {
		t.Fatal("not refused")
	}
	var refusal *RoomRefusal
	if !errors.As(err, &refusal) || refusal.Error() != domain.NoRoom(asked) {
		t.Fatalf("err = %q, want the refusal of %q", err, asked)
	}
	text := refusal.Error()
	for _, want := range []string{asked, "no room for this size right now", "contact support"} {
		if !strings.Contains(strings.ToLower(text), strings.ToLower(want)) {
			t.Errorf("%q does not say %q", text, want)
		}
	}
	if ourOwn.MatchString(text) || len(text) > 200 {
		t.Errorf("%d characters: %q", len(text), text)
	}
}

// EXC-1376: a new database no server can hold says what was asked for, for each plan.
func TestARefusedNewDatabaseSaysWhatWasAsked(t *testing.T) {
	for tier, asked := range map[domain.TierType]string{
		domain.Free:     "a new database on the free plan",
		domain.Standard: "a new database with 3 copies on the standard plan",
	} {
		svc, _, kube := setupProvisioningTest(t)
		heard := heardRoom(svc)
		kube.Capacity = k8s.ClusterCapacity{AllocatableCPUMilli: 30, AllocatableMemBytes: 1 << 20,
			Nodes: []k8s.NodeCapacity{{Name: "node-0", AllocatableCPUMilli: 10, AllocatableMemBytes: 1 << 18},
				{Name: "node-1", AllocatableCPUMilli: 10, AllocatableMemBytes: 1 << 18},
				{Name: "node-2", AllocatableCPUMilli: 10, AllocatableMemBytes: 1 << 18}}}
		plan := config.TierConfig{Instances: 1, CPU: "1", Memory: "1Gi", StorageSize: "1Gi"}
		if tier == domain.Standard {
			plan.Instances = 3
		}
		req := domain.ProvisioningRequest{DBType: domain.PostgreSQL, PostgresVersion: "17", OrgID: "org1"}

		_, _, err := svc.admitDatabase(context.Background(), &req, tier, plan, "p1")

		assertAsked(t, err, asked)
		if !errors.Is(err, ErrNotEnoughCapacity) {
			t.Errorf("%s: the refusal lost its kind", tier)
		}
		if !heardOnly(*heard, roomReport{asked, true}) {
			t.Errorf("%s: heard %+v", tier, *heard)
		}
	}
}

func TestAnAdmittedDatabaseClosesTheNoRoomReport(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	heard := heardRoom(svc)
	req := domain.ProvisioningRequest{DBType: domain.PostgreSQL, PostgresVersion: "17", OrgID: "org1"}
	plan := config.TierConfig{Instances: 1, CPU: "1", Memory: "1Gi", StorageSize: "1Gi"}

	if _, _, err := svc.admitDatabase(context.Background(), &req, domain.Free, plan, "p1"); err != nil {
		t.Fatal(err)
	}
	if want := (roomReport{"a new database on the free plan", false}); !heardOnly(*heard, want) {
		t.Errorf("heard %+v", *heard)
	}
}

// More copies with no storage, and more copies no server can take.
func TestRefusedCopiesSayWhatWasAsked(t *testing.T) {
	const asked = "3 copies of a database on the standard plan"
	for name, fill := range map[string]func(*ProvisioningService, *k8s.MockClient){
		"no storage left": func(svc *ProvisioningService, m *k8s.MockClient) {
			m.Storage = k8s.StorageAllocation{TenantBytes: 7 * gib}
			svc.SetStorageBudget(budgetOf(m, 10*gib, 80))
		},
		"no server has the disk": func(svc *ProvisioningService, m *k8s.MockClient) {
			withVolumeRoom(svc, m, map[string]int64{"node-0": 500 * gibibyte, "node-1": 0, "node-2": 0})
		},
		"too few servers": func(_ *ProvisioningService, m *k8s.MockClient) { m.Capacity = roomyNodes(2) },
	} {
		t.Run(name, func(t *testing.T) {
			svc, _, mock := setupCopiesTest(t)
			heard := heardRoom(svc)
			fill(svc, mock)

			err := svc.SetCopies(context.Background(), testOpsDB, 3)

			assertAsked(t, err, asked)
			if !heardOnly(*heard, roomReport{asked, true}) {
				t.Errorf("heard %+v", *heard)
			}
			if opsInstances(t, mock) != 1 {
				t.Error("a refusal changed the cluster")
			}
		})
	}
}

func TestAdmittedCopiesCloseTheNoRoomReportAndFewerAskForNoRoom(t *testing.T) {
	svc, _, _ := setupCopiesTest(t)
	heard := heardRoom(svc)
	if err := svc.SetCopies(context.Background(), testOpsDB, 3); err != nil {
		t.Fatal(err)
	}
	if want := (roomReport{"3 copies of a database on the standard plan", false}); !heardOnly(*heard, want) {
		t.Fatalf("heard %+v", *heard)
	}
	if err := svc.SetCopies(context.Background(), testOpsDB, 1); err != nil {
		t.Fatal(err)
	}
	if len(*heard) != 1 {
		t.Errorf("fewer copies reported %+v", *heard)
	}
}

func TestRoomThatCannotBeReadIsNotReportedAsNoRoom(t *testing.T) {
	svc, _, mock := setupCopiesTest(t)
	heard := heardRoom(svc)
	mock.VolumeRoomErr = errors.New("the api is down")
	withVolumeRoom(svc, mock, nil)

	err := svc.SetCopies(context.Background(), testOpsDB, 3)

	var refusal *RoomRefusal
	if err == nil || errors.As(err, &refusal) || len(*heard) != 0 {
		t.Errorf("err = %v, heard %+v", err, *heard)
	}
}

// Room that went between the check and the cluster write fails the accepted database: staff hear of it too.
func TestACreateThatLosesTheRoomIsReported(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	heard := heardRoom(svc)

	svc.handleProvisionFailure(context.Background(), &domain.DatabaseInstance{ProjectID: "p1", Tier: domain.Free},
		domain.ProvisioningRequest{}, &storagebudget.ExceededError{}, provisioner.NewProvisionContext(nil, nil))

	if want := (roomReport{"a new database on the free plan", true}); !heardOnly(*heard, want) {
		t.Errorf("heard %+v", *heard)
	}
}

func TestRefusedMySQLCopiesSayWhatWasAsked(t *testing.T) {
	const asked = "3 copies of a database on the standard plan"
	for name, fill := range map[string]func(*ProvisioningService, *k8s.MockClient){
		"no storage left": func(svc *ProvisioningService, m *k8s.MockClient) {
			m.Storage = k8s.StorageAllocation{TenantBytes: 1 << 50}
			svc.SetStorageBudget(budgetOf(m, 1<<40, 80))
		},
		"too few servers": func(_ *ProvisioningService, m *k8s.MockClient) { m.Capacity = roomyNodes(2) },
	} {
		t.Run(name, func(t *testing.T) {
			svc, _, mock, inst := setupMySQLCopiesTest(t)
			heard := heardRoom(svc)
			fill(svc, mock)

			err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause)

			assertAsked(t, err, asked)
			if !heardOnly(*heard, roomReport{asked, true}) {
				t.Errorf("heard %+v", *heard)
			}
		})
	}
	t.Run("admitted", func(t *testing.T) {
		svc, _, _, inst := setupMySQLCopiesTest(t)
		heard := heardRoom(svc)
		if err := svc.SetCopies(context.Background(), inst.ProjectID, 3, AcceptWritePause); err != nil {
			t.Fatal(err)
		}
		if !heardOnly(*heard, roomReport{asked, false}) {
			t.Errorf("heard %+v", *heard)
		}
	})
}

// Every way a build loses the room at the write reaches staff.
func TestEveryBuildFailureForRoomIsReported(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	for name, fail := range map[string]provisionFailureHandler{"create": svc.handleProvisionFailure,
		"add into the project, and cluster retry": svc.handleAddDatabaseFailure, "add beside another": svc.handleContainerAddFailure} {
		heard := heardRoom(svc)
		pc := provisioner.NewProvisionContext(nil, nil)
		fail(context.Background(), &domain.DatabaseInstance{ProjectID: "p1", Namespace: "org-p", Tier: domain.Free},
			domain.ProvisioningRequest{}, pc.Fail(&storagebudget.ExceededError{}), pc)
		if len(*heard) != 1 || !(*heard)[0].refused {
			t.Errorf("%s: heard %+v", name, *heard)
		}
	}
}

// What an admission reports is what a failure at the write reports, so the one closes the other; and no
// two engines share a report.
func TestAdmissionAndWriteFailureNameTheSameSize(t *testing.T) {
	ctx := context.Background()
	seen := map[string]string{}
	for name, req := range map[string]domain.ProvisioningRequest{
		"postgres":   {DBType: domain.PostgreSQL, PostgresVersion: "17", OrgID: "org1"},
		"mysql":      {DBType: domain.MySQL, OrgID: "org1"},
		"documentdb": {DBType: domain.PostgreSQL, PostgresVersion: "17", OrgID: "org1", DocumentDB: true},
	} {
		svc, _, _ := setupProvisioningTest(t)
		heard := heardRoom(svc)
		tier, err := svc.databaseTier(ctx, &req, domain.Free)
		if err != nil {
			t.Fatal(name, err)
		}
		if err := svc.answerRoom(databaseAsk(domain.Free, req.DBType, req.DocumentDB, tier), nil); err != nil {
			t.Fatal(name, err)
		}
		inst := &domain.DatabaseInstance{ProjectID: "p1", Tier: domain.Free}
		applyDatabaseChoices(inst, req, tier, "17")
		pc := provisioner.NewProvisionContext(nil, nil)
		svc.handleAddDatabaseFailure(ctx, inst, req, pc.Fail(&storagebudget.ExceededError{}), pc)
		if len(*heard) != 2 || (*heard)[0].asked != (*heard)[1].asked {
			t.Fatalf("%s: heard %+v", name, *heard)
		}
		if other, taken := seen[(*heard)[0].asked]; taken {
			t.Errorf("%s and %s share %q", name, other, (*heard)[0].asked)
		}
		seen[(*heard)[0].asked] = name
	}
}

// A big database refused and a small one admitted are not the same ask.
func TestASmallDatabaseDoesNotCloseABigOnesReport(t *testing.T) {
	ask := func(disk string) roomReport {
		svc, store, mock := setupCopiesTest(t)
		seedCluster(t, mock, config.TierConfig{Instances: 1, StorageSize: disk, Memory: "512Mi", CPU: "0.5", StatementTimeout: "15s"}, nil)
		if err := store.UpdateStorageSizeIfStatus(testOpsDB, disk, "ACTIVE"); err != nil {
			t.Fatal(err)
		}
		mock.Storage = k8s.StorageAllocation{TenantBytes: 10 * gib}
		svc.SetStorageBudget(budgetOf(mock, 100*gib, 80))
		heard := heardRoom(svc)
		err := svc.SetCopies(context.Background(), testOpsDB, 3)
		if len(*heard) != 1 {
			t.Fatalf("err %v, heard %+v", err, *heard)
		}
		return (*heard)[0]
	}
	big, small := ask("50Gi"), ask("2Gi")
	if !big.refused || small.refused {
		t.Fatalf("setup: big %+v small %+v", big, small)
	}
	if big.asked == small.asked {
		t.Errorf("both are %q", big.asked)
	}
}
