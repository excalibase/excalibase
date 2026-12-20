package postgres

import (
	"database/sql"

	"github.com/excalibase/provisioning-poc/internal/pgkeepalive"
)

// keepaliveOptions are the startup options every platform-DB session asks the
// server for, so that Postgres notices a client that vanished without closing
// its socket (node crash, power loss, a dropped network) and ends the session,
// and the advisory (leader) locks on it, in at most 25s. The numbers live in
// pgkeepalive, shared with the LISTEN connection.
var keepaliveOptions = pgkeepalive.Options

// withSessionKeepalives returns dsn asking for keepaliveOptions.
func withSessionKeepalives(dsn string) string { return pgkeepalive.WithSession(dsn) }

// platformDriver is the database/sql driver every platform pool opens.
const platformDriver = "postgres"

// openPlatformDB opens a pool whose sessions carry the keepalive options. It is
// for the pools that hold a lock while a migration runs.
func openPlatformDB(databaseURL string) (*sql.DB, error) {
	return sql.Open(platformDriver, withSessionKeepalives(databaseURL))
}
