package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1244: what a MySQL plan move refuses, and what it says about the restart.

type myPlanLab struct {
	t     *testing.T
	svc   *ProvisioningService
	store *storage.FileSystemStore
	mock  *k8s.MockClient
	inst  *domain.DatabaseInstance
}

// newMyPlanLab is a one-copy Free MySQL database whose organization is now on Standard.
func newMyPlanLab(t *testing.T) *myPlanLab {
	t.Helper()
	svc, store, mock := setupMySQLTest(t)
	withHA(svc)
	setOrgTier(svc, "org1", domain.Free)
	mock.Capacity = roomyNodes(3)
	inst := provisionMySQL(t, svc, store, "")
	setOrgTier(svc, "org1", domain.Standard)
	return &myPlanLab{t: t, svc: svc, store: store, mock: mock, inst: inst}
}

func (l *myPlanLab) key() string {
	return l.inst.Namespace + "/" + k8s.MySQLClusterName(l.inst.Infra)
}

func (l *myPlanLab) state() string {
	l.t.Helper()
	raw, err := json.Marshal(l.mock.CRDs)
	if err != nil {
		l.t.Fatal(err)
	}
	record, err := l.store.FindByProjectID(l.inst.ProjectID)
	if err != nil {
		l.t.Fatal(err)
	}
	return string(raw) + " " + record.StorageSize + " " + string(record.Tier)
}

func (l *myPlanLab) move(tier domain.TierType, options ...TierOption) error {
	return l.svc.ApplyOrgTier(context.Background(), l.inst.ProjectID, tier, options...)
}

// plans makes the tier store the source of the plans, the built-in ones changed by change.
func (l *myPlanLab) plans(change func(map[domain.TierType]config.TierConfig)) {
	l.t.Helper()
	plans := map[domain.TierType]config.TierConfig{}
	for _, tier := range []domain.TierType{domain.Free, domain.Standard, domain.Enterprise} {
		plan, err := config.GetTierConfig(tier)
		if err != nil {
			l.t.Fatal(err)
		}
		plans[tier] = plan
	}
	change(plans)
	l.svc.SetTierStore(fakeTierStore{m: plans})
}

func (l *myPlanLab) standard(change func(*config.TierConfig)) {
	l.plans(func(plans map[domain.TierType]config.TierConfig) {
		plan := plans[domain.Standard]
		change(&plan)
		plans[domain.Standard] = plan
	})
}

func (l *myPlanLab) breakDisk() {
	cluster := l.mock.CRDs[l.key()].DeepCopy()
	unstructured.RemoveNestedField(cluster.Object, "spec", "volumeClaimTemplates")
	l.mock.CRDs[l.key()] = cluster
}

func TestAMySQLPlanMoveRefusalChangesNothing(t *testing.T) {
	boom := errors.New("boom")
	cases := []struct {
		name    string
		arrange func(*myPlanLab)
		want    error
		says    string
	}{
		{"copies filling", func(l *myPlanLab) {
			l.mock.CRDs[l.key()] = k8s.WithCopiesMark(l.mock.CRDs[l.key()], k8s.CopiesFilling)
		}, ErrCopiesStillFilling, "dropping or emptying tables"},
		{"a disk above the plan's largest", func(l *myPlanLab) {
			l.standard(func(p *config.TierConfig) { p.StorageSize, p.MaxStorageSize = "1Gi", "2Gi" })
		}, ErrDiskAbovePlanMax, "up to 2Gi"},
		{"an unreadable largest disk", func(l *myPlanLab) {
			l.standard(func(p *config.TierConfig) { p.MaxStorageSize = "lots" })
		}, nil, "maximum disk"},
		{"a cluster with no disk", (*myPlanLab).breakDisk, nil, "claim"},
		{"no cluster", func(l *myPlanLab) { delete(l.mock.CRDs, l.key()) }, nil, "not found"},
		{"a storage class that cannot grow", func(l *myPlanLab) {
			l.mock.VolumeExpansionError = k8s.ErrVolumeExpansionUnsupported
		}, k8s.ErrVolumeExpansionUnsupported, ""},
		{"the database's pods unread", func(l *myPlanLab) { l.mock.GetPodsError = boom }, ErrNodePlacementUnknown, ""},
		{"the database's volumes unread", func(l *myPlanLab) { l.mock.ClaimNodesErr = boom }, ErrNodePlacementUnknown, ""},
		{"no server with room", func(l *myPlanLab) {
			for i := range l.mock.Capacity.Nodes {
				l.mock.Capacity.Nodes[i].AllocatableMemBytes = 1 << 30
			}
		}, ErrPlanDoesNotFit, ""},
		{"a full server under the disk", func(l *myPlanLab) {
			l.svc.SetStorageClassPolicy(config.StorageClassPolicy{Default: "tenant"})
			l.mock.Pods[l.inst.Namespace] = []corev1.Pod{{Spec: corev1.PodSpec{NodeName: "node-0"}}}
			l.mock.VolumeRoom = map[string]int64{"node-0": 1 << 30, "node-1": 500 << 30, "node-2": 500 << 30}
		}, ErrDiskRoomShort, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newMyPlanLab(t)
			tc.arrange(lab)
			before := lab.state()
			err := lab.move(domain.Standard, AcceptRestart)
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("err = %v, want %v saying %q", err, tc.want, tc.says)
			}
			if after := lab.state(); after != before {
				t.Errorf("a refused move changed something:\n%s\n%s", before, after)
			}
		})
	}
}

// Anything that cannot be read about the settings counts as a restart; a move that would be refused as none.
func TestWhatAMySQLMoveSaysAboutTheRestart(t *testing.T) {
	sameSize := func(change func(free, next *config.TierConfig)) func(*myPlanLab) {
		return func(l *myPlanLab) {
			l.plans(func(plans map[domain.TierType]config.TierConfig) {
				own, next := plans[domain.Free], plans[domain.Free]
				change(&own, &next)
				plans[domain.Free], plans[domain.Standard] = own, next
			})
		}
	}
	cases := map[string]struct {
		arrange  func(*myPlanLab)
		restarts bool
	}{
		"another size":    {func(*myPlanLab) {}, true},
		"the same plan":   {sameSize(func(_, _ *config.TierConfig) {}), false},
		"no disk to read": {func(l *myPlanLab) { sameSize(func(_, _ *config.TierConfig) {})(l); l.breakDisk() }, true},
		"own plan gone": {func(l *myPlanLab) {
			l.plans(func(plans map[domain.TierType]config.TierConfig) {
				plans[domain.Standard] = plans[domain.Free]
				delete(plans, domain.Free)
			})
		}, true},
		"an unreadable disk on the plan": {sameSize(func(_, next *config.TierConfig) { next.StorageSize = "lots" }), true},
		"an unreadable statement limit":  {sameSize(func(_, next *config.TierConfig) { next.StatementTimeout = "soon" }), true},
		"a move that would be refused":   {func(l *myPlanLab) { l.standard(func(p *config.TierConfig) { p.CPU = "" }) }, false},
		"a plan MySQL cannot run":        {sameSize(func(_, next *config.TierConfig) { next.Memory = "much" }), false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			lab := newMyPlanLab(t)
			tc.arrange(lab)
			cluster := lab.mock.CRDs[lab.key()]
			record, err := lab.store.FindByProjectID(lab.inst.ProjectID)
			if err != nil {
				t.Fatal(err)
			}
			if got := lab.svc.mysqlPlanRestarts(context.Background(), record, domain.Standard, cluster); got != tc.restarts {
				t.Errorf("restarts = %v, want %v", got, tc.restarts)
			}
		})
	}
}
