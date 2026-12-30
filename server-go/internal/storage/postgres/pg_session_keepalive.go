package postgres

import (
	"database/sql"
	"time"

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

// platformReadLimit is how long a read of the platform database may stay
// unanswered. A list that waited for a connection behind other such reads still
// answers within ten seconds (EXC-1412).
const platformReadLimit = 4 * time.Second

// openPlatformDB opens a pool to the platform database: its sessions ask the
// server for the keepalive options, and its own sockets give up on a server
// that vanished (see pgkeepalive), and reads end when it is silent. Every
// platform pool is opened here.
func openPlatformDB(databaseURL string) (*sql.DB, error) {
	return pgkeepalive.OpenDBWithReadLimit(withSessionKeepalives(databaseURL), platformReadLimit)
}
