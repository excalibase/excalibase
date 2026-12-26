//go:build integration

package service

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/lib/pq"
)

// Starting a server costs far more than most of these tests, so a test that only needs an empty one borrows it. A
// server goes to the next test only when it is back in exactly the state a new one has; anything else, and every
// server of a failed test, is thrown away. The server's log and disk are not cleaned: a test that reads them starts
// its own with startRolePostgres.

// serverFingerprintSQL is everything a server holds beside the contents of the test's own database.
const serverFingerprintSQL = `SELECT concat_ws(E'\n',
	(SELECT string_agg(to_jsonb(a)::text, E'\n' ORDER BY rolname) FROM (SELECT rolname, rolsuper, rolinherit, rolcreaterole,
		rolcreatedb, rolcanlogin, rolreplication, rolbypassrls, rolconnlimit, rolpassword, rolvaliduntil FROM pg_authid) a),
	(SELECT string_agg(concat_ws('>', roleid::regrole, member::regrole, admin_option), ',' ORDER BY roleid::regrole::text, member::regrole::text) FROM pg_auth_members),
	(SELECT string_agg(concat_ws(':', setdatabase, setrole::regrole, setconfig), ',' ORDER BY setdatabase, setrole) FROM pg_db_role_setting),
	(SELECT string_agg(concat_ws(':', datname, datdba::regrole, datacl, datallowconn, datistemplate, datconnlimit, encoding, datcollate), ',' ORDER BY datname) FROM pg_database),
	(SELECT string_agg(concat_ws(':', spcname, spcowner::regrole, spcacl, spcoptions), ',' ORDER BY spcname) FROM pg_tablespace),
	(SELECT string_agg(concat_ws(':', sourcefile, name, setting), ',' ORDER BY sourcefile, seqno) FROM pg_file_settings),
	(SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY line_number) FROM pg_hba_file_rules h),
	(SELECT string_agg(to_jsonb(p)::text, ',' ORDER BY parname) FROM pg_parameter_acl p),
	(SELECT string_agg(description, ',' ORDER BY description) FROM pg_shdescription),
	(SELECT string_agg(label, ',' ORDER BY label) FROM pg_shseclabel),
	(SELECT count(*) FROM pg_replication_slots), (SELECT count(*) FROM pg_replication_origin),
	(SELECT count(*) FROM pg_subscription), (SELECT count(*) FROM pg_prepared_xacts))`

// databaseFingerprintSQL is what a test may have left in the databases that stay: postgres, and template1, which
// every new database is copied from.
const databaseFingerprintSQL = `SELECT concat_ws(E'\n',
	(SELECT string_agg(concat_ws(':', nspname, nspowner::regrole, nspacl), ',' ORDER BY nspname) FROM pg_namespace WHERE nspname !~ '^pg_(toast_)?temp_'),
	(SELECT string_agg(extname, ',' ORDER BY extname) FROM pg_extension),
	(SELECT count(*) FROM pg_class WHERE oid >= 16384), (SELECT count(*) FROM pg_proc WHERE oid >= 16384),
	(SELECT count(*) FROM pg_type WHERE oid >= 16384), (SELECT count(*) FROM pg_event_trigger),
	(SELECT count(*) FROM pg_default_acl), (SELECT count(*) FROM pg_foreign_server),
	(SELECT md5(string_agg(oid::text || relacl::text, ',' ORDER BY oid)) FROM pg_class WHERE relacl IS NOT NULL),
	(SELECT md5(string_agg(oid::text || proacl::text, ',' ORDER BY oid)) FROM pg_proc WHERE proacl IS NOT NULL))`

type sharedServer struct {
	*rolePostgres
	clean string
}

// idleServers are the servers no test holds. The tests of this package run one after another.
var idleServers []*sharedServer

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
				idleServers = append(idleServers, server)
				return
			}
			fmt.Fprintf(os.Stderr, "%s: its server is not used again: %v\n", t.Name(), err)
		}
		_ = server.container.Terminate(context.Background())
	})
	return server.rolePostgres
}

func takeIdleServer() *sharedServer {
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
	state, err := s.read("postgres", serverFingerprintSQL)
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
	db, err := s.open("postgres")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE backend_type = 'client backend' AND pid <> pg_backend_pid()`); err != nil {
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
			if _, err := db.Exec(fmt.Sprintf(drop[1], pq.QuoteIdentifier(name))); err != nil {
				return err
			}
		}
	}
	if _, err := db.Exec("CREATE DATABASE app"); err != nil {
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

// Whatever a test does to the server, the next one gets it as new, or gets another server.
func TestBorrowedServerIsAsNewOrIsNotUsedAgain(t *testing.T) {
	cases := []struct {
		name, sql string
		again     bool
	}{
		{"nothing", "SELECT 1", true},
		{"tables, roles and a database", "CREATE TABLE kept (id int); CREATE ROLE left_member LOGIN; CREATE ROLE left_owner; GRANT left_owner TO left_member; ALTER ROLE left_member SET work_mem = '8MB'; CREATE SCHEMA s AUTHORIZATION left_owner", true},
		{"a second database", "CREATE DATABASE another", true},
		{"the superuser's own password", "ALTER ROLE postgres PASSWORD 'other'", false},
		{"the superuser's attributes", "ALTER ROLE postgres CONNECTION LIMIT 50", false},
		{"a setting of the server", "ALTER SYSTEM SET work_mem = '8MB'", false},
		{"membership in a built-in role", "GRANT pg_monitor TO pg_read_all_data", false},
		{"rights on the database that stays", "REVOKE CONNECT ON DATABASE postgres FROM PUBLIC", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var first *rolePostgres
			t.Run("change", func(t *testing.T) {
				first = borrowRolePostgres(t)
				first.psql(t, tc.sql)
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

// Two servers held at once are two servers.
func TestBorrowedServersAreNotSharedAtTheSameTime(t *testing.T) {
	if one, two := borrowRolePostgres(t), borrowRolePostgres(t); one == two || one.port == two.port {
		t.Fatal("two borrowers got one server")
	}
}
