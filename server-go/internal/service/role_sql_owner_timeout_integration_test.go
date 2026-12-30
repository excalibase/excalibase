//go:build integration

package service

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1400: a database owner sets transaction_timeout on its database. The
// version question and the repair of the platform's roles must not fail by it,
// however often they run.

const (
	ownerTimeoutRuns = 50
	ownerCutsOff     = "ALTER DATABASE app SET transaction_timeout = '1ms'"
)

func TestRepairWithstandsTheOwnersTransactionTimeout_CNPGPostgres17(t *testing.T) {
	ownerTimeoutSuite(t, func(t *testing.T) *rolePostgres { return startCNPGRolePostgres(t, "17") })
}

func TestRepairWithstandsTheOwnersTransactionTimeout_Postgres18(t *testing.T) {
	ownerTimeoutSuite(t, func(t *testing.T) *rolePostgres { return startRolePostgresImage(t, testimages.Postgres18) })
}

// Before 17 the server has no such setting: nothing names it and the repair runs.
func TestRepairNamesNoTransactionTimeout_Postgres16(t *testing.T) {
	c := ownerCase(t, startRolePostgresImage(t, testimages.Postgres16Alpine))
	owner := c.pg.connect(t, customerOwner, customerOwnerPassword)
	if _, err := owner.Exec(ownerCutsOff); err == nil {
		t.Fatal("Postgres 16 took a transaction_timeout")
	}
	exec := c.pg.execer()
	if err := c.repair(t, exec); err != nil {
		t.Fatal(err)
	}
	if _, err := appReachesAuth(context.Background(), exec, "app"); err != nil {
		t.Fatal(err)
	}
	c.assertSchemaTakenBack(t)
}

// ownerCase is a project registered before EXC-623 with its owner connected.
// The admin session is opened before any setting, so none reaches it.
func ownerCase(t *testing.T, pg *rolePostgres) *platformSchemaCase {
	t.Helper()
	c := newPlatformSchemaCaseOn(t, pg)
	c.registerAsBeforeEXC623(t)
	c.admin.SetMaxOpenConns(1)
	c.admin.SetMaxIdleConns(1)
	if err := c.admin.Ping(); err != nil {
		t.Fatal(err)
	}
	return c
}

func (c *platformSchemaCase) repair(t *testing.T, exec roleSQLExecer) error {
	return runSuperuserRoleSQL(context.Background(), exec, "app",
		reservedSchemaFirstSQL(), mustProjectRoleSQL(t, c.spec, c.creds, "cdc_watcher_pub"))
}

// askAndRepair is one pass as the platform makes it: what is missing, the
// repair, and the two questions after it.
func (c *platformSchemaCase) askAndRepair(t *testing.T, exec roleSQLExecer) error {
	ctx := context.Background()
	if version := probeServerVersionNum(ctx, exec, "app"); version < transactionTimeoutMinVersion {
		return errors.New("the version question was not answered")
	}
	inst := &domain.DatabaseInstance{DatabaseName: "app", Username: customerOwner}
	if _, err := probePlatform(ctx, exec, inst); err != nil {
		return err
	}
	if err := c.repair(t, exec); err != nil {
		return err
	}
	_, err := appReachesAuth(ctx, exec, "app")
	return err
}

// ownersDatabase is a registered project whose owner cuts every statement off.
type ownersDatabase struct {
	c     *platformSchemaCase
	owner *sql.DB
	exec  roleSQLExecer
}

func ownerTimeoutSuite(t *testing.T, start func(*testing.T) *rolePostgres) {
	c := ownerCase(t, start(t))
	o := &ownersDatabase{c: c, owner: c.pg.connect(t, customerOwner, customerOwnerPassword), exec: c.pg.execer()}
	mustExec(t, o.owner, ownerCutsOff)
	t.Run("50 of 50", o.fiftyPasses)
	t.Run("the version question fails", o.versionQuestionFails)
	t.Run("a lock holder is still ended", o.lockHolderEnded)
	t.Run("two at once", o.questionsAtOnce)
	t.Run("set and taken back between the question and the repair", o.changedUnderTheRepair)
	t.Run("no time limit and the largest one", o.oddLimits)
	t.Run("the owner cannot reach where the version is asked", o.ownerCannotReach)
	t.Run("the project database is postgres", o.projectDatabaseIsPostgres)
}

func (o *ownersDatabase) fiftyPasses(t *testing.T) {
	c := o.c
	exec := o.exec
	failed := 0
	var last error
	for i := 0; i < ownerTimeoutRuns; i++ {
		if err := c.askAndRepair(t, exec); err != nil {
			failed, last = failed+1, err
		}
	}
	if failed > 0 {
		t.Fatalf("%d of %d passes failed, the last with: %v", failed, ownerTimeoutRuns, last)
	}
	c.assertSchemaTakenBack(t)
}

func (o *ownersDatabase) versionQuestionFails(t *testing.T) {
	c := o.c
	exec := o.exec
	unasked := func(ctx context.Context, cmd []string, stdin string) (string, error) {
		if isProbe(cmd) {
			return "", errors.New("exec refused")
		}
		return exec(ctx, cmd, stdin)
	}
	// Unknown version: the owner's setting may cut the repair off, and then it
	// is an error. A repair reported as done has to be whole.
	switch err := c.repair(t, unasked); {
	case err == nil:
		c.assertSchemaTakenBack(t)
	case !strings.Contains(err.Error(), "transaction timeout"):
		t.Fatal(err)
	}
	if err := c.repair(t, exec); err != nil {
		t.Fatalf("the next pass did not repair: %v", err)
	}
	c.assertSchemaTakenBack(t)
}

func (o *ownersDatabase) lockHolderEnded(t *testing.T) {
	c := o.c
	exec := o.exec
	app := c.pg.connect(t, roleApp, customerAppPassword)
	app.SetMaxOpenConns(1)
	mustExec(t, c.admin, "CREATE TABLE excalibase.app_planted (id int)")
	mustExec(t, c.admin, "GRANT SELECT ON excalibase.app_planted TO "+roleApp)
	mustExec(t, c.admin, "GRANT USAGE ON SCHEMA excalibase TO "+roleApp)
	// The holder turns the owner's limit off for itself, as anybody may.
	mustExec(t, app, "SET transaction_timeout = 0")
	tx, err := app.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec("LOCK TABLE excalibase.app_planted IN ACCESS SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	if err := c.repair(t, exec); err != nil {
		t.Fatalf("the holder blocked the repair: %v", err)
	}
	c.assertSchemaTakenBack(t)
}

func (o *ownersDatabase) questionsAtOnce(t *testing.T) {
	exec := o.exec
	var wg sync.WaitGroup
	// Cut off only now and then, so asked often enough to meet it.
	versions := make([]int, 6*ownerTimeoutRuns)
	for i := range versions {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			versions[i] = probeServerVersionNum(context.Background(), exec, "app")
		}(i)
		if i%10 == 9 {
			wg.Wait()
		}
	}
	wg.Wait()
	for i, version := range versions {
		if version < transactionTimeoutMinVersion {
			t.Fatalf("question %d was not answered", i)
		}
	}
}

func (o *ownersDatabase) changedUnderTheRepair(t *testing.T) {
	c := o.c
	owner := o.owner
	exec := o.exec
	for _, change := range []string{"ALTER DATABASE app RESET transaction_timeout", ownerCutsOff} {
		changing := func(ctx context.Context, cmd []string, stdin string) (string, error) {
			out, err := exec(ctx, cmd, stdin)
			if isProbe(cmd) {
				mustExec(t, owner, "SET transaction_timeout = 0")
				mustExec(t, owner, change)
			}
			return out, err
		}
		if err := c.repair(t, changing); err != nil {
			t.Fatalf("after %q: %v", change, err)
		}
	}
}

func (o *ownersDatabase) oddLimits(t *testing.T) {
	c := o.c
	owner := o.owner
	exec := o.exec
	mustExec(t, owner, "SET transaction_timeout = 0")
	for _, limit := range []string{"0", "2147483647"} {
		mustExec(t, owner, "ALTER DATABASE app SET transaction_timeout = "+limit)
		mustExec(t, owner, "ALTER ROLE "+customerOwner+" SET transaction_timeout = 1")
		if err := c.askAndRepair(t, exec); err != nil {
			t.Fatalf("limit %s: %v", limit, err)
		}
	}
	mustExec(t, owner, "ALTER ROLE "+customerOwner+" RESET transaction_timeout")
	mustExec(t, owner, ownerCutsOff)
}

func (o *ownersDatabase) ownerCannotReach(t *testing.T) {
	owner := o.owner
	mustExec(t, owner, "SET transaction_timeout = 0")
	for _, statement := range []string{
		"ALTER DATABASE postgres SET transaction_timeout = 1",
		"ALTER DATABASE template1 SET transaction_timeout = 1",
		"ALTER ROLE postgres SET transaction_timeout = 1",
		"ALTER ROLE ALL SET transaction_timeout = 1",
	} {
		if _, err := owner.Exec(statement); err == nil {
			t.Errorf("the owner ran %q", statement)
		}
	}
}

// A first database may be named postgres, and then the owner owns it.
func (o *ownersDatabase) projectDatabaseIsPostgres(t *testing.T) {
	c := o.c
	owner := o.owner
	exec := o.exec
	mustExec(t, c.admin, "ALTER DATABASE postgres OWNER TO "+customerOwner)
	mustExec(t, owner, "SET transaction_timeout = 0")
	mustExec(t, owner, "ALTER DATABASE postgres SET transaction_timeout = '1ms'")
	failed := 0
	for i := 0; i < ownerTimeoutRuns; i++ {
		err := runSuperuserRoleSQL(context.Background(), exec, "postgres", "SELECT 1;")
		if err != nil {
			if !strings.Contains(err.Error(), "transaction timeout") {
				t.Fatal(err)
			}
			failed++
		}
	}
	if failed > 0 {
		t.Fatalf("%d of %d repairs were cut off", failed, ownerTimeoutRuns)
	}
}
