package service

import (
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/tenantcert"
)

// writableRoles keep writing while a database is held read-only: CloudNativePG and the platform's own
// role SQL (postgres), end-user sign-in (auth_admin), the change stream and the scheduler. Their
// writes are small. The customer's own login, excalibase_app, is not one of them.
func writableRoles() []string {
	roles := slices.DeleteFunc(slices.Clone(tenantcert.PlatformRoles), func(role string) bool { return role == roleApp })
	return append(roles, defaultPostgresSuperuser)
}

func sqlTextArray(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = "'" + strings.ReplaceAll(value, "'", "''") + "'"
	}
	return "ARRAY[" + strings.Join(quoted, ", ") + "]::text[]"
}

// keepPlatformWritableSQL gives the platform's logins their own setting, which outranks the cluster's.
func keepPlatformWritableSQL() string {
	return `DO $excalibase_writable$
DECLARE login text;
BEGIN
  FOREACH login IN ARRAY ` + sqlTextArray(writableRoles()) + ` LOOP
    IF to_regrole(login) IS NOT NULL THEN
      EXECUTE format('ALTER ROLE %I SET default_transaction_read_only = off', login);
    END IF;
  END LOOP;
END
$excalibase_writable$;
`
}

// reconnectPlatformSQL ends the platform's open sessions: a role's setting is read when a session starts,
// so one opened before would turn read-only with the database. Each of them reconnects by itself. The
// superuser's other sessions, a running backup's among them, are left alone.
func reconnectPlatformSQL() string {
	services := slices.DeleteFunc(writableRoles(), func(role string) bool { return role == defaultPostgresSuperuser })
	return `SELECT pg_terminate_backend(a.pid)
FROM pg_stat_activity a
WHERE a.pid <> pg_backend_pid()
  AND a.backend_type = 'client backend'
  AND (a.usename = ANY (` + sqlTextArray(services) + `) OR a.application_name = 'cnpg-instance-manager');
`
}

// endWritersSQL ends the customer's sessions that are inside a transaction which has written: it began
// before the database turned read-only and would go on filling the disk. It is rolled back, as a full
// disk would have rolled it back.
func endWritersSQL() string {
	return `SELECT pg_terminate_backend(a.pid)
FROM pg_stat_activity a
WHERE a.pid <> pg_backend_pid()
  AND a.backend_type = 'client backend'
  AND a.backend_xid IS NOT NULL
  AND a.usename IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM pg_roles r WHERE r.rolname = a.usename AND r.rolsuper)
  AND NOT a.usename = ANY (` + sqlTextArray(writableRoles()) + `);
`
}
