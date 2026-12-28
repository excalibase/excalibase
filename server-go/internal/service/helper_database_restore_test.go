package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// EXC-1371: a backup may hold no helper database, so a restore in place makes it before it ends.

func restoredForHelper(t *testing.T, exec func(stdin string) (string, error)) (*rotationHarness, *domain.DatabaseInstance) {
	t.Helper()
	h, inst := accessHarness(t, oneRevoked(), "")
	h.kube.ExecAnswerStdin = func(stdin string) (string, error) {
		if strings.Contains(stdin, "auth.api_keys") {
			return "revoked:0\n7\n", nil
		}
		return exec(stdin)
	}
	return h, inst
}

func answersEverything(string) (string, error) { return "", nil }

func TestARestoreInPlaceMakesTheHelperDatabase(t *testing.T) {
	for _, status := range []domain.ProvisioningStage{domain.StatusActive, domain.StatusRestoring} {
		t.Run(string(status), func(t *testing.T) {
			h, inst := restoredForHelper(t, answersEverything)
			// One an earlier restore left stopped reads RESTORING.
			inst.Status = string(status)

			if err := h.svc.ReapplyAccess(context.Background(), inst); err != nil {
				t.Fatal(err)
			}
			if helperScripts(h.kube.ExecStdin, createHelper) != 1 {
				t.Fatalf("sent %q", h.kube.ExecStdin)
			}
		})
	}
}

func TestARestoreStandsWhenTheHelperCannotBeMade(t *testing.T) {
	h, inst := restoredForHelper(t, func(stdin string) (string, error) {
		if strings.Contains(stdin, createHelper) {
			return "", errors.New("ERROR:  could not create directory: No space left on device")
		}
		return "", nil
	})

	if err := h.svc.ReapplyAccess(context.Background(), inst); err != nil {
		t.Fatalf("the restore failed: %v", err)
	}
	if helperScripts(h.kube.ExecStdin, createHelper) != 1 {
		t.Fatalf("sent %q", h.kube.ExecStdin)
	}
}

func TestARestoreAndThePassMakingTheHelperAtOnceIsNoFailure(t *testing.T) {
	made := 0
	h, inst := restoredForHelper(t, func(stdin string) (string, error) {
		if strings.Contains(stdin, createHelper) {
			if made++; made == 1 {
				return "", errors.New(`ERROR:  database "app_shadow" already exists`)
			}
		}
		return "", nil
	})

	if err := h.svc.ReapplyAccess(context.Background(), inst); err != nil || made != 2 {
		t.Fatalf("err %v after %d tries", err, made)
	}
}

func TestAProjectDeletedWhileARestoreMakesTheHelperDoesNotFailIt(t *testing.T) {
	asked := false
	var h *rotationHarness
	var inst *domain.DatabaseInstance
	h, inst = restoredForHelper(t, func(stdin string) (string, error) {
		if !strings.Contains(stdin, "'ready'") {
			return "", nil
		}
		asked = true
		if err := h.store.Delete(inst.ProjectID); err != nil {
			t.Error(err)
		}
		return "", errors.New("container is not running")
	})

	if err := h.svc.ReapplyAccess(context.Background(), inst); err != nil || !asked {
		t.Fatalf("err %v, asked %v", err, asked)
	}
}

// A server that stops answering holds the restore for the step's own limit at most.
func TestTheRestoresHelperStepHasItsOwnTimeLimit(t *testing.T) {
	h, inst := restoredForHelper(t, answersEverything)
	seen := &deadlines{MockClient: h.kube, seen: map[string]time.Time{}}
	h.svc.k8sClient = seen

	h.svc.restoreHelperDatabase(context.Background(), inst)

	if len(seen.seen) == 0 {
		t.Fatal("nothing was sent")
	}
	for _, at := range seen.seen {
		if left := time.Until(at); left <= 0 || left > reconcileTimeout {
			t.Errorf("time left %v", left)
		}
	}
}

// primaryReported is a cluster that names its primary, as one that is ready does.
type primaryReported struct{ *k8s.MockClient }

func (p primaryReported) GetCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
	found, err := p.MockClient.GetCRD(ctx, gvr, namespace, name)
	if err != nil || gvr != k8s.CNPGClusterGVR {
		return found, err
	}
	ready := found.DeepCopy()
	return ready, unstructured.SetNestedField(ready.Object, name+"-1", "status", "currentPrimary")
}

// Added to a project created empty, and then a second one: each database is its own server and gets its own.
func TestEveryDatabaseAddedToAProjectGetsAHelper(t *testing.T) {
	f := newContainerAddFixture(t)
	f.svc.k8sClient = primaryReported{f.mock}

	for want := 1; want <= 2; want++ {
		req := addPostgres()
		req.ProjectName = fmt.Sprintf("shop%d", want)
		if _, err := f.add(req); err != nil {
			t.Fatalf("add database %d: %v", want, err)
		}
		if got := helperScripts(f.mock.ExecStdin, createHelper); got != want {
			t.Fatalf("after database %d: helper made %d times", want, got)
		}
	}
}
