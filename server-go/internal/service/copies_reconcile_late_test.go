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
			if (len(late.ended) == 1) != leader.leads {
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

// failingFinds answers every read of one project with an error.
type failingFinds struct {
	storage.InstanceStore
	err error
}

func (f failingFinds) FindByProjectID(string) (*domain.DatabaseInstance, error) { return nil, f.err }

// What cannot be read is reported and tried again at the next pass; a project deleted since the list is not a failure.
func TestLateSessions_WhatCannotBeReadIsReported(t *testing.T) {
	_, store, _ := setupClusterChangeTest(t)
	waiting := func() *lateEnder { return &lateEnder{projects: []string{testOpsDB}} }
	for name, c := range map[string]struct {
		late    *lateEnder
		store   storage.InstanceStore
		claimer ProjectOperationClaimer
		failed  int
	}{
		"the list":          {&lateEnder{err: errors.New("down")}, store, newInProcessOperationClaimer(), 1},
		"the lease":         {waiting(), store, failingClaimer{err: errors.New("lease table down")}, 1},
		"the project":       {waiting(), failingFinds{store, errors.New("down")}, newInProcessOperationClaimer(), 1},
		"a deleted project": {waiting(), failingFinds{store, storage.ErrProjectNotFound}, newInProcessOperationClaimer(), 0},
	} {
		t.Run(name, func(t *testing.T) {
			reconciler := lateReconciler(c.store, c.late, c.claimer)
			if got := reconciler.EndLateOnce(context.Background()).Failed; len(got) != c.failed {
				t.Errorf("failed %v, want %d", got, c.failed)
			}
			reconciler.endLateIfLeader(context.Background(), copiesLeader{leads: true})
			if len(c.late.ended) != 0 {
				t.Errorf("ended %v", c.late.ended)
			}
		})
	}
}

func TestLateSessions_WithoutAnEnderThePassDoesNothing(t *testing.T) {
	_, store, _ := setupClusterChangeTest(t)
	reconciler := NewCopiesReconciler(CopiesReconcilerConfig{Instances: store, Claimer: failingClaimer{err: errors.New("lease table down")}})
	if report := reconciler.EndLateOnce(context.Background()); len(report.Failed) != 0 {
		t.Errorf("failed %v", report.Failed)
	}
}
