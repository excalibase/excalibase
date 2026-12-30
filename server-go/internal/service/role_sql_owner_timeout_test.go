package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// An owner may set transaction_timeout on the database it owns (EXC-1400). Every
// pinned call into that database has to turn it off, and the question that says
// whether the server has the setting must not be asked where the owner's counts.

const noTimeoutOption = "-c transaction_timeout=0"

var errCutOff = errors.New("psql exit 2: FATAL:  terminating connection due to transaction timeout")

// ownersServer is a server of one version whose owner set transaction_timeout:
// from 17 on, a call into the project's database that leaves it on is cut off.
type ownersServer struct {
	version string
	// lockOnce makes the first role script meet a held lock.
	lockOnce bool
	sent     []string
	versions int
}

func (o *ownersServer) exec(ctx context.Context, cmd []string, stdin string) (string, error) {
	if isProbe(cmd) {
		o.versions++
		return o.version, nil
	}
	joined := strings.Join(cmd, " ")
	o.sent = append(o.sent, joined)
	if o.version >= "170000" && !strings.Contains(joined, noTimeoutOption) {
		return "", errCutOff
	}
	switch {
	case stdin != "" && o.lockOnce:
		o.lockOnce = false
		return "", errors.New("ERROR:  55P03: canceling statement due to lock timeout")
	case stdin != "":
		return (&scriptedExecer{}).exec(ctx, cmd, stdin)
	case strings.Contains(joined, probeAuthTag):
		return probeAnswer("f"), nil
	}
	return "f", nil
}

// everyPinnedCall runs the repair, with a lock to clear, and both questions
// about the platform's roles.
func everyPinnedCall(t *testing.T, o *ownersServer) {
	t.Helper()
	ctx := context.Background()
	o.lockOnce = true
	if err := runSuperuserRoleSQL(ctx, o.exec, "app", "SELECT 1;"); err != nil {
		t.Errorf("repair: %v", err)
	}
	if _, err := appReachesAuth(ctx, o.exec, "app"); err != nil {
		t.Errorf("auth question: %v", err)
	}
	inst := &domain.DatabaseInstance{DatabaseName: "app", Username: "owner_app"}
	if _, err := probePlatform(ctx, o.exec, inst); err != nil {
		t.Errorf("platform question: %v", err)
	}
}

func TestEveryPinnedCallTurnsTheOwnersTransactionTimeoutOff(t *testing.T) {
	o := &ownersServer{version: "170004"}
	everyPinnedCall(t, o)
	terminated := false
	for _, cmd := range o.sent {
		if strings.Contains(cmd, "pg_terminate_backend") {
			terminated = strings.Contains(cmd, noTimeoutOption)
		}
	}
	if !terminated {
		t.Errorf("the lock holder is not ended past the owner's timeout: %v", o.sent)
	}
}

func TestNoPinnedCallNamesTransactionTimeoutBefore17(t *testing.T) {
	for _, version := range []string{"160004", ""} {
		o := &ownersServer{version: version}
		everyPinnedCall(t, o)
		for _, cmd := range o.sent {
			if strings.Contains(cmd, "transaction_timeout") {
				t.Errorf("version %q: a setting the server may not have is named: %s", version, cmd)
			}
		}
	}
}

// A question that answers costs one call: the version is not asked for it.
func TestAQuestionThatAnswersAsksNoVersion(t *testing.T) {
	o := &ownersServer{version: "160004"}
	if _, err := appReachesAuth(context.Background(), o.exec, "app"); err != nil {
		t.Fatal(err)
	}
	if o.versions != 0 || len(o.sent) != 1 {
		t.Fatalf("version questions %d, calls %d", o.versions, len(o.sent))
	}
}

// A question that fails for another reason is repeated once at most and keeps
// its error.
func TestAQuestionThatKeepsFailingIsAskedTwiceAtMost(t *testing.T) {
	down := errors.New("exec refused")
	for version, want := range map[string]int{"170004": 2, "160004": 1, "": 1} {
		calls := 0
		exec := func(_ context.Context, cmd []string, _ string) (string, error) {
			if isProbe(cmd) {
				return version, nil
			}
			calls++
			return "", down
		}
		if _, err := appReachesAuth(context.Background(), exec, "app"); !errors.Is(err, down) || calls != want {
			t.Errorf("version %q: calls %d want %d, err %v", version, calls, want, err)
		}
	}
}

func TestTheVersionIsNeverAskedInTheProjectsOwnDatabase(t *testing.T) {
	for database, asked := range map[string]string{"app": "dbname='postgres'", "postgres": "dbname='template1'", "template1": "dbname='postgres'"} {
		e := &scriptedExecer{outputs: []string{"170004"}}
		if got := probeServerVersionNum(context.Background(), e.exec, database); got != 170004 {
			t.Fatalf("%s: version = %d", database, got)
		}
		if cmd := strings.Join(e.calls[0], " "); !strings.Contains(cmd, asked) {
			t.Errorf("project database %q: want %s, asked with %s", database, asked, cmd)
		}
	}
}

func TestReaderFenceQuestionTurnsTheOwnersTransactionTimeoutOff(t *testing.T) {
	quickFencePolling(t)
	h, access := previewDatabaseHarness(t)
	previous := h.kube.ExecAnswer
	h.kube.ExecAnswer = func(cmd []string) (string, error) {
		joined := strings.Join(cmd, " ")
		if strings.Contains(joined, "server_version_num") {
			return "170004", nil
		}
		if strings.Contains(joined, readerFenceProbeTag) {
			if !strings.Contains(joined, noTimeoutOption) {
				return "", errCutOff
			}
			return "true", nil
		}
		return previous(cmd)
	}
	if _, err := access.Grant(context.Background(), rotProject, testPreviewDatabaseID); err != nil {
		t.Fatalf("Grant: %v", err)
	}
}

func TestStoredOwnerPasswordQuestionTurnsTheOwnersTransactionTimeoutOff(t *testing.T) {
	sim := newOwnerRoleSim(t, appBootstrap())
	sim.h.kube.ExecAnswer = func(cmd []string) (string, error) {
		if isProbe(cmd) {
			return "170004", nil
		}
		return sim.answer(cmd)
	}
	sim.h.svc.k8sClient = ownerCutsReads{sim.h.kube}
	sim.reset(t)
	if sim.rehashes != 1 {
		t.Fatalf("the reset answered without seeing the re-hash (%d)", sim.rehashes)
	}
}

// ownerCutsReads is a pod on 17 whose owner cuts off a read of the stored
// password that leaves transaction_timeout on.
type ownerCutsReads struct{ *k8s.MockClient }

func (o ownerCutsReads) ExecInPodStdin(ctx context.Context, namespace, pod, container string, cmd []string, stdin string) (string, error) {
	if strings.Contains(stdin, "rolpassword") && !strings.Contains(strings.Join(cmd, " "), noTimeoutOption) {
		return "", errCutOff
	}
	return o.MockClient.ExecInPodStdin(ctx, namespace, pod, container, cmd, stdin)
}

// The question fails: nothing is guessed, the repair's own failure is returned
// and no customer backend is ended for it.
func TestVersionQuestionThatFailsEndsNoBackendAndReportsTheRepair(t *testing.T) {
	cut := errors.New("psql exit 1: FATAL:  terminating connection due to transaction timeout")
	e := &scriptedExecer{errs: []error{errors.New("psql exit 2: could not connect"), cut}}
	err := runSuperuserRoleSQL(context.Background(), e.exec, "app", "SELECT 1;")
	if !errors.Is(err, cut) {
		t.Fatalf("err = %v", err)
	}
	if len(e.calls) != 2 || strings.Contains(strings.Join(e.calls[1], " "), "transaction_timeout") {
		t.Fatalf("calls = %v", e.calls)
	}
}

func TestVersionQuestionThatHangsEndsWithTheCallersDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	hang := func(ctx context.Context, _ []string, _ string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	if err := runSuperuserRoleSQL(ctx, hang, "app", "SELECT 1;"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}

func TestReusableRoomQuestionTurnsTheOwnersTransactionTimeoutOff(t *testing.T) {
	kube := k8s.NewMockClient()
	var measured string
	kube.ExecAnswer = func(cmd []string) (string, error) {
		joined := strings.Join(cmd, " ")
		if strings.Contains(joined, "server_version_num") {
			return "170004", nil
		}
		if !strings.Contains(joined, noTimeoutOption) {
			return "", errCutOff
		}
		measured = joined
		return "", nil
	}
	guard := &DiskGuard{projects: &ProvisioningService{k8sClient: kube}}
	inst := &domain.DatabaseInstance{Namespace: "ns", DatabaseName: "app"}
	if _, err := guard.reusableBytes(context.Background(), inst, "p-1"); err != nil {
		t.Fatalf("measure: %v", err)
	}
	if measured == "" {
		t.Fatal("nothing was measured")
	}
}

// Two repairs of one project never run together: the second finds it held.
func TestASecondRepairOfAHeldProjectSendsNothing(t *testing.T) {
	h := newRotationHarness(t)
	h.seedPreSchedulerCluster(t)
	_, release, err := h.svc.holdProject(context.Background(), rotProject, OperationRoleReconcile, requireActive)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	h.svc.ReconcileProjectRoles(context.Background())
	if len(h.kube.ExecStdin) != 0 {
		t.Fatalf("role SQL ran beside the first repair: %d scripts", len(h.kube.ExecStdin))
	}
}
