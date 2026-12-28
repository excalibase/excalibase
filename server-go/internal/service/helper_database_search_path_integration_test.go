//go:build integration

package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1371: installing an extension saves the database's search_path. The
// helper's session pins its own, and that one must never be what is saved.

const (
	usualPath  = `"$user", public, extensions`
	brokenPath = `pg_catalog,pg_temp, extensions`
)

type pathCase struct {
	*helperCase
	svc *ProvisioningService
}

func newPathCase(t *testing.T) *pathCase {
	t.Helper()
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c := newHelperCase(t, testimages.PGVectorPG16)
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(&domain.DatabaseInstance{ProjectID: "p", Namespace: c.pg.container.GetContainerID(),
		DBType: domain.PostgreSQL, Status: string(domain.StatusActive), DatabaseName: "app", Username: customerOwner,
		DeploymentMode: domain.ModeDocker}); err != nil {
		t.Fatal(err)
	}
	svc := NewProvisioningService(store, provisioner.NewFactory(), nil)
	svc.SetDockerClient(docker)
	return &pathCase{c, svc}
}

func (c *pathCase) savedPath(t *testing.T, database string) string {
	t.Helper()
	return scanString(t, c.admin, `SELECT coalesce((SELECT substr(setting, 13) FROM pg_db_role_setting s
		JOIN pg_database d ON d.oid = s.setdatabase, unnest(s.setconfig) setting
		WHERE s.setrole = 0 AND d.datname = '`+database+`' AND starts_with(setting, 'search_path=')), '')`)
}

func (c *pathCase) wantPaths(t *testing.T, app, helper string) {
	t.Helper()
	for database, want := range map[string]string{"app": app, "app_shadow": helper} {
		if got := c.savedPath(t, database); got != want {
			t.Errorf("%s search_path %q, want %q", database, got, want)
		}
	}
}

// ownerCreatesATable is the statement Prisma's second run failed on.
func (c *pathCase) ownerCreatesATable(t *testing.T) {
	t.Helper()
	db := c.pg.connectTo(t, customerOwner, customerOwnerPassword, "app_shadow")
	mustExec(t, db, `CREATE TABLE "Doc" (id int); DROP TABLE public."Doc"`)
}

func (c *pathCase) pass(t *testing.T) {
	t.Helper()
	if failed := c.svc.ReconcileHelperDatabases(context.Background()); len(failed) != 0 {
		t.Fatal(failed)
	}
}

func (c *pathCase) install(t *testing.T) {
	t.Helper()
	if err := c.svc.InstallPlatformExtension(context.Background(), "p", "app", "vector"); err != nil {
		t.Fatal(err)
	}
}

// save stores path as the database's own search_path, the way FROM CURRENT does.
func (c *pathCase) save(t *testing.T, database, path string) {
	t.Helper()
	c.pg.psqlIn(t, database, `SELECT set_config('search_path', '`+path+`', false); ALTER DATABASE `+database+` SET search_path FROM CURRENT`)
}

func TestAnExtensionLeavesPublicOnTheHelpersSearchPath(t *testing.T) {
	t.Run("turned on by the customer", func(t *testing.T) {
		c := newPathCase(t)
		c.pass(t)
		c.install(t)
		c.wantPaths(t, usualPath, usualPath)
		c.ownerCreatesATable(t)
	})
	t.Run("there before the helper, brought by the pass", func(t *testing.T) {
		c := newPathCase(t)
		c.install(t)
		c.pg.psql(t, "DROP DATABASE IF EXISTS app_shadow")
		c.pass(t)
		c.wantPaths(t, usualPath, usualPath)
		c.ownerCreatesATable(t)
	})
	t.Run("a broken helper is repaired by the pass", func(t *testing.T) {
		c := newPathCase(t)
		c.pass(t)
		c.install(t)
		c.save(t, "app_shadow", brokenPath)
		c.pass(t)
		c.wantPaths(t, usualPath, usualPath)
		c.ownerCreatesATable(t)
	})
	t.Run("repaired when the project no longer has the extension", func(t *testing.T) {
		c := newPathCase(t)
		c.pass(t)
		c.save(t, "app_shadow", brokenPath)
		c.pass(t)
		c.wantPaths(t, "", usualPath)
		c.ownerCreatesATable(t)
	})
	t.Run("two repairs at once", func(t *testing.T) {
		c := newPathCase(t)
		c.pass(t)
		c.save(t, "app_shadow", brokenPath)
		c.twoAtOnce(t)
		c.wantPaths(t, "", usualPath)
	})
	t.Run("the owner's own paths are kept", func(t *testing.T) {
		c := newPathCase(t)
		c.pass(t)
		c.save(t, "app", `sales, public`)
		c.save(t, "app_shadow", `pg_catalog, pg_temp, public`)
		c.install(t)
		c.pass(t)
		c.wantPaths(t, `sales, public, extensions`, `pg_catalog, pg_temp, public, extensions`)
	})
}
