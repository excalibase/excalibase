package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// What Kubernetes and a single host share of stopping a Postgres database's
// writes (EXC-1219). A read-only setting is not enough: a session may switch it
// off. So pg_hba refuses every network login and the sessions already open are
// ended. The platform's own work goes over the local socket, which stays.
// Jobs inside the database keep running: only DocumentDB has any, a customer cannot add one and none writes a
// confirmed row, while switching them off would cancel a running one (restore_write_stop_integration_test.go).

// superuserConnection gives up on a database that takes a connection and never answers it, so that no psql
// stays behind in a frozen one (EXC-1284).
// The search_path is fixed, as in every session of ours (pgroles.TestEverySuperuserPsqlIsPinned).
const superuserConnection = "dbname=" + defaultPostgresSuperuser + " connect_timeout=10 options='" + superuserSessionOptions + "'"

// superuserSQL runs a script as the superuser, each statement on its own.
type superuserSQL func(ctx context.Context, script string) (string, error)

var superuserScriptCommand = []string{"psql", "-U", defaultPostgresSuperuser, "-d", superuserConnection, "-tAqX", "-v", psqlStopOnError, "-f", "-"}

const writeStopPollEvery = 500 * time.Millisecond

const (
	reloadSQL  = "SELECT pg_reload_conf();\n"
	answersSQL = "SELECT 1;\n"
	// Whether the restore's line is in, or out of, the pg_hba the instance holds.
	hbaClosedSQL = "SELECT count(*) > 0 FROM pg_hba_file_rules WHERE type = 'host' AND database = '{all}' " +
		"AND user_name = '{all}' AND address = 'all' AND auth_method = 'reject';\n"
	hbaOpenSQL = "SELECT count(*) = 0 FROM pg_hba_file_rules WHERE type = 'host' AND database = '{all}' " +
		"AND user_name = '{all}' AND address = 'all' AND auth_method = 'reject';\n"
	// Ends what came over the network and answers how many there were.
	endNetworkSessionsSQL = "SELECT count(pg_terminate_backend(pid, 5000)) FROM pg_stat_activity " +
		"WHERE pid <> pg_backend_pid() AND backend_type = 'client backend' AND client_addr IS NOT NULL;\n"
)

func writeStopPoller() provisioner.Poller {
	return provisioner.NewPoller(writeStopPollEvery, writeStopLimit)
}

// waitForHBA waits until the instance's pg_hba answers query with yes.
func waitForHBA(ctx context.Context, run superuserSQL, what, query string) error {
	return writeStopPoller().WaitUntilReady(ctx, what, func(ctx context.Context) (bool, error) {
		out, err := run(ctx, query)
		return strings.TrimSpace(out) == "t", err
	})
}

// endNetworkSessions loads pg_hba and ends network sessions until none is left.
func endNetworkSessions(ctx context.Context, run superuserSQL) error {
	if _, err := run(ctx, reloadSQL); err != nil {
		return fmt.Errorf("load the closed pg_hba: %w", err)
	}
	return writeStopPoller().WaitUntilReady(ctx, "open sessions ended", func(ctx context.Context) (bool, error) {
		out, err := run(ctx, endNetworkSessionsSQL)
		return strings.TrimSpace(out) == "0", err
	})
}
