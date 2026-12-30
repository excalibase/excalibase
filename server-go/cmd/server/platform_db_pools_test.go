package main

import (
	"go/ast"
	"maps"
	"slices"
	"strings"
	"testing"
)

// platformPools is every place that opens a database, by file (EXC-916). The
// store's are what pgstore.ConnectionsPerReplica and OPERATOR.md count against
// max_connections; a customer database's cost nothing there.
var platformPools = map[string]int{
	"internal/storage/postgres/store.go":                  5, // main, lifecycle locks, inner locks, readiness, and the migrator's (closed after boot)
	"internal/storage/postgres/migrate_ahead.go":          1, // the migrate command's pool, closed when it ends
	"internal/storage/postgres/pg_session_keepalive.go":   1, // openPlatformDB itself
	"internal/pgkeepalive/pgkeepalive.go":                 1, // pgkeepalive.OpenDB itself
	"internal/pgkeepalive/readlimit.go":                   1, // the same pool with a limit on its reads; openPlatformDB is counted where it is called
	"internal/storage/postgres/container_test_support.go": 1, // tests only
	"internal/sshtunnel/listen.go":                        1, // the SSH tunnel push listener, only while sshbastion is on; cmd/server's listenerConnections adds it to the budget
	"internal/projectdb/mysql.go":                         1, // customer database
	"internal/projectdb/io_deadline.go":                   2, // customer database
	"internal/service/mysql_credentials.go":               1, // customer database
	"internal/service/database_probe.go":                  1, // customer database
}

var poolOpeners = []string{"sql.Open", "sql.OpenDB", "pq.NewListener", "pq.NewDialListener", "pgx.Connect", "pgxpool.New", "pgxpool.NewWithConfig", "openPlatformDB", "pgkeepalive.OpenDB", "pgkeepalive.OpenDBWithReadLimit"}

// storePoolLimits are the limits ConnectionsPerReplica adds up.
var storePoolLimits = []string{"db: maxOpen", "innerLockDB: InnerLockConns(maxOpen)", "lockDB: LifecycleLockConns(maxOpen)", "probeDB: 1"}

// A new pool, or another limit on one, fails here until the budget counts it.
func TestEveryDatabasePoolIsInTheConnectionBudget(t *testing.T) {
	opened := map[string]int{}
	var limits []string
	for path, file := range productionFiles(t) {
		name := strings.TrimPrefix(path, "../../")
		if strings.HasPrefix(name, "internal/testutil/") {
			continue
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			callee := render(call.Fun)
			if slices.Contains(poolOpeners, callee) {
				opened[name]++
			}
			if pool, set := strings.CutSuffix(callee, ".SetMaxOpenConns"); set && strings.HasPrefix(name, "internal/storage/postgres/") {
				limits = append(limits, pool+": "+render(call.Args[0]))
			}
			return true
		})
	}
	const fix = "if it reaches the platform database, count it in pgstore.ConnectionsPerReplica and OPERATOR.md's connection budget, then list it here"
	if !maps.Equal(opened, platformPools) {
		t.Errorf("the files that open a database are %v, want %v: %s", opened, platformPools, fix)
	}
	slices.Sort(limits)
	if !slices.Equal(limits, storePoolLimits) {
		t.Errorf("the store's pools are limited to %v, want %v: %s", limits, storePoolLimits, fix)
	}
}
