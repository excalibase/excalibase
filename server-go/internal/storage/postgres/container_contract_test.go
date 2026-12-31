//go:build integration

package postgres

import (
	"fmt"
	"strings"
	"testing"

	"github.com/lib/pq"
)

// EXC-945 (plan EXC-764 P6, R4): the contract migrations. The data is seeded the way the
// previous binary left it, at the last expand migration, then migrated.

const (
	contractMigration = 158
	validateMigration = 159
	priorToContract   = 157
	liveOrg           = "org-live"
)

// contractTables are every table that gets the key and NOT NULL: the database rows and the 26 container-level tables.
func contractTables() []string {
	return append([]string{"database_instances"}, ConstrainedContainerTables()...)
}

// seedRow is one insert for a project. The container column is added only when a container is named.
type seedRow struct{ table, columns, values string }

func seedRowsOf(project, org string) []seedRow {
	site, deploy := "site-"+project, "dep-"+project
	rows := []seedRow{
		{"abuse_suspension_apps", "user_id, project_id, app_id", fmt.Sprintf("'u-1', '%s', 'app-1'", project)},
		{"app_build_attempts", "project_id, attempted_at", fmt.Sprintf("'%s', now()", project)},
		{"app_deploys", "id, app_id, project_id, revision, image, spec, status, created_by, config", fmt.Sprintf("'%s', 'app-1', '%s', 1, 'img', '{}', 'succeeded', 'u-1', '{}'", deploy, project)},
		{"app_domains", "id, project_id, app_id, hostname, status", fmt.Sprintf("'dom-%s', '%s', 'app-1', 'h-%s.test', 'active'", project, project, project)},
		{"app_git_connections", "project_id, app_id, provider, installation_id, repository_id, repository, branch, connected_by", fmt.Sprintf("'%s', 'app-1', 'github', 1, 1, 'o/r', 'main', 'u-1'", project)},
		{"app_net_hourly", "hour, project_id, app_id, samples, avg_rx_bps, avg_tx_bps, max_tx_bps, max_instance_tx_bps", fmt.Sprintf("now(), '%s', 'app-1', 1, 1, 1, 1, 1", project)},
		{"app_net_samples", "ts, project_id, app_id, instances, rx_bps, tx_bps, max_instance_tx_bps", fmt.Sprintf("now(), '%s', 'app-1', 1, 1, 1, 1", project)},
		{"apps", "project_id, id, name, status, doc", fmt.Sprintf("'%s', 'app-1', 'app', 'RUNNING', '{}'", project)},
		{"app_previews", "id, app_id, project_id, number, hostname, status, created_at, updated_at", fmt.Sprintf("'pv-%s', 'app-1', '%s', 1, 'pv-%s.test', 'BUILDING', now(), now()", project, project, project)},
		{"credit_paused_services", "org_id, kind, project_id, service_id", fmt.Sprintf("'%s', 'app', '%s', 'app-1'", org, project)},
		{"log_drains", "id, project_id, name, kind, cursor_ns, next_attempt_at", fmt.Sprintf("'drain-%s', '%s', 'd', 'datadog', 0, now()", project, project)},
		{"project_app_network", "project_id, private_network", fmt.Sprintf("'%s', FALSE", project)},
		{"project_log_deletions", "project_id, selector, start_at, end_at", fmt.Sprintf("'%s', '{}', now(), now()", project)},
		{"project_members", "project_id, org_id, user_id", fmt.Sprintf("'%s', '%s', 'u-1'", project, org)},
		{"site_build_visible_secrets", "project_id, name, marked_by", fmt.Sprintf("'%s', 'N', 'u-1'", project)},
		{"site_builds", "id, project_id, kind, app_id, status, trigger, commit_sha, settings, cpu_millis, memory, disk, timeout_seconds, project_concurrency, requested_by", fmt.Sprintf("'b-%s', '%s', 'app', 'app-1', 'QUEUED', 'push', 'abc', '{}', 1, '1Gi', '1Gi', 60, 1, 'u-1'", project, project)},
		{"site_deploy_attempts", "project_id, attempted_at", fmt.Sprintf("'%s', now()", project)},
		{"site_deploy_code", "deploy_id, site_id, project_id, packed", fmt.Sprintf("'%s', '%s', '%s', '\\x00'", deploy, site, project)},
		{"site_deploy_tokens", "id, site_id, project_id, name, token_hash, token_prefix, created_by, expires_at", fmt.Sprintf("'tok-%s', '%s', '%s', 'n', 'hash-%s', 'pre', 'u-1', now() + interval '1 day'", project, site, project, project)},
		{"site_deploys", "id, site_id, project_id, status, manifest, file_count, total_bytes, spa_fallback, created_by", fmt.Sprintf("'%s', '%s', '%s', 'SUCCEEDED', '{}', 1, 1, TRUE, 'u-1'", deploy, site, project)},
		{"site_git_connections", "site_id, project_id, provider, installation_id, repository_id, repository, branch, output_dir, node_version, connected_by", fmt.Sprintf("'%s', '%s', 'github', 1, 1, 'o/r', 'main', 'dist', '22', 'u-1'", site, project)},
		{"site_git_states", "state_hash, user_id, project_id, site_id, browser_hash, expires_at", fmt.Sprintf("'st-%s', 'u-1', '%s', '%s', 'br', now() + interval '1 day'", project, project, site)},
		{"site_hostnames", "id, site_id, project_id, hostname, validation, status, created_by, verification_token", fmt.Sprintf("'hn-%s', '%s', '%s', 'x-%s.test', 'txt', 'PENDING', 'u-1', 'tok'", project, site, project, project)},
		{"site_previews", "id, site_id, project_id, source, ref, hostname, status", fmt.Sprintf("'pv-%s', '%s', '%s', 'branch', 'main', 'pv-%s.test', 'READY'", project, site, project, project)},
		{"site_server_visible_secrets", "project_id, name, marked_by", fmt.Sprintf("'%s', 'N', 'u-1'", project)},
		{"sites", "id, project_id, name, hostname, created_by", fmt.Sprintf("'%s', '%s', 'site', 'site-%s.test', 'u-1'", site, project, project)},
	}
	return parentsFirst(rows)
}

// parentsFirst puts the rows other rows have a foreign key to ahead of them.
func parentsFirst(rows []seedRow) []seedRow {
	first := map[string]int{"apps": 0, "sites": 1, "site_deploys": 2}
	ordered := make([]seedRow, 0, len(rows))
	for _, table := range []string{"apps", "sites", "site_deploys"} {
		for _, row := range rows {
			if row.table == table {
				ordered = append(ordered, row)
			}
		}
	}
	for _, row := range rows {
		if _, parent := first[row.table]; !parent {
			ordered = append(ordered, row)
		}
	}
	return ordered
}

func insertSeed(t *testing.T, store *Store, row seedRow, container string) {
	t.Helper()
	if row.table == "project_members" {
		seedMemberUsers(t, store)
	}
	columns, values := row.columns, row.values
	if container != "" {
		columns += ", container_id"
		values += fmt.Sprintf(", '%s'", container)
	}
	mustExec(t, store, fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s)`, row.table, columns, values))
}

// seedAllContainerTables puts one row of a project in each of the 26 container-level tables, written
// the way the previous binary writes: no container id.
func seedAllContainerTables(t *testing.T, store *Store, project, org string) {
	t.Helper()
	rows := seedRowsOf(project, org)
	if want := len(ContainerTables()) + len(LaterContainerTables()); len(rows) != want {
		t.Fatalf("seed has %d tables, the classification has %d", len(rows), want)
	}
	for _, row := range rows {
		insertSeed(t, store, row, "")
	}
}

func rowsOf(t *testing.T, store *Store, table, where string) int {
	t.Helper()
	return syncInt(t, store, fmt.Sprintf(`SELECT count(*) FROM %s WHERE %s`, table, where))
}

// beforeContract is a platform database at the last expand migration, seeded with what every path of P1 to P5 leaves.
type beforeContract struct {
	live, marked, native string // container ids
}

func seedBeforeContract(t *testing.T, store *Store) beforeContract {
	t.Helper()
	if err := store.migrateTo(priorToContract); err != nil {
		t.Fatal(err)
	}
	seedOrg(t, store, "org-native")
	var seeded beforeContract
	seedOrg(t, store, liveOrg)

	// An old project with something in every table, and a suspended owner's app record.
	oldBinaryInsert(t, store, "proj-live", liveOrg)
	seeded.live = containerIDOf(t, store, "proj-live")
	seedAllContainerTables(t, store, "proj-live", liveOrg)

	// A project whose database is gone but whose app stays: T3 marked its container DELETED.
	oldBinaryInsert(t, store, "proj-marked", liveOrg)
	seeded.marked = containerIDOf(t, store, "proj-marked")
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc) VALUES ('proj-marked', 'app-m', 'app', 'RUNNING', '{}')`)
	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-marked'`)
	// A row of that project the trigger could not file (no database any more): the container made for it resolves it.
	mustExec(t, store, `INSERT INTO credit_paused_services (org_id, kind, project_id, service_id) VALUES ($1, 'app', 'proj-marked', 'app-m')`, liveOrg)

	// A project the old binary deleted whole: T3 removed the container and left these rows.
	oldBinaryInsert(t, store, "proj-gone", liveOrg)
	seedMemberUsers(t, store)
	mustExec(t, store, `INSERT INTO project_members (project_id, org_id, user_id) VALUES ('proj-gone', $1, 'u-gone')`, liveOrg)
	mustExec(t, store, `INSERT INTO log_drains (id, project_id, name, kind, cursor_ns, next_attempt_at) VALUES ('drain-gone', 'proj-gone', 'd', 'datadog', 0, now())`)
	mustExec(t, store, `INSERT INTO project_app_network (project_id, private_network) VALUES ('proj-gone', FALSE)`)
	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-gone'`)

	// A container the API made empty, with a member.
	seeded.native = containerOnly(t, store, "org-native", "ACTIVE")
	mustExec(t, store, `INSERT INTO project_members (project_id, org_id, user_id, container_id) VALUES ($1, 'org-native', 'u-native', $1)`, seeded.native)
	return seeded
}

func TestContractMigrationOnRealShapedData(t *testing.T) {
	ownServer(t)
	store := strictStore(t)
	seeded := seedBeforeContract(t, store)
	deletedBefore := syncInt(t, store, `SELECT count(*) FROM project_members WHERE project_id = 'proj-gone'`)
	if deletedBefore != 1 {
		t.Fatalf("setup: the leftover member row is missing (%d)", deletedBefore)
	}

	if err := store.migrateTo(validateMigration); err != nil {
		t.Fatalf("the contract migrations must pass on real-shaped data: %v", err)
	}

	for _, table := range ContainerTables() {
		if got := rowsOf(t, store, table, fmt.Sprintf("container_id = '%s'", seeded.live)); got != 1 {
			t.Errorf("%s: the live project's row is kept with its container, got %d", table, got)
		}
	}
	if got := syncString(t, store, `SELECT container_id FROM credit_paused_services WHERE project_id = 'proj-marked'`); got != seeded.marked {
		t.Errorf("a row of a project with no database is resolved through the container made for its id: %q, want %q", got, seeded.marked)
	}
	if rowsOf(t, store, "apps", "project_id = 'proj-marked'") != 1 || containerByID(t, store, seeded.marked).Status != "DELETED" {
		t.Error("an app is never deleted, and its marked container stays")
	}
	if rowsOf(t, store, "project_members", "container_id = '"+seeded.native+"'") != 1 {
		t.Error("the member of a native container is kept")
	}
	for _, table := range []string{"project_members", "log_drains", "project_app_network"} {
		if rowsOf(t, store, table, "project_id = 'proj-gone'") != 0 {
			t.Errorf("%s: the leftover rows of a removed project are deleted", table)
		}
		if syncInt(t, store, `SELECT count(*) FROM container_sync_errors WHERE trigger_name = 'R4' AND table_name = $1 AND level = 'info' AND resolved_at IS NOT NULL AND message LIKE 'R4 deleted 1 rows%'`, table) != 1 {
			t.Errorf("%s: the deleted count is recorded", table)
		}
	}
	if syncInt(t, store, `SELECT count(*) FROM container_sync_errors WHERE trigger_name = 'R4'`) != 3 {
		t.Error("only tables where something was deleted record a count")
	}
}

func TestContractRefusesAnAppWithNoContainerAndChangesNothing(t *testing.T) {
	ownServer(t)
	store := strictStore(t)
	seedBeforeContract(t, store)
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc) VALUES ('proj-nobody', 'app-x', 'orphan-app', 'RUNNING', '{}')`)
	mustExec(t, store, `INSERT INTO sites (id, project_id, name, hostname, created_by) VALUES ('site-y', 'proj-nobody', 'orphan-site', 'y.test', 'u-1')`)

	err := store.migrateTo(contractMigration)
	if err == nil {
		t.Fatal("an app that names no container must stop the migration")
	}
	for _, want := range []string{"R4 refused", "1 rows of apps", "proj-nobody/app-x", "1 rows of sites", "proj-nobody/site-y"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal must say %q, got %v", want, err)
		}
	}
	forceVersion(t, store, priorToContract)
	if rowsOf(t, store, "apps", "project_id = 'proj-nobody'") != 1 || rowsOf(t, store, "project_members", "project_id = 'proj-gone'") != 1 {
		t.Error("a refused migration deleted something")
	}
	if syncInt(t, store, `SELECT count(*) FROM pg_trigger WHERE tgname = 't4_container_id' AND NOT tgisinternal`) == 0 {
		t.Error("a refused migration dropped the triggers")
	}
	if syncInt(t, store, `SELECT count(*) FROM container_sync_errors WHERE trigger_name = 'R4'`) != 0 {
		t.Error("a refused migration left a record behind")
	}
}

func TestContractRefusesADatabaseRowWithNoContainer(t *testing.T) {
	ownServer(t)
	store := strictStore(t)
	seedBeforeContract(t, store)
	oldBinaryInsert(t, store, "proj-dangling", liveOrg)
	mustExec(t, store, `UPDATE database_instances SET container_id = NULL WHERE project_id = 'proj-live'`)
	mustExec(t, store, `UPDATE database_instances SET container_id = 'prj-aaaaaaaaaaaa' WHERE project_id = 'proj-dangling'`)

	err := store.migrateTo(contractMigration)
	if err == nil || !strings.Contains(err.Error(), "2 database rows have no container") ||
		!strings.Contains(err.Error(), "proj-dangling, proj-live") {
		t.Fatalf("the refusal must count and name the database rows, got %v", err)
	}
	forceVersion(t, store, priorToContract)
	if got := syncString(t, store, `SELECT container_id FROM database_instances WHERE project_id = 'proj-dangling'`); got != "prj-aaaaaaaaaaaa" {
		t.Errorf("nothing is minted or repaired by a refused migration: %q", got)
	}
}

func TestContractFillsARowFromItsDatabaseBeforeLookingElsewhere(t *testing.T) {
	ownServer(t)
	store := strictStore(t)
	seeded := seedBeforeContract(t, store)
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc, container_id) VALUES ('proj-live', 'app-null', 'app-null', 'RUNNING', '{}', NULL)`)
	mustExec(t, store, `UPDATE apps SET container_id = NULL WHERE id = 'app-null'`)
	if err := store.migrateTo(validateMigration); err != nil {
		t.Fatal(err)
	}
	if got := syncString(t, store, `SELECT container_id FROM apps WHERE id = 'app-null'`); got != seeded.live {
		t.Errorf("a NULL container id is filled from the database row: %q, want %q", got, seeded.live)
	}
}

// A preview budget row is keyed '<project id>/previews' and the previous binary left its container NULL; the contract resolves it exactly, from the project.
func TestContractFillsAPreviewBudgetRowFromItsProject(t *testing.T) {
	ownServer(t)
	store := strictStore(t)
	seeded := seedBeforeContract(t, store)
	mustExec(t, store, `INSERT INTO site_deploy_attempts (project_id, attempted_at, container_id) VALUES ('proj-live/previews', now(), NULL)`)
	if err := store.migrateTo(validateMigration); err != nil {
		t.Fatal(err)
	}
	if got := syncString(t, store, `SELECT container_id FROM site_deploy_attempts WHERE project_id = 'proj-live/previews'`); got != seeded.live {
		t.Errorf("a preview budget row takes its project's container: %q, want %q", got, seeded.live)
	}
}

func TestContainerFkAndNotNull(t *testing.T) {
	store := strictStore(t)
	if got := len(contractTables()); got != 24 {
		t.Fatalf("the contract covers database_instances and the 23 container-level tables that are not history, got %d", got)
	}
	seedOrg(t, store, liveOrg)
	mustExec(t, store, `INSERT INTO projects (id, org_id) VALUES ('prj-aaaaaaaaaaaa', $1)`, liveOrg)
	requireContainerColumnsNotNull(t, store)
	requireEvidenceTablesUnkeyed(t, store)
	requireEveryRowNamesARealContainer(t, store)
	if _, err := store.seed().Exec(`DELETE FROM projects WHERE id = 'prj-aaaaaaaaaaaa'`); err == nil || !strings.Contains(err.Error(), "violates foreign key") {
		t.Errorf("a container still referenced cannot be deleted (RESTRICT): %v", err)
	}
	if _, err := store.seed().Exec(`INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, created_at) VALUES ('proj-nocontainer', $1, '', 'ACTIVE', 'nc', 'ns-nc', '1Gi', FALSE, NOW())`, liveOrg); err == nil || !strings.Contains(err.Error(), "container_id") {
		t.Error("a database row with no container must be refused")
	}
}

func requireContainerColumnsNotNull(t *testing.T, store *Store) {
	t.Helper()
	for _, table := range contractTables() {
		if syncInt(t, store, `SELECT count(*) FROM information_schema.columns WHERE table_name = $1 AND column_name = 'container_id' AND is_nullable = 'NO'`, table) != 1 {
			t.Errorf("%s.container_id must be NOT NULL", table)
		}
	}
}

// The two network sample tables hold abuse evidence that outlives the project, so they stay unkeyed and nullable.
func requireEvidenceTablesUnkeyed(t *testing.T, store *Store) {
	t.Helper()
	for _, table := range []string{"app_net_samples", "app_net_hourly"} {
		if syncInt(t, store, `SELECT count(*) FROM information_schema.columns WHERE table_name = $1 AND column_name = 'container_id' AND is_nullable = 'YES'`, table) != 1 {
			t.Errorf("%s keeps abuse evidence after its project is gone: container_id stays nullable", table)
		}
		if syncInt(t, store, `SELECT count(*) FROM pg_constraint WHERE conrelid = $1::regclass AND contype = 'f'`, table) != 0 {
			t.Errorf("%s has no foreign key: a key would delete the evidence with the project", table)
		}
	}
}

func requireEveryRowNamesARealContainer(t *testing.T, store *Store) {
	t.Helper()
	constrained := map[string]bool{}
	for _, table := range contractTables() {
		constrained[table] = true
	}
	for _, row := range seedRowsOf("proj-fk", liveOrg) {
		if !constrained[row.table] {
			continue
		}
		statement := fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s)`, row.table, row.columns, row.values)
		if _, err := store.seed().Exec(statement); err == nil || !strings.Contains(err.Error(), "container_id") {
			t.Errorf("%s: a row with no container must be refused, got %v", row.table, err)
		}
		withMissing := fmt.Sprintf(`INSERT INTO %s (%s, container_id) VALUES (%s, 'prj-zzzzzzzzzzzz')`, row.table, row.columns, row.values)
		if _, err := store.seed().Exec(withMissing); err == nil || !strings.Contains(err.Error(), "violates foreign key") {
			t.Errorf("%s: a row naming a container that does not exist must be refused, got %v", row.table, err)
		}
		insertSeed(t, store, row, "prj-aaaaaaaaaaaa")
	}
}

func TestContractDropsTheMirrorTriggersAndTheirFunctions(t *testing.T) {
	store := strictStore(t)
	if got := syncInt(t, store, `SELECT count(*) FROM pg_trigger WHERE NOT tgisinternal AND tgname IN ('dbi_t1_container_insert', 'dbi_t2_container_update', 'dbi_t3_container_delete', 't4_container_id')`); got != 0 {
		t.Errorf("%d mirror triggers are left", got)
	}
	for _, function := range []string{"dbi_t1_container_insert", "dbi_t2_container_update", "dbi_t3_container_delete", "fill_container_id", "dbi_ensure_container", "container_table_gaps", "container_sync_record"} {
		if syncInt(t, store, `SELECT count(*) FROM pg_proc WHERE proname = $1`, function) != 0 {
			t.Errorf("function %s is left", function)
		}
	}
	if syncInt(t, store, `SELECT count(*) FROM pg_proc WHERE proname = 'container_mint_id'`) != 1 {
		t.Error("container_mint_id is not a mirror: the code mints through it")
	}
}

func TestOldBinaryRefusesStartAfterContract(t *testing.T) {
	store := strictStore(t)
	floor, err := compatFloor(t.Context(), store.db)
	if err != nil {
		t.Fatal(err)
	}
	if floor < contractMigration {
		t.Fatalf("the floor is %d, want at least %d", floor, contractMigration)
	}
	if err := refuseBelowFloor(priorToContract, floor); err == nil {
		t.Error("a release that knows only 157 must refuse to start on this schema")
	}
	if err := refuseBelowFloor(validateMigration, floor); err != nil {
		t.Errorf("this release must start: %v", err)
	}
}

// The foreign keys go in NOT VALID, and the next file validates them, so no migration scans a table under a lock that stops writes.
func TestContractConstraintsAreValidatedInTheNextMigration(t *testing.T) {
	ownServer(t)
	store := strictStore(t)
	if err := store.migrateTo(priorToContract); err != nil {
		t.Fatal(err)
	}
	if err := store.migrateTo(contractMigration); err != nil {
		t.Fatal(err)
	}
	notValid := syncInt(t, store, `SELECT count(*) FROM pg_constraint WHERE conname LIKE 'fk_%_container' AND NOT convalidated`)
	if notValid != len(contractTables()) {
		t.Errorf("after the first file every foreign key is NOT VALID: %d of %d", notValid, len(contractTables()))
	}
	if syncInt(t, store, `SELECT count(*) FROM information_schema.columns WHERE column_name = 'container_id' AND is_nullable = 'YES' AND table_name = ANY($1)`, pq.Array(contractTables())) != len(contractTables()) {
		t.Error("NOT NULL comes with the validation file, not before it")
	}
	if err := store.migrateTo(validateMigration); err != nil {
		t.Fatal(err)
	}
	if syncInt(t, store, `SELECT count(*) FROM pg_constraint WHERE conname LIKE 'fk_%_container' AND convalidated`) != len(contractTables()) {
		t.Error("every foreign key is validated")
	}
	if syncInt(t, store, `SELECT count(*) FROM pg_constraint WHERE conname LIKE 'chk_%_container_id'`) != 0 {
		t.Error("the temporary checks are dropped once the columns are NOT NULL")
	}
}

// A foreign key with no index on the referencing column makes every container delete scan its table.
func TestEveryContainerKeyHasALeadingIndex(t *testing.T) {
	store := strictStore(t)
	for _, table := range contractTables() {
		if syncInt(t, store, `
			SELECT count(*) FROM pg_index i JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
			WHERE i.indrelid = $1::regclass AND a.attname = 'container_id' AND i.indisvalid`, table) == 0 {
			t.Errorf("%s has no valid index that starts with container_id", table)
		}
	}
}

// The seed default is made by the test harness only. After the harness lets go, a migrated database has no trigger of that name and no
// migration file mentions it. Nor has a container table any other trigger, so that nothing in the database fills a container for the
// code (EXC-945). One is allowed: app_forget_stopper (EXC-1441) only takes the name of who stopped an app out of its record once the
// app leaves the paused states, so that this also happens when the server that starts it does not know the name.
func TestNoSeedTriggerExistsInAMigratedDatabase(t *testing.T) {
	store := strictStore(t)
	if got := syncInt(t, store, `SELECT count(*) FROM pg_trigger WHERE tgname = 'test_seed_container_id'`); got != 0 {
		t.Errorf("%d seed triggers exist after the harness dropped them", got)
	}
	for _, other := range otherContainerTriggers(t, store) {
		t.Errorf("a container table has a trigger that is not allowed: %s", other)
	}
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		body, readErr := migrationsFS.ReadFile("migrations/" + entry.Name())
		if readErr != nil {
			t.Fatal(readErr)
		}
		if strings.Contains(string(body), "test_seed") {
			t.Errorf("migration %s names the test seed default; only the harness may create it", entry.Name())
		}
	}
}

func seedMemberUsers(t *testing.T, store *Store) {
	t.Helper()
	for _, user := range []string{"u-1", "u-gone", "u-native"} {
		mustExec(t, store, `INSERT INTO users (id, username, email, password_hash, role, active, kind) VALUES ($1, $1, $1 || '@x.test', 'x', 'user', TRUE, 'human') ON CONFLICT DO NOTHING`, user)
	}
}

// The down files put the 157 shape back: the mirror triggers, no keys, no floor; and the way up works again from there.
func TestContractDownRestoresThe157ShapeAndGoesUpAgain(t *testing.T) {
	ownServer(t)
	store := strictStore(t)
	if err := store.migrateTo(priorToContract); err != nil {
		t.Fatal(err)
	}
	if syncInt(t, store, `SELECT count(*) FROM pg_trigger WHERE tgname = 't4_container_id' AND NOT tgisinternal`) != 26 {
		t.Error("the container id triggers are back on the 26 container tables")
	}
	for _, trigger := range []string{"dbi_t1_container_insert", "dbi_t2_container_update", "dbi_t3_container_delete"} {
		if syncInt(t, store, `SELECT count(*) FROM pg_trigger WHERE tgname = $1 AND NOT tgisinternal`, trigger) != 1 {
			t.Errorf("trigger %s is back", trigger)
		}
	}
	if syncInt(t, store, `SELECT count(*) FROM pg_constraint WHERE contype = 'f' AND confrelid = 'projects'::regclass AND conname LIKE 'fk\_%\_container'`) != 0 {
		t.Error("the keys are gone")
	}
	if syncInt(t, store, `SELECT count(*) FROM information_schema.columns WHERE column_name = 'container_id' AND is_nullable = 'NO' AND table_name = 'apps'`) != 0 {
		t.Error("container_id is nullable again")
	}
	for _, table := range ConstrainedContainerTables() {
		if syncInt(t, store, `SELECT count(*) FROM information_schema.columns WHERE table_name = $1 AND column_name = 'container_id' AND is_nullable = 'YES'`, table) != 1 {
			t.Errorf("%s.container_id is nullable again", table)
		}
		if syncInt(t, store, `SELECT count(*) FROM pg_constraint WHERE conrelid = $1::regclass AND conname LIKE 'chk\_%\_container\_id'`, table) != 0 {
			t.Errorf("%s keeps a container check", table)
		}
	}
	if floor, err := compatFloor(t.Context(), store.db); err != nil || floor >= contractMigration {
		t.Errorf("the compat floor goes back below %d: %d, %v", contractMigration, floor, err)
	}
	if err := store.migrateTo(validateMigration); err != nil {
		t.Fatalf("the contract runs again after a down: %v", err)
	}
}
