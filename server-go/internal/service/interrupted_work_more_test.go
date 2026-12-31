package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// A delete of an upgrade left open hangs in the stop of the apps; a second click schedules it, the owner cancels.
func TestADeleteOfAnOpenUpgradeWithoutItsLeaseSchedulesNothing(t *testing.T) {
	l, claims := newGoesOnLab(t), &cutClaimer{}
	l.svc.SetOperationClaimer(claims)
	l.pauses.claimer = claims
	inst := l.row(t)
	inst.Status, inst.CurrentStep = string(domain.StatusUpgrading), domain.MajorUpgradeStepWaiting
	if err := l.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	l.svc.SetProjectWorkloadStopper(&stopThatHangs{at: 1, meanwhile: func() {
		claims.outages++
		if _, err := l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
			t.Error("second click:", err)
		}
		t.Log("second click:", l.row(t).Status)
		if err := l.svc.CancelDeletion(context.Background(), graceProject); err != nil {
			t.Error("cancel:", err)
		}
		t.Log("cancelled:", l.row(t).Status)
	}})
	_, err := l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
	got := l.row(t)
	t.Logf("err %v; %s due %v", err, got.Status, got.DeletionDueAt)
	if got.DeletionDueAt != nil {
		t.Error("its owner cancelled, it is scheduled again")
	}
}

type stopThatFails struct{ stopThatHangs }

func (s *stopThatFails) StopProjectWorkloads(ctx context.Context, id string) error {
	_ = s.stopThatHangs.StopProjectWorkloads(ctx, id)
	return errors.New("list the apps: connection refused")
}

// The same stop fails, while a second click is at the upgrade: its row is not put back.
func TestADeleteOfAnOpenUpgradeThatFailsWithoutItsLeaseWritesNothing(t *testing.T) {
	l, claims := newGoesOnLab(t), &cutClaimer{}
	l.svc.SetOperationClaimer(claims)
	inst := l.row(t)
	inst.Status, inst.CurrentStep = string(domain.StatusUpgrading), domain.MajorUpgradeStepWaiting
	if err := l.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	l.svc.SetProjectWorkloadStopper(&stopThatFails{stopThatHangs{at: 1, meanwhile: func() {
		claims.outages++
		row := l.row(t)
		row.CurrentStep = "newer"
		if err := l.store.Update(row); err != nil {
			t.Error(err)
		}
	}}})
	_, err := l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
	if got := l.row(t); !errors.Is(err, errLeaseLost) || got.PauseReason != PauseReasonDeletion || got.CurrentStep != "newer" {
		t.Fatalf("err %v; %s %q at %q", err, got.Status, got.PauseReason, got.CurrentStep)
	}
}

type slotsThatHang struct{ meanwhile func() }

func (s slotsThatHang) GetClusterCapacity(context.Context) (k8s.ClusterCapacity, error) {
	s.meanwhile()
	return k8s.ClusterCapacity{}, nil
}

// A resume hangs in the question for room; the owner clicks delete on the other server.
func TestAResumeWithoutItsLeaseBeginsNothing(t *testing.T) {
	l, claims := newGoesOnLab(t), &cutClaimer{}
	l.svc.SetOperationClaimer(claims)
	l.pauses.claimer = claims
	inst := l.row(t)
	inst.Status, inst.PauseReason = string(domain.StatusPaused), "manual"
	if err := l.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	l.pauses.podSlots = slotsThatHang{func() {
		claims.outages++
		row, due := l.row(t), time.Now().Add(DeletionGracePeriod)
		row.Status, row.DeletionDueAt, row.DeletionScheduledAt = string(domain.StatusPendingDeletion), &due, &due
		if err := l.store.Update(row); err != nil {
			t.Error(err)
		}
	}}
	err := l.pauses.Resume(context.Background(), graceProject)
	got := l.row(t)
	t.Logf("err %v; %s due %v", err, got.Status, got.DeletionDueAt)
	if got.Status != string(domain.StatusPendingDeletion) {
		t.Error("the delete asked for later is undone")
	}
}

type backupThatHangs struct {
	fakeBackupTrigger
	meanwhile func()
}

func (b *backupThatHangs) TriggerManualBackup(ctx context.Context, id string) (map[string]interface{}, error) {
	b.meanwhile()
	return map[string]interface{}{"id": "bk-old"}, nil
}

// The backup of a deletion's pause hangs; the owner takes it back, resumes and pauses again; that pause is at it.
func TestAPauseWithoutItsLeaseKeepsNoBackup(t *testing.T) {
	l, claims := newGoesOnLab(t), &cutClaimer{}
	l.svc.SetOperationClaimer(claims)
	l.pauses.claimer = claims
	l.pauses.backups = &backupThatHangs{meanwhile: func() {
		claims.outages++
		row := l.row(t)
		row.PauseReason, row.DeletionScheduledAt = "manual", nil
		if err := l.store.Update(row); err != nil {
			t.Error(err)
		}
	}}
	_, err := l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
	got := l.row(t)
	t.Logf("err %v; %s reason %q scheduled %v", err, got.Status, got.PauseReason, got.DeletionScheduledAt)
	if got.PauseReason != "manual" {
		t.Error("the owner's new pause reads as a deletion's")
	}
}
