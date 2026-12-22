package service

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// EXC-1083: the superuser runs one fixed statement, in the project's database,
// and nothing at all for a name off the list.

func TestInstallPlatformExtensionRunsTheFixedStatementOnThePrimary(t *testing.T) {
	h := newMongoUsersHarness(t)

	if err := h.svc.InstallPlatformExtension(context.Background(), mongoProject, "appdb", "vector"); err != nil {
		t.Fatal(err)
	}
	if len(h.kube.ExecStdin) != 1 {
		t.Fatalf("%d statements sent", len(h.kube.ExecStdin))
	}
	if !strings.HasSuffix(h.kube.ExecStdin[0], "\nSET lock_timeout = '3s';\nCREATE EXTENSION IF NOT EXISTS vector SCHEMA public;\n") {
		t.Errorf("sent %q", h.kube.ExecStdin[0])
	}
	if !containsCall(h.kube.Calls, "ExecInPod:"+mongoPrimary) {
		t.Errorf("not on the primary: %v", h.kube.Calls)
	}
	command := h.kube.ExecCommands[len(h.kube.ExecCommands)-1]
	if !strings.Contains(command, "psql -U postgres --dbname=dbname='appdb'") {
		t.Errorf("command %q", command)
	}
}

func TestPlatformExtensionRefusalsRunNothing(t *testing.T) {
	h := newMongoUsersHarness(t)
	ctx := context.Background()

	for _, name := range []string{"dblink", "citext", "earthdistance", "documentdb", "vector; DROP ROLE x"} {
		if err := h.svc.InstallPlatformExtension(ctx, mongoProject, "appdb", name); !errors.Is(err, ErrExtensionNotPlatform) {
			t.Errorf("install %q: %v", name, err)
		}
		if err := h.svc.RemovePlatformExtension(ctx, mongoProject, "appdb", name, true); !errors.Is(err, ErrExtensionNotPlatform) {
			t.Errorf("remove %q: %v", name, err)
		}
	}
	// No database named would mean psql's default one, not the customer's.
	if err := h.svc.InstallPlatformExtension(ctx, mongoProject, "", "vector"); err == nil {
		t.Error("install with no database: no error")
	}
	if len(h.kube.ExecStdin) != 0 {
		t.Errorf("statements sent: %v", h.kube.ExecStdin)
	}
}

func TestRemovePlatformExtensionSaysWhenObjectsDependOnIt(t *testing.T) {
	h := newMongoUsersHarness(t)
	h.kube.ExecError[mongoPrimary] = errors.New("exec: exit 3 (stderr: ERROR:  cannot drop extension vector because other objects depend on it)")

	err := h.svc.RemovePlatformExtension(context.Background(), mongoProject, "appdb", "vector", false)

	if !errors.Is(err, ErrExtensionInUse) {
		t.Errorf("err %v, want ErrExtensionInUse", err)
	}
}

// A cascade drop waits for the customer's own tables; it must give up rather
// than queue every later query behind it.
func TestPlatformExtensionStatementsDoNotWaitForALockForever(t *testing.T) {
	h := newMongoUsersHarness(t)
	ctx := context.Background()
	if err := h.svc.RemovePlatformExtension(ctx, mongoProject, "appdb", "vector", true); err != nil {
		t.Fatal(err)
	}
	sent := h.kube.ExecStdin[0]
	bound := strings.Index(sent, "SET lock_timeout = '3s';\n")
	if bound < 0 || bound > strings.Index(sent, "DROP EXTENSION") {
		t.Errorf("sent %q", sent)
	}

	h.kube.ExecError[mongoPrimary] = errors.New("exec: exit 3 (stderr: ERROR:  canceling statement due to lock timeout)")
	if err := h.svc.RemovePlatformExtension(ctx, mongoProject, "appdb", "vector", true); !errors.Is(err, ErrExtensionBusy) {
		t.Errorf("err %v, want ErrExtensionBusy", err)
	}
}
