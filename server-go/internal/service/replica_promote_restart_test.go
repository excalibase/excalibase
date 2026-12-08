package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-956, found on a real cluster: CloudNativePG restarts the database once more after the cluster is switched off
// replica mode, so the first statements that follow can meet "the database system is shutting down". That is a
// moment, not a failure: the promotion waits it out instead of ending as unfinished.
func TestPromoteReplica_WaitsOutTheRestartThatFollowsTheSwitch(t *testing.T) {
	for _, restarting := range []string{"the database system is shutting down", "the database system is starting up", "the database system is not yet accepting connections", `unable to upgrade connection: container not found ("postgres")`,
		`connection to server on socket "/controller/run/.s.PGSQL.5432" failed: No such file or directory`,
		`connection to server on socket "/controller/run/.s.PGSQL.5432" failed: Connection refused`} {
		t.Run(restarting, func(t *testing.T) {
			p := newPromotable(t)
			var refused atomic.Int32
			p.kube.ExecAnswerStdin = func(stdin string) (string, error) {
				if strings.Contains(stdin, "rolreplication") && refused.Add(1) <= 2 {
					return "", errors.New("exec: command terminated with exit code 2 (stderr: psql: error: FATAL:  " + restarting + ")")
				}
				return "", nil
			}
			if _, err := p.promote(t); err != nil {
				t.Fatalf("the promotion ended on a restart that passes: %v", err)
			}
			if refused.Load() < 3 {
				t.Errorf("the statement ran %d times: it was not retried", refused.Load())
			}
		})
	}
}

func TestPromoteReplica_DoesNotRetryAnErrorThatIsNotARestart(t *testing.T) {
	p := newPromotable(t)
	var tried atomic.Int32
	p.kube.ExecAnswerStdin = func(stdin string) (string, error) {
		if strings.Contains(stdin, "rolreplication") {
			tried.Add(1)
			return "", errors.New(`psql: ERROR:  permission denied for table pg_authid`)
		}
		return "", nil
	}
	if _, err := p.promote(t); err == nil {
		t.Fatal("a refusal that is not a restart was swallowed")
	}
	if tried.Load() != 1 {
		t.Errorf("the statement ran %d times, want 1", tried.Load())
	}
}

// healingKube reports the cluster as not healthy for its first reads after the switch, the way CloudNativePG does
// while it restarts the instance, and notes how many of those reads were still to come when a statement first ran.
type healingKube struct {
	*k8s.MockClient
	switched    atomic.Bool
	unhealthy   atomic.Int32
	unobserved  atomic.Int32
	leftAtFirst atomic.Int32
	leftUnseen  atomic.Int32
	ran         atomic.Bool
}

func (k *healingKube) UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) error {
	k.switched.Store(true)
	return k.MockClient.UpdateCRD(ctx, gvr, namespace, obj)
}

func (k *healingKube) GetCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
	cluster, err := k.MockClient.GetCRD(ctx, gvr, namespace, name)
	if err == nil && k.switched.Load() && k.unhealthy.Add(-1) >= 0 {
		cluster = cluster.DeepCopy()
		_ = unstructured.SetNestedField(cluster.Object, "Waiting for the instances to become active", "status", "phase")
	} else if err == nil && k.switched.Load() && k.unobserved.Add(-1) >= 0 {
		// Healthy, every instance ready, but the operator has not yet looked at the spec just written.
		cluster = cluster.DeepCopy()
		_ = unstructured.SetNestedField(cluster.Object, int64(2), "metadata", "generation")
		_ = unstructured.SetNestedSlice(cluster.Object, []interface{}{map[string]interface{}{"type": "Ready", "status": "True", "observedGeneration": int64(1)}}, "status", "conditions")
	}
	return cluster, err
}

func (k *healingKube) ExecInPodStdin(ctx context.Context, namespace, pod, container string, cmd []string, stdin string) (string, error) {
	if k.ran.CompareAndSwap(false, true) {
		k.leftAtFirst.Store(max(k.unhealthy.Load(), 0))
		k.leftUnseen.Store(max(k.unobserved.Load(), 0))
	}
	return k.MockClient.ExecInPodStdin(ctx, namespace, pod, container, cmd, stdin)
}

func TestPromoteReplica_WaitsUntilTheClusterIsHealthyBeforeTheLaterSteps(t *testing.T) {
	p := newPromotable(t)
	replicaPromoteWait = 5 * time.Second
	kube := &healingKube{MockClient: p.kube}
	kube.unhealthy.Store(8)
	p.svc.k8sClient = kube
	if _, err := p.promote(t); err != nil {
		t.Fatal(err)
	}
	if left := kube.leftAtFirst.Load(); left > 0 {
		t.Errorf("a statement ran while the cluster still reported itself restarting (%d unhealthy reads were left)", left)
	}
}

func TestAfterRestart_RunsEachTryUnderItsOwnTimeLimitAndStopsWhenTheRunIsCancelled(t *testing.T) {
	p := newPromotable(t)
	ctx, cancel := context.WithCancel(context.Background())
	var limited bool
	_ = p.svc.afterRestart(ctx, "step", func(stepCtx context.Context) error {
		_, limited = stepCtx.Deadline()
		return nil
	})
	if !limited {
		t.Error("the step ran without the wait's time limit")
	}
	cancel()
	err := p.svc.afterRestart(ctx, "step", func(context.Context) error { return errors.New("the database system is starting up") })
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled run kept retrying: %v", err)
	}
}

// The verifier's own word for a database that is not there to answer is what the promotion retries on, wrapped
// as it is by the rotation; its other refusals, and a connection string that cannot be built, are final.
func TestPromoteReplica_RetriesOnTheVerifiersUnavailableErrorOnly(t *testing.T) {
	unavailable := fmt.Errorf("rotate the login: %w", errors.Join(errors.New("alter"), fmt.Errorf("%w: excalibase_app", ErrDatabaseUnavailable)))
	for name, tc := range map[string]struct {
		err   error
		tries int32
	}{
		"unavailable":         {unavailable, 3},
		"wrong password":      {errors.New("rotated excalibase_app credential did not open the project database"), 1},
		"bad connection text": {errors.New("open project database as excalibase_app: connection could not be established"), 1},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPromotable(t)
			var tried atomic.Int32
			err := p.svc.afterRestart(context.Background(), "step", func(context.Context) error {
				if tried.Add(1) < 3 {
					return tc.err
				}
				return nil
			})
			if tc.tries == 3 && err != nil || tc.tries == 1 && err == nil {
				t.Errorf("err = %v after %d tries", err, tried.Load())
			}
			if tried.Load() != tc.tries {
				t.Errorf("tried %d times, want %d", tried.Load(), tc.tries)
			}
		})
	}
}

// A replica cluster already reads healthy and fully ready when its switch is written, so health alone can be the
// state from before the operator saw the change: the promotion waits for the operator to have observed the
// generation it wrote.
func TestPromoteReplica_WaitsUntilTheOperatorHasObservedTheSwitch(t *testing.T) {
	p := newPromotable(t)
	replicaPromoteWait = 5 * time.Second
	kube := &healingKube{MockClient: p.kube}
	kube.unobserved.Store(8)
	p.svc.k8sClient = kube
	if _, err := p.promote(t); err != nil {
		t.Fatal(err)
	}
	if left := kube.leftUnseen.Load(); left > 0 {
		t.Errorf("a statement ran on a cluster whose newest spec the operator had not observed (%d reads were left)", left)
	}
}
