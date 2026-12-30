package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// psql exits 0 when its input ends early, so an answer counts only when the
// script printed its own last line. These fakes see the command and the script
// together, and add nothing to what they are told to answer.

type scriptPod struct {
	*k8s.MockClient
	answer func(cmd []string, stdin string) (string, error)
}

func (p scriptPod) ExecInPodStdin(_ context.Context, _, _, _ string, cmd []string, stdin string) (string, error) {
	return p.answer(cmd, stdin)
}

const storedVerifier = "SCRAM-SHA-256$4096:c2FsdA==$c3RvcmVk:c2VydmVy"

func readStoredVerifier(answer func([]string, string) (string, error)) (string, error) {
	kube := k8s.NewMockClient()
	kube.CRDs["ns/p-postgres"] = &unstructured.Unstructured{Object: map[string]any{
		"status": map[string]any{"currentPrimary": "p-postgres-1"}}}
	svc := &ProvisioningService{k8sClient: scriptPod{MockClient: kube, answer: answer}}
	inst := &domain.DatabaseInstance{Namespace: "ns", ProjectID: "p", DatabaseName: "app", Infra: domain.NewInfraNames("p")}
	return svc.storedOwnerVerifier(context.Background(), inst, "owner_app")
}

func measureRoom(answer func([]string, string) (string, error)) (int64, error) {
	guard := &DiskGuard{projects: &ProvisioningService{k8sClient: scriptPod{MockClient: k8s.NewMockClient(), answer: answer}}}
	return guard.reusableBytes(context.Background(), &domain.DatabaseInstance{Namespace: "ns", DatabaseName: "app"}, "p-1")
}

// endedEarly is a shell that exits 0 before the script's last line, having
// printed out.
func endedEarly(out string) func([]string, string) (string, error) {
	return func(cmd []string, _ string) (string, error) {
		if isProbe(cmd) {
			return "160004", nil
		}
		return out, nil
	}
}

func TestAStoredOwnerPasswordReadCutShortIsAFailure(t *testing.T) {
	got, err := readStoredVerifier(endedEarly(storedVerifier + "\n"))
	if !errors.Is(err, dbscript.ErrUnfinished) || got != "" {
		t.Fatalf("verifier %q, err %v", got, err)
	}
}

func TestAReusableRoomReadCutShortIsAFailure(t *testing.T) {
	got, err := measureRoom(endedEarly("reusable=8192\n"))
	if !errors.Is(err, dbscript.ErrUnfinished) || got != 0 {
		t.Fatalf("room %d, err %v", got, err)
	}
}

// The query goes on stdin, to a psql that stops on its first error, and only
// the answer above the end marker is read.
func TestTheStoredOwnerPasswordIsReadByAScriptThatStopsOnError(t *testing.T) {
	var command, script string
	got, err := readStoredVerifier(func(cmd []string, stdin string) (string, error) {
		command, script = strings.Join(cmd, " "), stdin
		return storedVerifier + "\n" + dbscript.Done + "\n", nil
	})
	if err != nil || got != storedVerifier {
		t.Fatalf("verifier %q, err %v", got, err)
	}
	if !strings.Contains(command, psqlStopOnError) || !strings.HasSuffix(command, "-f -") || strings.Contains(command, "rolpassword") {
		t.Errorf("command = %s", command)
	}
	if !strings.Contains(script, "rolpassword") || !strings.HasSuffix(script, ";\n\\echo "+dbscript.Done+"\n") {
		t.Errorf("script = %q", script)
	}
}

// A read that fails on 17 is run again with the owner's timeout off, and only
// the second answer counts.
func TestAStoredOwnerPasswordReadIsRunAgainPastTheOwnersTimeout(t *testing.T) {
	reads := 0
	got, err := readStoredVerifier(func(cmd []string, _ string) (string, error) {
		if isProbe(cmd) {
			return "170004", nil
		}
		reads++
		if !strings.Contains(strings.Join(cmd, " "), noTimeoutOption) {
			return "", errCutOff
		}
		return storedVerifier + "\n" + dbscript.Done + "\n", nil
	})
	if err != nil || got != storedVerifier || reads != 2 {
		t.Fatalf("verifier %q, reads %d, err %v", got, reads, err)
	}
}

// What a failed read says can become a log line, so no verifier is left in it.
func TestAFailedStoredOwnerPasswordReadNamesNoVerifier(t *testing.T) {
	_, err := readStoredVerifier(func([]string, string) (string, error) {
		return "", errors.New("psql exit 3: CONTEXT: " + storedVerifier)
	})
	if err == nil || strings.Contains(err.Error(), "c3RvcmVk") {
		t.Fatalf("err = %v", err)
	}
}

func TestAnOwnerWithNoStoredPasswordIsAFailure(t *testing.T) {
	for _, out := range []string{"", "md5abc\n"} {
		got, err := readStoredVerifier(endedEarly(out + dbscript.Done + "\n"))
		if err == nil || got != "" {
			t.Errorf("answer %q: verifier %q, err %v", out, got, err)
		}
	}
}

func TestAReusableRoomReadThatFailsMeasuresNothing(t *testing.T) {
	down := errors.New("exec refused")
	got, err := measureRoom(func([]string, string) (string, error) { return "reusable=8192\n", down })
	if !errors.Is(err, down) || got != 0 {
		t.Fatalf("room %d, err %v", got, err)
	}
}

func TestReusableRoomAddsUpEveryBatchOfAFinishedScript(t *testing.T) {
	got, err := measureRoom(endedEarly("reusable=8192\nreusable=16384\n" + dbscript.Done + "\n"))
	if err != nil || got != 24576 {
		t.Fatalf("room %d, err %v", got, err)
	}
}

// A shell that never answers ends with the caller's deadline, in both reads.
func TestAScriptReadThatHangsEndsWithTheCallersDeadline(t *testing.T) {
	hang := hungPod{k8s.NewMockClient()}
	hang.CRDs["ns/p-postgres"] = &unstructured.Unstructured{Object: map[string]any{
		"status": map[string]any{"currentPrimary": "p-postgres-1"}}}
	svc := &ProvisioningService{k8sClient: hang}
	inst := &domain.DatabaseInstance{Namespace: "ns", ProjectID: "p", DatabaseName: "app", Infra: domain.NewInfraNames("p")}
	for name, read := range map[string]func(context.Context) error{
		"stored password": func(ctx context.Context) error {
			_, err := svc.storedOwnerVerifier(ctx, inst, "owner_app")
			return err
		},
		"reusable room": func(ctx context.Context) error {
			_, err := (&DiskGuard{projects: svc}).reusableBytes(ctx, inst, "p-1")
			return err
		},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		ended := make(chan error, 1)
		go func() { ended <- read(ctx) }()
		select {
		case err := <-ended:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s: err = %v", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s: still waiting after the deadline", name)
		}
		cancel()
	}
}

// hungPod answers only when the caller gives up.
type hungPod struct{ *k8s.MockClient }

func (hungPod) ExecInPodStdin(ctx context.Context, _, _, _ string, _ []string, _ string) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}
