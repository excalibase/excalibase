package provisioner

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// A primary that does not wait for absent copies commits, whatever is connected.
func TestCanCommit_WhenSemiSyncStoppedWaiting(t *testing.T) {
	off := semiSyncRows("ON", 1, 0) + "\nRpl_semi_sync_master_status\tOFF\n"
	if ok, err := canCommit(off); err != nil || !ok {
		t.Errorf("status OFF: ok %v, err %v, want a commit", ok, err)
	}
	on := semiSyncRows("ON", 1, 0) + "\nRpl_semi_sync_master_status\tON\n"
	if ok, err := canCommit(on); err != nil || ok {
		t.Errorf("status ON with no copy: ok %v, err %v, want a wait", ok, err)
	}
}

func TestCopyLink_ReadsThePrimary(t *testing.T) {
	answer := semiSyncRows("ON", 1, 2) + "\nrpl_semi_sync_master_wait_no_slave\tON\nRpl_semi_sync_master_status\tON\n"
	mock := k8s.NewMockClient()
	mock.ExecAnswer = func([]string) (string, error) { return answer, nil }
	link, err := NewMySQLProvisioner(mock).CopyLink(context.Background(), "ns", "moco-x-mysql-0")
	if err != nil {
		t.Fatal(err)
	}
	if want := (CopyLink{WaitsForAbsentCopies: true, Connected: 2, Waiting: true}); link != want {
		t.Errorf("link = %+v, want %+v", link, want)
	}
}

func TestCopyLink_AnAnswerWithoutTheVariableIsAnError(t *testing.T) {
	mock := k8s.NewMockClient()
	mock.ExecAnswer = func([]string) (string, error) { return "", nil }
	if _, err := NewMySQLProvisioner(mock).CopyLink(context.Background(), "ns", "p"); err == nil {
		t.Error("an empty answer must not read as a state")
	}
}

func TestSetWaitForCopies_ReadsItBack(t *testing.T) {
	for name, c := range map[string]struct {
		wait   bool
		answer string
		ok     bool
	}{
		"off took":       {false, "0\n", true},
		"on took":        {true, "1\n", true},
		"off did not":    {false, "1\n", false},
		"nothing answer": {false, "", false},
	} {
		mock := k8s.NewMockClient()
		mock.ExecAnswer = func([]string) (string, error) { return c.answer, nil }
		err := NewMySQLProvisioner(mock).SetWaitForCopies(context.Background(), "ns", "p", c.wait)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// With every ordinary connection taken, MOCO's admin logs in on the admin port
// at the pod's own name.
func TestSetWaitForCopies_UsesTheAdminPortWhenConnectionsAreFull(t *testing.T) {
	mock := k8s.NewMockClient()
	var commands []string
	mock.ExecAnswer = func(cmd []string) (string, error) {
		joined := strings.Join(cmd, " ")
		commands = append(commands, joined)
		if !strings.Contains(joined, "-P33062") {
			return "", errors.New("exec: exit 1 (stderr: ERROR 1040 (HY000): Too many connections)")
		}
		return "0\n", nil
	}
	if err := NewMySQLProvisioner(mock).SetWaitForCopies(context.Background(), "ns", "moco-x-mysql-1", false); err != nil {
		t.Fatal(err)
	}
	last := commands[len(commands)-1]
	for _, part := range []string{"--protocol=tcp", "-h moco-x-mysql-1", "-P33062"} {
		if !strings.Contains(last, part) {
			t.Errorf("the second login lacks %q: %s", part, last)
		}
	}
}
