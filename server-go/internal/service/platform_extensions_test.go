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
	// The project's database, then its helper (EXC-1371).
	if len(h.kube.ExecStdin) != 2 {
		t.Fatalf("%d statements sent", len(h.kube.ExecStdin))
	}
	// One transaction: the path is set before the fixed statement, never public.
	assertInOrder(t, h.kube.ExecStdin[0],
		"BEGIN;", "SET LOCAL lock_timeout = '3s';", "CREATE SCHEMA extensions",
		"SET LOCAL search_path = extensions, pg_catalog, pg_temp;",
		"CREATE EXTENSION IF NOT EXISTS vector SCHEMA extensions;", "SET search_path FROM CURRENT", "COMMIT;")
	if strings.Contains(h.kube.ExecStdin[0], "SCHEMA public") {
		t.Errorf("sent %q", h.kube.ExecStdin[0])
	}
	if !containsCall(h.kube.Calls, "ExecInPod:"+mongoPrimary) {
		t.Errorf("not on the primary: %v", h.kube.Calls)
	}
	command := strings.Join(h.kube.ExecCommands, "\n")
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
	assertInOrder(t, h.kube.ExecStdin[0], "BEGIN;", "SET LOCAL lock_timeout = '3s';",
		"SET LOCAL search_path = extensions, pg_catalog, pg_temp;", "DROP EXTENSION IF EXISTS vector CASCADE;", "COMMIT;")

	h.kube.ExecError[mongoPrimary] = errors.New("exec: exit 3 (stderr: ERROR:  canceling statement due to lock timeout)")
	if err := h.svc.RemovePlatformExtension(ctx, mongoProject, "appdb", "vector", true); !errors.Is(err, ErrExtensionBusy) {
		t.Errorf("err %v, want ErrExtensionBusy", err)
	}
}

func assertInOrder(t *testing.T, sent string, parts ...string) {
	t.Helper()
	at := 0
	for _, part := range parts {
		found := strings.Index(sent[at:], part)
		if found < 0 {
			t.Errorf("%q is missing or out of order in %q", part, sent)
			return
		}
		at += found + len(part)
	}
}

func TestInstallPlatformExtensionSaysWhenTheSchemaIsTaken(t *testing.T) {
	h := newMongoUsersHarness(t)
	h.kube.ExecError[mongoPrimary] = errors.New("exec: exit 3 (stderr: ERROR:  the schema extensions is not the platform's)")

	err := h.svc.InstallPlatformExtension(context.Background(), mongoProject, "appdb", "vector")

	if !errors.Is(err, ErrExtensionSchemaTaken) {
		t.Errorf("err %v, want ErrExtensionSchemaTaken", err)
	}
}
