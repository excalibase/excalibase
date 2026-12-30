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

// pinnedCalls runs each caller of a pinned connection against a server of one
// version and returns the commands it sent, the version question left out.
func pinnedCalls(t *testing.T, version string) map[string]string {
	t.Helper()
	sent := map[string]string{}
	record := func(name string, fail map[int]error) roleSQLExecer {
		e := &scriptedExecer{}
		n := 0
		return func(ctx context.Context, cmd []string, stdin string) (string, error) {
			out, err := e.exec(ctx, cmd, stdin)
			if isProbe(cmd) {
				return version, nil
			}
			n++
			sent[name+" "+string(rune('0'+n))] = strings.Join(cmd, " ")
			if fail[n] != nil {
				return out, fail[n]
			}
			switch {
			case strings.Contains(strings.Join(cmd, " "), probeAuthTag):
				return probeAnswer("f"), err
			case stdin == "":
				return "f", err
			}
			return out, err
		}
	}
	ctx := context.Background()
	lock := map[int]error{1: errors.New("ERROR:  55P03: canceling statement due to lock timeout")}
	if err := runSuperuserRoleSQL(ctx, record("repair", lock), "app", "SELECT 1;"); err != nil {
		t.Fatalf("repair: %v", err)
	}
	if _, err := appReachesAuth(ctx, record("auth question", nil), "app"); err != nil {
		t.Fatalf("auth question: %v", err)
	}
	inst := &domain.DatabaseInstance{DatabaseName: "app", Username: "owner_app"}
	if _, err := probePlatform(ctx, record("platform question", nil), inst); err != nil {
		t.Fatalf("platform question: %v", err)
	}
	return sent
}

func TestEveryPinnedCallTurnsTheOwnersTransactionTimeoutOff(t *testing.T) {
	sent := pinnedCalls(t, "170004")
	// attempt, terminate, retry, and the two questions
	if len(sent) != 5 {
		t.Fatalf("calls = %d, want 5: %v", len(sent), sent)
	}
	for name, cmd := range sent {
		if !strings.Contains(cmd, noTimeoutOption) {
			t.Errorf("%s leaves the owner's transaction_timeout on: %s", name, cmd)
		}
	}
}

func TestNoPinnedCallNamesTransactionTimeoutBefore17(t *testing.T) {
	for _, version := range []string{"160004", "not a number", ""} {
		for name, cmd := range pinnedCalls(t, version) {
			if strings.Contains(cmd, "transaction_timeout") {
				t.Errorf("version %q: %s names a setting the server may not have: %s", version, name, cmd)
			}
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
	var asked string
	h.kube.ExecAnswer = func(cmd []string) (string, error) {
		joined := strings.Join(cmd, " ")
		if strings.Contains(joined, "server_version_num") {
			return "170004", nil
		}
		if strings.Contains(joined, readerFenceProbeTag) {
			asked = joined
			return "true", nil
		}
		return previous(cmd)
	}
	if _, err := access.Grant(context.Background(), rotProject, testPreviewDatabaseID); err != nil {
		t.Fatalf("Grant: %v", err)
	}
	if !strings.Contains(asked, noTimeoutOption) {
		t.Fatalf("the question leaves the owner's transaction_timeout on: %s", asked)
	}
}

func TestStoredOwnerPasswordQuestionTurnsTheOwnersTransactionTimeoutOff(t *testing.T) {
	sim := newOwnerRoleSim(t, appBootstrap())
	var asked []string
	sim.h.kube.ExecAnswer = func(cmd []string) (string, error) {
		joined := strings.Join(cmd, " ")
		if strings.Contains(joined, "server_version_num") {
			return "170004", nil
		}
		if strings.Contains(joined, "rolpassword") {
			asked = append(asked, joined)
		}
		return sim.answer(cmd)
	}
	sim.reset(t)
	if len(asked) == 0 {
		t.Fatal("the stored password was never read")
	}
	for _, cmd := range asked {
		if !strings.Contains(cmd, noTimeoutOption) {
			t.Fatalf("the question leaves the owner's transaction_timeout on: %s", cmd)
		}
	}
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
		measured = joined
		return "", nil
	}
	guard := &DiskGuard{projects: &ProvisioningService{k8sClient: kube}}
	inst := &domain.DatabaseInstance{Namespace: "ns", DatabaseName: "app"}
	if _, err := guard.reusableBytes(context.Background(), inst, "p-1"); err != nil {
		t.Fatalf("measure: %v", err)
	}
	if !strings.Contains(measured, noTimeoutOption) {
		t.Fatalf("the measure leaves the owner's transaction_timeout on: %s", measured)
	}
}
