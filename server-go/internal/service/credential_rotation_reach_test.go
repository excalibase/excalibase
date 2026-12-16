package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// A database the platform cannot reach is found out before anything changes: the password is not altered
// through the exec path (which does not need the network) and a pending record is not left behind, so the
// customer's recorded password still opens the database and a retry starts clean. One probe, not two.
func TestRotateCredentialsChangesNothingWhenTheDatabaseCannotBeReached(t *testing.T) {
	h := newRotationHarness(t)
	h.verifier.accept = func(string, string) error {
		return fmt.Errorf(namedFormat, ErrDatabaseUnavailable, "rotated credential did not open the project database")
	}

	_, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if !errors.Is(err, ErrDatabaseUnavailable) {
		t.Fatalf("got %v, want ErrDatabaseUnavailable", err)
	}
	if len(h.kube.ExecStdin) != 0 {
		t.Errorf("the password was altered with the database unreachable: %d statements", len(h.kube.ExecStdin))
	}
	if pending := h.pendingPaths(t); len(pending) != 0 {
		t.Errorf("a pending credential was left behind: %v", pending)
	}
	if h.verifier.calls != 1 {
		t.Errorf("%d probes, want 1 (each waits out its own timeout)", h.verifier.calls)
	}
}

// A recorded password the database refuses is no reason to stop: a rotation is how a stale record is mended.
func TestRotateCredentialsStillRunsWhenTheRecordedPasswordIsWrong(t *testing.T) {
	h := newRotationHarness(t)
	h.verifier.accept = func(username, password string) error {
		if password == testutil.FixturePassword(username) {
			return errors.New("authentication failed")
		}
		return nil
	}
	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatalf("a wrong recorded password stopped the rotation: %v", err)
	}
}

// Only the role whose check fails is held back: the roles rotated before it stay rotated and the message says so.
func TestRotateCredentialsNamesTheRoleItDidNotChange(t *testing.T) {
	h := newRotationHarness(t)
	h.verifier.accept = func(username, password string) error {
		if username == roleApp && password == testutil.FixturePassword(roleApp) {
			return fmt.Errorf(namedFormat, ErrDatabaseUnavailable, "gone")
		}
		return nil
	}

	_, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if !errors.Is(err, ErrDatabaseUnavailable) || !strings.Contains(err.Error(), roleApp+" password was not changed") {
		t.Fatalf("got %v", err)
	}
	if h.vault.data[rotAuthCurrent]["password"] == testutil.FixturePassword(roleAuthAdmin) {
		t.Error("the role before it should have been rotated")
	}
	if h.vault.data[rotAppCurrent]["password"] != testutil.FixturePassword(roleApp) {
		t.Error("the role that could not be reached was changed")
	}
	for _, path := range h.pendingPaths(t) {
		if strings.HasSuffix(path, "/"+roleApp) {
			t.Errorf("a pending record was left for %s", path)
		}
	}
	if got := passwordStatements(h.kube.ExecStdin); got != 1 {
		t.Errorf("%d password statements ran, want only the first role's", got)
	}
}
