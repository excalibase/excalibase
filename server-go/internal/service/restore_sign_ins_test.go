package service

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// EXC-1292: what the step runs on the restored database.

var signInTables = []string{"refresh_tokens", "password_reset_tokens", "email_verification_tokens", "email_otps",
	"email_change_tokens", "auth_codes", "flow_states", "mfa_challenges"}

func TestEndAppSignInsDropsEverySignInAndLeavesTheAPIKeys(t *testing.T) {
	h, inst := accessHarness(t, &fakeRevocations{}, "")
	if err := h.svc.EndAppSignIns(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	batch := strings.Join(h.kube.ExecStdin, "\n")
	for _, table := range signInTables {
		if !strings.Contains(batch, "DELETE FROM auth."+table+";") {
			t.Errorf("auth.%s is kept:\n%s", table, batch)
		}
	}
	// A superuser's batch: a trigger of the customer's must not run in it, and a read-only default must not stop it.
	for _, want := range []string{"session_replication_role = replica", "default_transaction_read_only = off"} {
		if !strings.Contains(batch, want) {
			t.Errorf("the batch lacks %q", want)
		}
	}
	if strings.Contains(batch, "api_keys") {
		t.Errorf("the batch touches the API keys:\n%s", batch)
	}
}

func TestEndAppSignInsSaysSoWhenTheDatabaseRefuses(t *testing.T) {
	h, inst := accessHarness(t, &fakeRevocations{}, "")
	h.kube.ExecAnswerStdin = func(string) (string, error) { return "", errors.New("down") }
	if err := h.svc.EndAppSignIns(context.Background(), inst); err == nil {
		t.Fatal("want an error")
	}
	inst.DatabaseName = ""
	h.kube.ExecAnswerStdin = nil
	if err := h.svc.EndAppSignIns(context.Background(), inst); err == nil {
		t.Fatal("a project with no database name on record reported success")
	}
}

// A project restored into a new one loses the same sign-ins, and its source's API keys with them.
func TestANewProjectsRestoreEndsTheSameSignInsAndTheKeys(t *testing.T) {
	for _, table := range signInTables {
		if !strings.Contains(endUserSessionsRevokeSQL, "DELETE FROM auth."+table+";") {
			t.Errorf("auth.%s is kept", table)
		}
	}
	if !strings.Contains(endUserSessionsRevokeSQL, "UPDATE auth.api_keys SET revoked_at") {
		t.Error("the source's API keys are kept")
	}
}
