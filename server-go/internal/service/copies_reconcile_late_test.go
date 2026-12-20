package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type lateEnder struct {
	mu       sync.Mutex
	projects []string
	ended    []string
	err      error
}

func (l *lateEnder) ProjectsWithLateSessions(context.Context) ([]string, error) {
	return l.projects, l.err
}
func (l *lateEnder) EndLateSessions(_ context.Context, inst *domain.DatabaseInstance) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ended = append(l.ended, inst.ProjectID)
	return nil
}

func lateReconciler(store storage.InstanceStore, late *lateEnder, claimer ProjectOperationClaimer) *CopiesReconciler {
	return NewCopiesReconciler(CopiesReconcilerConfig{Instances: store, Claimer: claimer, LateSessions: late})
}

func TestLateSessions_OnlyTheLeaderEndsThem(t *testing.T) {
	for name, leader := range map[string]copiesLeader{"leader": {leads: true}, "not leader": {}, "check failed": {err: errors.New("down")}} {
		t.Run(name, func(t *testing.T) {
			_, store, _ := setupClusterChangeTest(t)
			late := &lateEnder{projects: []string{testOpsDB}}
			lateReconciler(store, late, newInProcessOperationClaimer()).endLateIfLeader(context.Background(), leader)
			if got := len(late.ended) == 1; got != leader.leads {
				t.Errorf("ended %v, leader=%v", late.ended, leader.leads)
			}
		})
	}
}

func TestLateSessions_APausedOrBusyProjectIsLeftForLater(t *testing.T) {
	_, store, _ := setupClusterChangeTest(t)
	late := &lateEnder{projects: []string{testOpsDB, "no-such-project"}}
	inst, _ := store.FindByProjectID(testOpsDB)
	busy := newInProcessOperationClaimer()
	release, _, _ := busy.Claim(context.Background(), testOpsDB, OperationRotation)
	if report := lateReconciler(store, late, busy).EndLateOnce(context.Background()); len(late.ended) != 0 || len(report.Failed) != 0 {
		t.Errorf("a project whose lease is held (a reset under way) must wait: ended %v failed %v", late.ended, report.Failed)
	}
	release()

	paused := inst.Clone()
	paused.Status = string(domain.StatusPaused)
	_ = store.Update(paused)
	if lateReconciler(store, late, newInProcessOperationClaimer()).EndLateOnce(context.Background()); len(late.ended) != 0 {
		t.Errorf("a paused project is hibernated; ended %v", late.ended)
	}
}

func TestLateSessions_StartRunsThemOnTheirOwnTick(t *testing.T) {
	_, store, mock := setupClusterChangeTest(t)
	late := &lateEnder{projects: []string{testOpsDB}}
	r := reconcilerFor(store, mock, false)
	r.cfg.LateSessions = late
	r.cfg.LateEvery = 5 * time.Millisecond
	stop := r.Start(context.Background(), copiesLeader{leads: true}, time.Hour)
	defer stop()
	deadline := time.After(2 * time.Second)
	for {
		late.mu.Lock()
		n := len(late.ended)
		late.mu.Unlock()
		if n > 0 {
			return
		}
		select {
		case <-deadline:
			t.Fatal("the late sessions were never ended on their tick")
		case <-time.After(5 * time.Millisecond):
		}
	}
}
