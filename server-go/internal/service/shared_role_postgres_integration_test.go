//go:build integration

package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lib/pq"
)

// Starting a server costs far more than most of these tests, so a test that only needs an empty one borrows it. A
// server goes to the next test only when it is back in exactly the state a new one has; anything else, and every
// server of a failed test, is thrown away. The server's log, disk, processes inside the container, statistics and log
// positions are not cleaned: a test that reads them, or starts something in the container, starts its own with
// startRolePostgres.

// settingsSQL is what the server's files say and what it runs with.
const settingsSQL = `SELECT concat_ws(E'\n',
	(SELECT string_agg(concat_ws(':', sourcefile, name, setting), ',' ORDER BY sourcefile, seqno) FROM pg_file_settings),
	(SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY line_number) FROM pg_hba_file_rules h),
	(SELECT string_agg(to_jsonb(i)::text, ',' ORDER BY line_number) FROM pg_ident_file_mappings i),
	(SELECT string_agg(concat_ws(':', name, setting, pending_restart), ',' ORDER BY name) FROM pg_settings))`

// serverFingerprintSQL is everything a server holds beside the contents of the test's own database.
const serverFingerprintSQL = `SELECT concat_ws(E'\n',
	(SELECT string_agg(to_jsonb(a)::text, E'\n' ORDER BY rolname) FROM (SELECT rolname, rolsuper, rolinherit, rolcreaterole,
		rolcreatedb, rolcanlogin, rolreplication, rolbypassrls, rolconnlimit, rolpassword, rolvaliduntil FROM pg_authid) a),
	(SELECT string_agg(to_jsonb(m)::text, ',' ORDER BY roleid::regrole::text, member::regrole::text, grantor::regrole::text) FROM pg_auth_members m),
	(SELECT string_agg(concat_ws(':', setdatabase, setrole::regrole, setconfig), ',' ORDER BY setdatabase, setrole) FROM pg_db_role_setting),
	(SELECT string_agg(concat_ws(':', datname, datdba::regrole, datacl, datallowconn, datistemplate, datconnlimit, encoding, datcollate), ',' ORDER BY datname) FROM pg_database),
	(SELECT string_agg(concat_ws(':', spcname, spcowner::regrole, spcacl, spcoptions), ',' ORDER BY spcname) FROM pg_tablespace),
	(SELECT string_agg(to_jsonb(p)::text, ',' ORDER BY parname) FROM pg_parameter_acl p),
	(SELECT string_agg(description, ',' ORDER BY description) FROM pg_shdescription),
	(SELECT string_agg(label, ',' ORDER BY label) FROM pg_shseclabel),
	(SELECT count(*) FROM pg_replication_slots), (SELECT count(*) FROM pg_replication_origin),
	(SELECT count(*) FROM pg_subscription), (SELECT count(*) FROM pg_prepared_xacts),
	(SELECT count(*) FROM pg_stat_replication))`

// databaseFingerprintSQL is what a test may have left in the databases that stay: postgres, and template1, which
// every new database is copied from. A catalog row that is added, removed or altered (rights and comments too) gets a
// new xmin or leaves one out, also when the object is a built-in one.
var databaseFingerprintSQL = func() string {
	catalogs := strings.Fields(`pg_namespace pg_class pg_attribute pg_attrdef pg_constraint pg_proc pg_aggregate pg_type pg_enum pg_range
		pg_operator pg_opclass pg_opfamily pg_am pg_amop pg_amproc pg_cast pg_collation pg_conversion pg_language pg_transform
		pg_extension pg_rewrite pg_trigger pg_event_trigger pg_policy pg_default_acl pg_init_privs pg_description
		pg_publication pg_statistic_ext pg_ts_config pg_ts_config_map pg_ts_dict pg_ts_parser pg_ts_template
		pg_foreign_data_wrapper pg_foreign_server pg_user_mapping pg_largeobject_metadata
		information_schema.sql_features information_schema.sql_implementation_info information_schema.sql_parts information_schema.sql_sizing`)
	parts := make([]string, len(catalogs))
	for i, catalog := range catalogs {
		parts[i] = fmt.Sprintf(`(SELECT '%[1]s ' || count(*) || ' ' || coalesce(md5(string_agg(xmin::text, ',' ORDER BY xmin::text)), '') FROM %[1]s)`, catalog)
	}
	// A session that used a temporary table leaves its empty schema behind, which is no change.
	parts[0] = strings.TrimSuffix(parts[0], ")") + ` WHERE nspname !~ '^pg_(toast_)?temp_')`
	return `SELECT concat_ws(E'\n', ` + strings.Join(parts, ", ") + `)`
}()

type sharedServer struct {
	*rolePostgres
	clean string
}

// idleServers are the servers no test holds. A server is in the list or with one test, also for parallel tests.
var (
	idleServers []*sharedServer
	idleMu      sync.Mutex
)

func init() {
	atExit = append(atExit, func() {
		for _, server := range idleServers {
			_ = server.container.Terminate(context.Background())
		}
	})
}

// borrowRolePostgres is startRolePostgres for a test that reads neither the server's log nor its disk.
func borrowRolePostgres(t *testing.T) *rolePostgres {
	t.Helper()
	server := takeIdleServer()
	if server == nil {
		server = &sharedServer{rolePostgres: bootRolePostgres(t)}
		clean, err := server.fingerprint()
		if err != nil {
			_ = server.container.Terminate(context.Background())
			t.Fatalf("read the state of a new server: %v", err)
		}
		server.clean = clean
	}
	t.Cleanup(func() {
		if !t.Failed() {
			err := server.reset()
			if err == nil {
				giveIdleServer(server)
				return
			}
			fmt.Fprintf(os.Stderr, "%s: its server is not used again: %v\n", t.Name(), err)
		}
		_ = server.container.Terminate(context.Background())
	})
	return server.rolePostgres
}

func giveIdleServer(server *sharedServer) {
	idleMu.Lock()
	defer idleMu.Unlock()
	idleServers = append(idleServers, server)
}

func takeIdleServer() *sharedServer {
	idleMu.Lock()
	defer idleMu.Unlock()
	if len(idleServers) == 0 {
		return nil
	}
	server := idleServers[len(idleServers)-1]
	idleServers = idleServers[:len(idleServers)-1]
	return server
}

func (s *sharedServer) open(database string) (*sql.DB, error) {
	db, err := sql.Open("postgres", fmt.Sprintf("postgres://postgres:p@%s:%s/%s?sslmode=disable&connect_timeout=5", s.host, s.port, database))
	if err == nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}

func (s *sharedServer) read(database, query string) (string, error) {
	db, err := s.open(database)
	if err != nil {
		return "", err
	}
	defer func() { _ = db.Close() }()
	var answer string
	return answer, db.QueryRow(query).Scan(&answer)
}

func (s *sharedServer) fingerprint() (string, error) {
	state, err := s.read("postgres", settingsSQL)
	if err == nil {
		var server string
		server, err = s.read("postgres", serverFingerprintSQL)
		state += "\n" + server
	}
	for _, database := range []string{"postgres", "template1"} {
		if err != nil {
			return "", err
		}
		var part string
		part, err = s.read(database, databaseFingerprintSQL)
		state += "\n" + database + ": " + part
	}
	return state, err
}

// reset gives the server a new, empty database and takes away the test's sessions, databases and roles.
func (s *sharedServer) reset() error {
	// Settings first: with a standby name that nothing answers to, the next write never returns.
	settings, err := s.read("postgres", settingsSQL)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(s.clean, settings+"\n") {
		return errors.New("the server's settings differ from a new one's")
	}
	// Anything else that holds a write up must not hold the tests up with it.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db, err := s.open("postgres")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE backend_type = 'client backend' AND pid <> pg_backend_pid()`); err != nil {
		return err
	}
	drops := [][2]string{
		{`SELECT datname FROM pg_database WHERE datname NOT IN ('postgres', 'template0', 'template1') ORDER BY 1`, "DROP DATABASE %s WITH (FORCE)"},
		{`SELECT rolname FROM pg_roles WHERE rolname <> 'postgres' AND rolname !~ '^pg_' ORDER BY 1`, "DROP ROLE %s"},
	}
	for _, drop := range drops {
		names, err := namesOf(db, drop[0])
		if err != nil {
			return err
		}
		for _, name := range names {
			if _, err := db.ExecContext(ctx, fmt.Sprintf(drop[1], pq.QuoteIdentifier(name))); err != nil {
				return err
			}
		}
	}
	if _, err := db.ExecContext(ctx, "CREATE DATABASE app"); err != nil {
		return err
	}
	state, err := s.fingerprint()
	if err == nil && state != s.clean {
		err = fmt.Errorf("the server differs from a new one:\n%s\nnew:\n%s", state, s.clean)
	}
	return err
}

func namesOf(db *sql.DB, query string) ([]string, error) {
	rows, err := db.Query(query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

var serverChanges = []struct {
	name, sql string
	again     bool
	database  string // where the statements run; app when empty
}{
	{"nothing", "SELECT 1", true, ""},
	{"tables, roles and a database", "CREATE TABLE kept (id int); CREATE ROLE left_member LOGIN; CREATE ROLE left_owner; GRANT left_owner TO left_member; ALTER ROLE left_member SET work_mem = '8MB'; CREATE SCHEMA s AUTHORIZATION left_owner", true, ""},
	{"a second database", "CREATE DATABASE another", true, ""},
	{"the superuser's own password", "ALTER ROLE postgres PASSWORD 'other'", false, ""},
	{"the superuser's attributes", "ALTER ROLE postgres CONNECTION LIMIT 50", false, ""},
	{"a setting of the server", "ALTER SYSTEM SET work_mem = '8MB'", false, ""},
	{"membership in a built-in role", "GRANT pg_monitor TO pg_read_all_data", false, ""},
	{"an option of a built-in role's own membership", "GRANT pg_read_all_settings TO pg_monitor WITH INHERIT FALSE", false, ""},
	{"rights on the database that stays", "REVOKE CONNECT ON DATABASE postgres FROM PUBLIC", false, ""},
	{name: "a server that waits for a standby that is not there", sql: "ALTER SYSTEM SET synchronous_standby_names = 'nobody';SELECT pg_reload_conf();SELECT pg_sleep(0.5)", database: "postgres"},
	{name: "a setting still running after it left the file", sql: "ALTER SYSTEM SET work_mem = '9MB';SELECT pg_reload_conf();SELECT pg_sleep(0.5);ALTER SYSTEM RESET work_mem", database: "postgres"},
	{name: "a large object in template1", sql: "SELECT lo_create(424242)", database: "template1"},
	{name: "an operator in template1", sql: "CREATE OPERATOR public.=== (LEFTARG = int4, RIGHTARG = int4, FUNCTION = int4eq)", database: "template1"},
	{name: "a publication in postgres", sql: "CREATE PUBLICATION left_behind", database: "postgres"},
	{name: "a changed built-in function", sql: "ALTER FUNCTION pg_catalog.lower(text) COST 7", database: "template1"},
	{name: "rights on a type in template1", sql: "REVOKE USAGE ON TYPE int4range FROM PUBLIC", database: "template1"},
	{name: "a row gone from information_schema", sql: "DELETE FROM information_schema.sql_parts", database: "template1"},
}

// change runs the statements one by one in the database, or with psql in app when none is named.
func (p *rolePostgres) change(t *testing.T, database, statements string) {
	t.Helper()
	if database == "" {
		p.psql(t, statements)
		return
	}
	db, err := (&sharedServer{rolePostgres: p}).open(database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, statement := range strings.Split(statements, ";") {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// Whatever a test does to the server, the next one gets it as new, or gets another server.
func TestBorrowedServerIsAsNewOrIsNotUsedAgain(t *testing.T) {
	for _, tc := range serverChanges {
		t.Run(tc.name, func(t *testing.T) {
			var first *rolePostgres
			t.Run("change", func(t *testing.T) {
				first = borrowRolePostgres(t)
				first.change(t, tc.database, tc.sql)
			})
			reused := slices.ContainsFunc(idleServers, func(s *sharedServer) bool { return s.rolePostgres == first })
			if reused != tc.again {
				t.Fatalf("used again: %v, want %v", reused, tc.again)
			}
			next := borrowRolePostgres(t)
			var left int
			if err := next.connect(t, "postgres", "p").QueryRow(`SELECT (SELECT count(*) FROM pg_class WHERE oid >= 16384 AND relnamespace = 'public'::regnamespace)
				+ (SELECT count(*) FROM pg_roles WHERE rolname <> 'postgres' AND rolname !~ '^pg_') + (SELECT count(*) FROM pg_database) - 4`).Scan(&left); err != nil || left != 0 {
				t.Fatalf("%d things left behind, %v", left, err)
			}
		})
	}
}

// A standby is a second server in the same container, which no reset reaches.
func TestBorrowedServerWithAStandbyIsNotUsedAgain(t *testing.T) {
	var first *rolePostgres
	t.Run("leave a standby", func(t *testing.T) {
		first = borrowRolePostgres(t)
		first.startStandby(t)
	})
	if slices.ContainsFunc(idleServers, func(s *sharedServer) bool { return s.rolePostgres == first }) {
		t.Fatal("a server with a standby was given back")
	}
}

// Two servers held at once are two servers.
func TestBorrowedServersAreNotSharedAtTheSameTime(t *testing.T) {
	if one, two := borrowRolePostgres(t), borrowRolePostgres(t); one == two || one.port == two.port {
		t.Fatal("two borrowers got one server")
	}
}

// Tests that run in parallel never get one server twice. The servers here are stand-ins that are never used.
func TestIdleServersAreHandedOutOnce(t *testing.T) {
	var kept []*sharedServer
	for server := takeIdleServer(); server != nil; server = takeIdleServer() {
		kept = append(kept, server)
	}
	defer func() {
		for _, server := range kept {
			giveIdleServer(server)
		}
	}()
	const servers = 100
	for range servers {
		giveIdleServer(&sharedServer{})
	}
	taken := make(chan *sharedServer, servers)
	var wg sync.WaitGroup
	for range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			taken <- takeIdleServer()
		}()
	}
	wg.Wait()
	close(taken)
	seen := map[*sharedServer]bool{}
	for server := range taken {
		if server == nil || seen[server] {
			t.Fatal("a server was handed out twice, or one got lost")
		}
		seen[server] = true
	}
}
