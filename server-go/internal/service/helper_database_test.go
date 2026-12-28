package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
)

// EXC-1371: every running Postgres project gets its helper database from the
// pass that runs at start and on a timer.

const createHelper = "CREATE DATABASE %I OWNER %I"

func helperScripts(sent []string, fragment string) (n int) {
	for _, stdin := range sent {
		if strings.Contains(stdin, fragment) {
			n++
		}
	}
	return n
}

func TestHelperPassCreatesItForAnExistingProject(t *testing.T) {
	h := newMongoUsersHarness(t)

	if failed := h.svc.ReconcileHelperDatabases(context.Background()); len(failed) != 0 {
		t.Fatal(failed)
	}
	if helperScripts(h.kube.ExecStdin, createHelper) != 1 {
		t.Fatalf("sent %q", h.kube.ExecStdin)
	}
	if !containsCall(h.kube.Calls, "ExecInPod:"+mongoPrimary) {
		t.Errorf("not on the primary: %v", h.kube.Calls)
	}
}

func TestHelperPassLeavesOtherProjectsAlone(t *testing.T) {
	for name, change := range map[string]func(*domain.DatabaseInstance){
		"paused":      func(i *domain.DatabaseInstance) { i.Status = string(domain.StatusPaused) },
		"mysql":       func(i *domain.DatabaseInstance) { i.DBType = domain.MySQL },
		"no database": func(i *domain.DatabaseInstance) { i.DatabaseName = "" },
		"no owner":    func(i *domain.DatabaseInstance) { i.Username = "" },
	} {
		t.Run(name, func(t *testing.T) {
			h := newMongoUsersHarness(t)
			inst, err := h.store.FindByProjectID(mongoProject)
			if err != nil {
				t.Fatal(err)
			}
			change(inst)
			if err := h.store.Update(inst); err != nil {
				t.Fatal(err)
			}
			if failed := h.svc.ReconcileHelperDatabases(context.Background()); len(failed) != 0 || len(h.kube.ExecStdin) != 0 {
				t.Errorf("failed %v, sent %q", failed, h.kube.ExecStdin)
			}
		})
	}
}

// A full disk, or a server that went away half way: said, and done next pass.
func TestHelperPassTriesAgainAfterAFailure(t *testing.T) {
	h := newMongoUsersHarness(t)
	h.kube.ExecError[mongoPrimary] = errors.New("ERROR:  could not create directory: No space left on device")

	if failed := h.svc.ReconcileHelperDatabases(context.Background()); len(failed) != 1 {
		t.Fatalf("failed %v", failed)
	}
	delete(h.kube.ExecError, mongoPrimary)
	if failed := h.svc.ReconcileHelperDatabases(context.Background()); len(failed) != 0 || helperScripts(h.kube.ExecStdin, createHelper) != 1 {
		t.Fatalf("second pass: %v %q", failed, h.kube.ExecStdin)
	}
}

func TestHelperCreatedByAnotherAtTheSameTimeIsNoFailure(t *testing.T) {
	calls := 0
	run := func(_ context.Context, _, input string) (string, error) {
		if !strings.Contains(input, createHelper) {
			return "", nil
		}
		calls++
		if calls == 1 {
			return "", errors.New(`ERROR:  database "app_shadow" already exists`)
		}
		return "", nil
	}
	if err := ensureHelperDatabase(context.Background(), run, "app", "app"); err != nil || calls != 2 {
		t.Fatalf("err %v after %d runs", err, calls)
	}
}

func TestHelperGetsThePlatformExtensionsOfTheProjectDatabase(t *testing.T) {
	var installed []string
	run := func(_ context.Context, database, input string) (string, error) {
		if database == "shop" {
			return "plpgsql\npg_stat_statements\nvector\npostgis\n", nil
		}
		if strings.Contains(input, "CREATE EXTENSION") {
			installed = append(installed, database+": "+input)
		}
		return "", nil
	}
	if err := ensureHelperDatabase(context.Background(), run, "shop", "app"); err != nil {
		t.Fatal(err)
	}
	if len(installed) != 2 || !strings.HasPrefix(installed[0], "shop_shadow: ") ||
		!strings.Contains(installed[0], "vector SCHEMA extensions") || !strings.Contains(installed[1], "postgis") {
		t.Fatalf("installed %q", installed)
	}
}

// A name somebody else holds: nothing is installed into it.
func TestHelperNameHeldByAnotherOwnerIsLeftAlone(t *testing.T) {
	sent := 0
	run := func(_ context.Context, _, input string) (string, error) {
		sent++
		if !strings.Contains(input, createHelper) {
			return "", nil
		}
		return "", errors.New("ERROR:  the helper database name is taken")
	}
	// One read, one refused write, and nothing after it.
	if err := ensureHelperDatabase(context.Background(), run, "app", "app"); err == nil || sent != 2 {
		t.Fatalf("err %v after %d runs", err, sent)
	}
}

func TestExtensionAddedLaterReachesTheHelperToo(t *testing.T) {
	h := newMongoUsersHarness(t)

	if err := h.svc.InstallPlatformExtension(context.Background(), mongoProject, "appdb", "vector"); err != nil {
		t.Fatal(err)
	}
	if helperScripts(h.kube.ExecStdin, "CREATE EXTENSION IF NOT EXISTS vector") != 2 ||
		!strings.Contains(strings.Join(h.kube.ExecCommands, "\n"), "dbname='appdb_shadow'") {
		t.Fatalf("commands %q", h.kube.ExecCommands)
	}
}

func TestExtensionInstallStandsWhenTheHelperCannotTakeIt(t *testing.T) {
	h := newMongoUsersHarness(t)
	h.kube.ExecAnswerStdin = func(string) (string, error) {
		if len(h.kube.ExecStdin) > 1 {
			return "", errors.New(`FATAL:  database "appdb_shadow" does not exist`)
		}
		return "", nil
	}
	if err := h.svc.InstallPlatformExtension(context.Background(), mongoProject, "appdb", "vector"); err != nil {
		t.Fatal(err)
	}
}

// Two passes writing one catalog row: Postgres refuses the slower one.
func TestHelperStepsThatRacedAreRunAgain(t *testing.T) {
	for _, refusal := range []string{"tuple concurrently updated", `duplicate key value violates unique constraint "pg_database_datname_index"`} {
		calls := 0
		run := func(context.Context, string, string) (string, error) {
			calls++
			if calls < 3 {
				return "", errors.New("ERROR:  " + refusal)
			}
			return "", nil
		}
		if err := ensureHelperDatabase(context.Background(), run, "app", "app"); err != nil {
			t.Errorf("%s: %v", refusal, err)
		}
	}
}

// A server that does not answer is given up on, once.
func TestHelperStepOnAServerThatDoesNotAnswerEndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	calls := 0
	run := func(ctx context.Context, _, _ string) (string, error) {
		calls++
		<-ctx.Done()
		return "", ctx.Err()
	}
	if err := ensureHelperDatabase(ctx, run, "app", "app"); !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
		t.Fatalf("err %v after %d runs", err, calls)
	}
}

// A new project stands without its helper: the next pass makes it.
func TestProjectCreationStandsWhenTheHelperCannotBeMade(t *testing.T) {
	h := newMongoUsersHarness(t)
	h.kube.ExecError[mongoNamespace+"/"+mongoProject+"-postgres-2"] = errors.New("ERROR: No space left on device")
	h.kube.ExecError[mongoPrimary] = errors.New("ERROR: No space left on device")

	h.svc.createHelperAtRegistration(context.Background(), projectRoleSpec{projectID: mongoProject, namespace: mongoNamespace,
		infra: domain.NewInfraNames(mongoProject), databaseName: "appdb", adminUsername: mongoOwner})

	if len(h.kube.ExecStdin) != 1 {
		t.Fatalf("sent %q", h.kube.ExecStdin)
	}
}

// A lock or a full disk at the repair: said, and the next pass repairs it.
func TestARepairOfTheHelpersSearchPathThatFailsIsSaid(t *testing.T) {
	run := func(_ context.Context, database, input string) (string, error) {
		switch {
		case strings.Contains(input, "$excalibase_extension_path$"):
			return "", errors.New("ERROR:  canceling statement due to lock timeout")
		case database == "shop_shadow":
			return pgroles.HelperSearchPathBroken + "\n", nil
		}
		return "ready\n", nil
	}
	err := ensureHelperDatabase(context.Background(), run, "shop", "app")
	if err == nil || !strings.Contains(err.Error(), "repair the helper's search_path") {
		t.Fatalf("err %v", err)
	}
}
