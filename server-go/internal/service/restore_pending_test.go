package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	corev1 "k8s.io/api/core/v1"
)

func pendingPod(reason string) corev1.Pod {
	return corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{
		{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: reason},
	}}}
}

// restoreWithPods restores to a new project on a cluster that turns ready after
// readyAfter, while its namespace holds pod. It reports how long the job waited.
func restoreWithPods(t *testing.T, pod corev1.Pod, readyAfter time.Duration) (*k8s.MockClient, *fakeRegistrar, time.Duration, error) {
	t.Helper()
	mock := k8s.NewMockClient()
	reg := &fakeRegistrar{}
	adapter := newRestoreReadyAdapter(t, mock, reg)
	mock.Pods = map[string][]corev1.Pod{"org-dst": {pod}}
	operator := reconcilingPoller(mock)
	start := time.Unix(0, 0)
	now := start
	adapter.SetReadyPoller(provisioner.Poller{
		Interval: 5 * time.Second, Timeout: 15 * time.Minute,
		Now: func() time.Time { return now },
		After: func(d time.Duration) <-chan time.Time {
			now = now.Add(d)
			if now.Sub(start) >= readyAfter {
				mock.Pods = nil
				return operator.After(d)
			}
			ch := make(chan time.Time, 1)
			ch <- now
			return ch
		},
	})
	_, err := adapter.Restore(context.Background(), sourceInstance(),
		domain.RestoreRequest{NewProjectName: "dst", TargetProjectID: "dst"})
	return mock, reg, now.Sub(start), err
}

func TestRestoreFailsWhenItsPodsCannotBeScheduled(t *testing.T) {
	mock, reg, waited, err := restoreWithPods(t, pendingPod(corev1.PodReasonUnschedulable), time.Hour)

	if !errors.Is(err, ErrNotEnoughCapacity) || publicRestoreFailure(err) != ErrNotEnoughCapacity.Error() {
		t.Fatalf("got %v", err)
	}
	if waited < unschedulableRestoreLimit-10*time.Second || waited > unschedulableRestoreLimit+10*time.Second {
		t.Errorf("waited %s, want about %s", waited, unschedulableRestoreLimit)
	}
	if mock.Namespaces["org-dst"] || len(reg.calls) != 0 {
		t.Errorf("nothing may be left: ns=%v registered=%d", mock.Namespaces, len(reg.calls))
	}
}

// Room that frees up inside the bound lets the restore finish.
func TestRestoreWaitsForPodsScheduledLate(t *testing.T) {
	_, reg, _, err := restoreWithPods(t, pendingPod(corev1.PodReasonUnschedulable), 2*time.Minute)

	if err != nil || len(reg.calls) != 1 {
		t.Fatalf("got %v, registered %d", err, len(reg.calls))
	}
}

// A pod that is Pending for another reason was given a node, or has not been
// looked at, so it says nothing about room.
func TestRestoreIsNotRefusedForPodsPendingForAnotherReason(t *testing.T) {
	_, reg, waited, err := restoreWithPods(t, pendingPod("SchedulingGated"), 8*time.Minute)

	if err != nil || len(reg.calls) != 1 || waited < 8*time.Minute {
		t.Fatalf("got %v after %s", err, waited)
	}
}

// Failing to list pods proves nothing about room.
func TestRestoreKeepsWaitingWhenPodsCannotBeListed(t *testing.T) {
	mock := k8s.NewMockClient()
	adapter := newRestoreReadyAdapter(t, mock, &fakeRegistrar{})
	mock.GetPodsError = errors.New("apiserver unavailable")
	operator := reconcilingPoller(mock)
	polls := 0
	adapter.SetReadyPoller(provisioner.Poller{
		Interval: time.Minute, Timeout: 15 * time.Minute, Now: operator.Now,
		After: func(d time.Duration) <-chan time.Time {
			if polls++; polls < 8 {
				ch := make(chan time.Time, 1)
				ch <- time.Unix(0, 0)
				return ch
			}
			return operator.After(d)
		},
	})

	if _, err := adapter.Restore(context.Background(), sourceInstance(),
		domain.RestoreRequest{NewProjectName: "dst", TargetProjectID: "dst"}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
}

// The limit is for one unbroken stretch: pods placed in between start it again.
func TestRestoreCountsOnlyAnUnbrokenStretchWithoutANode(t *testing.T) {
	mock := k8s.NewMockClient()
	adapter := newRestoreReadyAdapter(t, mock, &fakeRegistrar{})
	stuck := map[string][]corev1.Pod{"org-dst": {pendingPod(corev1.PodReasonUnschedulable)}}
	mock.Pods = stuck
	operator := reconcilingPoller(mock)
	polls := 0
	adapter.SetReadyPoller(provisioner.Poller{
		Interval: time.Minute, Timeout: 15 * time.Minute, Now: operator.Now,
		After: func(d time.Duration) <-chan time.Time {
			switch polls++; {
			case polls == 4:
				mock.Pods = nil
			case polls == 5:
				mock.Pods = stuck
			case polls >= 9:
				return operator.After(d)
			}
			ch := make(chan time.Time, 1)
			ch <- time.Unix(0, 0)
			return ch
		},
	})

	if _, err := adapter.Restore(context.Background(), sourceInstance(),
		domain.RestoreRequest{NewProjectName: "dst", TargetProjectID: "dst"}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
}
