package service

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	nsP1 = "org-p1"
	nsP2 = "org-p2"
	nsP3 = "org-p3"
)

// orderedStore lists projects in a fixed order, like the database does between two passes.
type orderedStore struct {
	storage.InstanceStore
	ids []string
	lab *renewalLab
}

func (o orderedStore) FindAll() ([]*domain.DatabaseInstance, error) {
	all, err := o.InstanceStore.FindAll()
	if err != nil {
		return nil, err
	}
	var out []*domain.DatabaseInstance
	for _, id := range o.ids {
		for _, inst := range all {
			if inst.ProjectID == id {
				out = append(out, inst)
			}
		}
	}
	return out, nil
}

// visitLog records the order projects are read and cuts the pass after the first read.
type visitLog struct {
	k8s.KubeClient
	mu     sync.Mutex
	visits []string
	cutAt  int
	cut    context.CancelFunc
}

func (v *visitLog) GetSecret(ctx context.Context, ns, name string) (map[string][]byte, error) {
	v.mu.Lock()
	v.visits = append(v.visits, ns)
	if v.cutAt > 0 && len(v.visits) == v.cutAt && v.cut != nil {
		v.cut()
	}
	v.mu.Unlock()
	return v.KubeClient.GetSecret(ctx, ns, name)
}

func (v *visitLog) take() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := slices.Clone(v.visits)
	v.visits = nil
	return out
}

func resumeLab(t *testing.T) (*renewalLab, *visitLog) {
	lab := newRenewalLab(t)
	for _, id := range []string{"p1", "p2", "p3"} {
		lab.project(t, id, "ACTIVE", lab.now.Add(11*time.Hour))
	}
	lab.renewer.cfg.Instances = orderedStore{InstanceStore: lab.store, ids: []string{"p1", "p2", "p3"}}
	log := &visitLog{KubeClient: lab.mock}
	lab.renewer.cfg.Kube = log
	return lab, log
}

func TestRenewDue_ResumesWhereTheCutPassStopped(t *testing.T) {
	lab, log := resumeLab(t)
	ctx, cancel := context.WithCancel(context.Background())
	log.cutAt, log.cut = 1, cancel
	first := lab.renewer.RenewDue(ctx)
	if got := log.take(); !slices.Equal(got, []string{nsP1}) {
		t.Fatalf("the cut pass visited %v, want only org-p1 (report %+v)", got, first.Failed)
	}
	log.cutAt = 0
	lab.renewer.RenewDue(context.Background())
	if got := log.take(); !slices.Equal(got, []string{nsP2, nsP3, nsP1}) {
		t.Fatalf("the next pass visited %v, want it to start at org-p2 and wrap round", got)
	}
	lab.renewer.RenewDue(context.Background())
	if got := log.take(); !slices.Equal(got, []string{nsP1, nsP2, nsP3}) {
		t.Fatalf("after a complete pass the next starts at the front again, visited %v", got)
	}
}

func TestRenewDue_ResumeSurvivesTheStoppedProjectBeingDeleted(t *testing.T) {
	lab, log := resumeLab(t)
	ctx, cancel := context.WithCancel(context.Background())
	log.cutAt, log.cut = 1, cancel
	lab.renewer.RenewDue(ctx)
	log.take()
	log.cutAt = 0
	lab.renewer.cfg.Instances = orderedStore{InstanceStore: lab.store, ids: []string{"p1", "p3"}}
	lab.renewer.RenewDue(context.Background())
	if got := log.take(); !slices.Equal(got, []string{nsP1, nsP3}) {
		t.Fatalf("with the stopped project gone the pass visited %v, want every project once", got)
	}
}

func TestRenewalPassCapAllowsAFleetOfThousands(t *testing.T) {
	// 5k logins at two calls each, against a 20 requests a second client limit, need about 8 minutes.
	if renewalPassTimeout < 15*time.Minute {
		t.Fatalf("pass cap %v is under the 15 minutes a fleet of 5,000 logins needs", renewalPassTimeout)
	}
}

// A pass that follows another at once must be able to list: the flag that stops a second list stacking on
// a hung one is cleared before the first list's answer is handed back, not after (EXC-1067).
func TestListProjects_ASecondListRightAfterTheFirstIsNeverRefused(t *testing.T) {
	lab, _ := resumeLab(t)
	for i := 0; i < 20000; i++ {
		if _, err := lab.renewer.listProjects(context.Background()); err != nil {
			t.Fatalf("list %d was refused: %v", i, err)
		}
	}
}
