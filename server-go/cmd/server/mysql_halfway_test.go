package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// EXC-1244: a MySQL plan move or disk growth that stops halfway ends all done or with nothing changed,
// and where it cannot, the next try ends it.

// faultyKube is the simulated cluster with faults at the two writes a move makes after its checks.
type faultyKube struct {
	*k8s.MockClient
	// clusterWrite stands in for a write of the MySQLCluster; write is the real one.
	clusterWrite func(write func() error) error
	// clusterRead, when it answers an error, is what reading the MySQLCluster says.
	clusterRead func() error
	// backupRead stands in the way of the step after the cluster write.
	backupRead func(context.Context) error
	// settingsList and settingsDelete stand in the way of removing old settings.
	settingsList, settingsDelete func() error
}

func (f *faultyKube) ListCRDs(ctx context.Context, gvr schema.GroupVersionResource, namespace string) ([]*unstructured.Unstructured, error) {
	if gvr == k8s.ConfigMapGVR && f.settingsList != nil {
		if err := f.settingsList(); err != nil {
			return nil, err
		}
	}
	return f.MockClient.ListCRDs(ctx, gvr, namespace)
}

func (f *faultyKube) DeleteCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) error {
	if gvr == k8s.ConfigMapGVR && f.settingsDelete != nil {
		if err := f.settingsDelete(); err != nil {
			return err
		}
	}
	return f.MockClient.DeleteCRD(ctx, gvr, namespace, name)
}

func (f *faultyKube) UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) error {
	write := func() error { return f.MockClient.UpdateCRD(ctx, gvr, namespace, obj) }
	if gvr == k8s.MOCOClusterGVR && f.clusterWrite != nil {
		return f.clusterWrite(write)
	}
	return write()
}

func (f *faultyKube) GetCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
	if gvr == k8s.MOCOClusterGVR && f.clusterRead != nil {
		if err := f.clusterRead(); err != nil {
			return nil, err
		}
	}
	if gvr == k8s.MOCOBackupPolicyGVR && f.backupRead != nil {
		if err := f.backupRead(ctx); err != nil {
			return nil, err
		}
	}
	return f.MockClient.GetCRD(ctx, gvr, namespace, name)
}

// faultyRecords is the project store with faults at the writes of a move or growth.
type faultyRecords struct {
	diskRecording
	plan, disk func() error
}

func (s *faultyRecords) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	if s.plan != nil {
		if err := s.plan(); err != nil {
			return err
		}
	}
	return s.diskRecording.UpdateIfStatus(inst, expected)
}

func (s *faultyRecords) UpdateStorageSizeIfStatus(id, size, expected string) error {
	if s.disk != nil {
		if err := s.disk(); err != nil {
			return err
		}
	}
	return s.diskRecording.UpdateStorageSizeIfStatus(id, size, expected)
}

// heldSize is the plan budget's record of the database.
type heldSize struct{ held planbudget.Reservation }

func (h *heldSize) ReserveDatabaseSize(_ context.Context, _ string, next planbudget.Reservation) (planbudget.Reservation, error) {
	previous := h.held
	h.held = next
	return previous, nil
}

func (h *heldSize) RestoreDatabaseSize(_ context.Context, _ string, previous planbudget.Reservation) error {
	h.held = previous
	return nil
}

func (h *heldSize) BudgetActive(context.Context) bool { return true }

type halfwayLab struct {
	*mysqlDiskLab
	kube    *faultyKube
	records *faultyRecords
	budget  *heldSize
}

var (
	errRecordDown = errors.New("the platform database is down")
	errTimedOut   = fmt.Errorf("write the cluster: %w", context.DeadlineExceeded)
	errRefused    = errors.New("admission webhook denied the request")
)

func errConflict() error {
	return apierrors.NewConflict(k8s.MOCOClusterGVR.GroupResource(), "db", errors.New("the object has been modified"))
}

const settingsKeyPrefix = "ns-mysql/"

// newHalfwayLab is newMySQLDiskLab on the Free size, with the settings a Free database runs with.
func newHalfwayLab(t *testing.T) *halfwayLab {
	t.Helper()
	lab := &halfwayLab{mysqlDiskLab: &mysqlDiskLab{t: t}, budget: &heldSize{}}
	server, _ := mcpServerTweaked(t, features.NewStatic(features.All()...), func(deps *handlerDeps, instances *fakestore.Instances, orgs *fakestore.Orgs) {
		lab.records = &faultyRecords{diskRecording: diskRecording{copiesRecording{instances}}}
		lab.svc, lab.mock = oneCopyMySQLOn(t, instances, orgs, lab.records, func(mock *k8s.MockClient) k8s.KubeClient {
			lab.kube = &faultyKube{MockClient: mock}
			return lab.kube
		})
		lab.instances, lab.orgs = instances, orgs
		instances.Items[matrixProjectA].StorageSize = "5Gi"
		deps.provHandler = handler.NewProvisioningHandler(lab.svc, orgs)
	})
	lab.url = server.URL
	lab.asAdmin()
	lab.onFreeSize()
	lab.svc.SetBudgetReserver(lab.budget)
	settings, err := k8s.BuildMySQLConfig(k8s.MySQLClusterOpts{ProjectID: matrixProjectA, Namespace: "ns-mysql",
		Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := lab.mock.ApplyCRD(context.Background(), k8s.ConfigMapGVR, "ns-mysql", settings); err != nil {
		t.Fatal(err)
	}
	return lab
}

func (l *halfwayLab) record() *domain.DatabaseInstance { return l.instances.Items[matrixProjectA] }

// named is the settings object the cluster tells mysqld to take.
func (l *halfwayLab) named() string {
	cluster := l.mock.CRDs[settingsKeyPrefix+k8s.MySQLClusterName(domain.NewInfraNames(matrixProjectA))]
	name, _, _ := unstructured.NestedString(cluster.Object, "spec", "mysqlConfigMapName")
	return name
}

// settings is what mysqld runs with.
func (l *halfwayLab) settings() string {
	object, ok := l.mock.CRDs[settingsKeyPrefix+l.named()]
	if !ok {
		l.t.Fatalf("the cluster names settings %q that do not exist", l.named())
	}
	data, _, _ := unstructured.NestedMap(object.Object, "data")
	return fmt.Sprint(data)
}

func (l *halfwayLab) requireMoved(code int, got map[string]any) {
	l.t.Helper()
	if code != http.StatusOK {
		l.t.Fatalf("the move: %d %v", code, got)
	}
	if moved := l.clusterSays(); moved.cpu != "2" || moved.memory != "4Gi" || moved.disk != "50Gi" {
		l.t.Errorf("cluster %+v", *moved)
	}
	if record := l.record(); record.Tier != domain.Standard || record.StorageSize != "50Gi" {
		l.t.Errorf("record %s %s", record.Tier, record.StorageSize)
	}
	if held := l.budget.held; held.Copies != 1 || held.PerCopy.MemoryBytes != 4<<30 {
		l.t.Errorf("the plan budget holds %+v", held)
	}
}

// requireBudgetCounts is whether the plan budget counts the Standard size.
func (l *halfwayLab) requireBudgetCounts(standard bool) {
	l.t.Helper()
	if (l.budget.held.PerCopy.MemoryBytes == 4<<30) != standard {
		l.t.Errorf("the plan budget holds %+v", l.budget.held)
	}
}

// checkCopies is one pass of the periodic check.
func (l *halfwayLab) checkCopies() service.CopiesReport {
	return service.NewCopiesReconciler(service.CopiesReconcilerConfig{Instances: l.records, Kube: l.kube,
		CopiesOn: func(context.Context) bool { return true }, Claimer: service.NewInProcessOperationClaimer()}).ReconcileOnce(context.Background())
}

func (l *halfwayLab) standard() (int, map[string]any) {
	return l.move(mcpDevPAT, matrixProjectA, toStandard)
}

// The cluster runs the plan and the record could not say so: the budget keeps counting what runs, no
// periodic check changes it, and the next try ends it.
func TestMySQLPlanMoveThatStopsAfterTheClusterChangedIsEndedByTheNextTry(t *testing.T) {
	cases := map[string]struct{ fail, mend func(*halfwayLab) }{
		"the plan cannot be recorded": {
			fail: func(l *halfwayLab) { l.records.plan = func() error { return errRecordDown } },
			mend: func(l *halfwayLab) { l.records.plan = nil },
		},
		"the backups cannot be moved": {
			fail: func(l *halfwayLab) {
				on := true
				l.record().BackupEnabled = &on
				l.kube.backupRead = func(context.Context) error { return errTimedOut }
			},
			mend: func(l *halfwayLab) { l.record().BackupEnabled = nil },
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			lab := newHalfwayLab(t)
			tc.fail(lab)
			if code, got := lab.standard(); code == http.StatusOK {
				t.Fatalf("the move answered %v", got)
			}
			if lab.clusterSays().memory != "4Gi" || lab.record().Tier != domain.Free {
				t.Fatalf("cluster %+v record %s", *lab.clusterSays(), lab.record().Tier)
			}
			if held := lab.budget.held; held.PerCopy.MemoryBytes != 4<<30 {
				t.Errorf("the plan budget gave back a size the cluster runs: %+v", held)
			}
			lab.checkCopies()
			if lab.record().Tier != domain.Free {
				t.Errorf("the periodic check recorded %s", lab.record().Tier)
			}
			tc.mend(lab)
			lab.requireMoved(lab.standard())
		})
	}
}

// A caller that gives up once the cluster has changed does not leave the move half done.
func TestMySQLPlanMoveEndsWhenTheCallerGivesUpAfterTheClusterChanged(t *testing.T) {
	lab := newHalfwayLab(t)
	on := true
	lab.record().BackupEnabled = &on
	ctx, cancel := context.WithCancel(context.Background())
	lab.kube.clusterWrite = func(write func() error) error { defer cancel(); return write() }
	lab.kube.backupRead = func(ctx context.Context) error { return ctx.Err() }
	// No BackupPolicy exists in the lab: what matters is that the step is still asked for.
	err := lab.svc.ApplyOrgTier(ctx, matrixProjectA, domain.Standard, service.AcceptRestart)
	if errors.Is(err, context.Canceled) {
		t.Fatalf("the steps after the cluster write ran on the caller's ended context: %v", err)
	}
}

func TestMySQLPlanMoveTheClusterDoesNotTakeChangesNothing(t *testing.T) {
	conflict := errConflict()
	unreadable := func(l *halfwayLab) {
		l.kube.clusterWrite = func(func() error) error {
			l.kube.clusterRead = func() error { return errTimedOut }
			return errTimedOut
		}
	}
	cases := map[string]func(*halfwayLab){
		"a conflict that stays":            func(l *halfwayLab) { l.kube.clusterWrite = func(func() error) error { return conflict } },
		"a timeout that was not applied":   func(l *halfwayLab) { l.kube.clusterWrite = func(func() error) error { return errTimedOut } },
		"a timeout and no answer after it": unreadable,
	}
	for name, fail := range cases {
		t.Run(name, func(t *testing.T) {
			lab := newHalfwayLab(t)
			settings, before := lab.settings(), lab.clusterSays()
			fail(lab)
			if code, got := lab.standard(); code == http.StatusOK {
				t.Fatalf("the move answered %v", got)
			}
			lab.kube.clusterWrite, lab.kube.clusterRead = nil, nil
			// With no answer the cluster may run the plan, so the budget goes on counting it.
			lab.requireBudgetCounts(name == "a timeout and no answer after it")
			if after := lab.settings(); after != settings {
				t.Errorf("the next restart takes other settings:\n%s\n%s", settings, after)
			}
			if after := lab.clusterSays(); after.cpu != before.cpu || after.memory != before.memory {
				t.Errorf("cluster %+v", *after)
			}
			if lab.record().Tier != domain.Free {
				t.Errorf("record %s", lab.record().Tier)
			}
			lab.requireMoved(lab.standard())
		})
	}
}

func TestMySQLPlanMoveWhoseWriteWasTakenIsAllDone(t *testing.T) {
	conflict := errConflict()
	cases := map[string]func(*halfwayLab){
		"a timeout after the cluster took it": func(l *halfwayLab) {
			l.kube.clusterWrite = func(write func() error) error { return errors.Join(write(), errTimedOut) }
		},
		"one conflict": func(l *halfwayLab) { l.mock.UpdateCRDConflicts = 1 },
		"a conflict and then taken": func(l *halfwayLab) {
			asked := 0
			l.kube.clusterWrite = func(write func() error) error {
				if asked++; asked == 1 {
					return conflict
				}
				return write()
			}
		},
	}
	for name, arrange := range cases {
		t.Run(name, func(t *testing.T) {
			lab := newHalfwayLab(t)
			arrange(lab)
			lab.requireMoved(lab.standard())
		})
	}
}

func TestMySQLDiskGrowWithAnUnsureWrite(t *testing.T) {
	cases := map[string]struct {
		arrange       func(*halfwayLab)
		code          int
		cluster, disk string
	}{
		"taken, then a timeout": {
			arrange: func(l *halfwayLab) {
				l.kube.clusterWrite = func(write func() error) error { return errors.Join(write(), errTimedOut) }
			},
			code: http.StatusOK, cluster: "60Gi", disk: "60Gi",
		},
		"not taken": {
			arrange: func(l *halfwayLab) { l.kube.clusterWrite = func(func() error) error { return errTimedOut } },
			code:    http.StatusInternalServerError, cluster: "5Gi", disk: "5Gi",
		},
		// A record smaller than the disk would size a restore too small (EXC-492), so it stays.
		"taken and no answer after it": {
			arrange: func(l *halfwayLab) {
				l.kube.clusterWrite = func(write func() error) error {
					l.kube.clusterRead = func() error { return errTimedOut }
					return errors.Join(write(), errTimedOut)
				}
			},
			code: http.StatusInternalServerError, cluster: "60Gi", disk: "60Gi",
		},
		"refused": {
			arrange: func(l *halfwayLab) { l.kube.clusterWrite = func(func() error) error { return errRefused } },
			code:    http.StatusInternalServerError, cluster: "5Gi", disk: "5Gi",
		},
		"a conflict that stays": {
			arrange: func(l *halfwayLab) { l.kube.clusterWrite = func(func() error) error { return errConflict() } },
			code:    http.StatusInternalServerError, cluster: "5Gi", disk: "5Gi",
		},
		"not taken and no answer after it": {
			arrange: func(l *halfwayLab) {
				l.kube.clusterWrite = func(func() error) error {
					l.kube.clusterRead = func() error { return errTimedOut }
					return errTimedOut
				}
			},
			code: http.StatusInternalServerError, cluster: "5Gi", disk: "60Gi",
		},
		"refused, and the record cannot be put back": {
			arrange: func(l *halfwayLab) {
				l.kube.clusterWrite = func(func() error) error {
					l.records.disk = func() error { return errRecordDown }
					return errRefused
				}
			},
			code: http.StatusInternalServerError, cluster: "5Gi", disk: "60Gi",
		},
		"the disk cannot be recorded": {
			arrange: func(l *halfwayLab) { l.records.disk = func() error { return errRecordDown } },
			code:    http.StatusInternalServerError, cluster: "5Gi", disk: "5Gi",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			lab := newHalfwayLab(t)
			lab.record().Tier = domain.Standard
			tc.arrange(lab)
			code, got := lab.grow(mcpDevPAT, matrixProjectA, "60Gi")
			lab.kube.clusterRead = nil
			if code != tc.code {
				t.Errorf("%d %v, want %d", code, got, tc.code)
			}
			if lab.disk() != tc.cluster || lab.record().StorageSize != tc.disk {
				t.Errorf("cluster %s record %s, want %s and %s", lab.disk(), lab.record().StorageSize, tc.cluster, tc.disk)
			}
			// All done already, or the same request ends it.
			lab.kube.clusterWrite, lab.records.disk = nil, nil
			if lab.disk() != "60Gi" {
				lab.grow(mcpDevPAT, matrixProjectA, "60Gi")
			}
			if lab.disk() != "60Gi" || lab.record().StorageSize != "60Gi" {
				t.Errorf("after the repeat: cluster %s record %s", lab.disk(), lab.record().StorageSize)
			}
		})
	}
}

// The server dies between two steps: nothing after that point runs, and the same request ends the work.
func TestMySQLChangeCutOffByADyingServerIsEndedByTheSameRequest(t *testing.T) {
	die := func() error { panic("the server died") }
	moveDies := map[string]func(*halfwayLab){
		"before the disk is recorded":    func(l *halfwayLab) { l.records.disk = die },
		"after the settings are written": func(l *halfwayLab) { l.kube.clusterWrite = func(func() error) error { return die() } },
		"before the plan is recorded":    func(l *halfwayLab) { l.records.plan = die },
	}
	dying := func(t *testing.T, change func() error) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Fatal("the server did not die")
			}
		}()
		_ = change()
	}
	heal := func(l *halfwayLab) { l.records.disk, l.records.plan, l.kube.clusterWrite = nil, nil, nil }
	for name, arrange := range moveDies {
		t.Run("move "+name, func(t *testing.T) {
			lab := newHalfwayLab(t)
			arrange(lab)
			dying(t, func() error {
				return lab.svc.ApplyOrgTier(context.Background(), matrixProjectA, domain.Standard, service.AcceptRestart)
			})
			if lab.record().Tier != domain.Free {
				t.Fatalf("record %s: Studio offers no move from there", lab.record().Tier)
			}
			heal(lab)
			lab.requireMoved(lab.standard())
		})
	}
	t.Run("growth after the disk is recorded", func(t *testing.T) {
		lab := newHalfwayLab(t)
		lab.record().Tier = domain.Standard
		lab.kube.clusterWrite = func(func() error) error { return die() }
		dying(t, func() error { return lab.svc.ResizeStorage(context.Background(), matrixProjectA, "60Gi") })
		heal(lab)
		if code, got := lab.grow(mcpDevPAT, matrixProjectA, "60Gi"); code != http.StatusOK || lab.disk() != "60Gi" {
			t.Fatalf("the same growth again: %d %v, cluster %s", code, got, lab.disk())
		}
	})
}

func TestMySQLASecondChangeAtTheSameMomentIsRefused(t *testing.T) {
	for _, first := range []string{"move", "growth"} {
		t.Run(first+" under way", func(t *testing.T) {
			lab := newHalfwayLab(t)
			if first == "growth" {
				lab.record().Tier = domain.Standard
			}
			var second []int
			lab.kube.clusterWrite = func(write func() error) error {
				moved, _ := lab.standard()
				grown, _ := lab.grow(mcpDevPAT, matrixProjectA, "60Gi")
				second = append(second, moved, grown)
				return write()
			}
			var code int
			var got map[string]any
			if first == "move" {
				code, got = lab.standard()
			} else {
				code, got = lab.grow(mcpDevPAT, matrixProjectA, "60Gi")
			}
			if code != http.StatusOK || fmt.Sprint(second) != "[409 409]" {
				t.Fatalf("first %d %v, then %v", code, got, second)
			}
		})
	}
}

// The move ends on the plan it was asked for; the plan the organization has by then is offered next.
func TestMySQLPlanMoveWhenTheOrganizationPlanChangesMeanwhile(t *testing.T) {
	lab := newHalfwayLab(t)
	lab.kube.clusterWrite = func(write func() error) error {
		lab.orgs.AddOrg(matrixOrgA, domain.Free)
		return write()
	}
	lab.requireMoved(lab.standard())
}
