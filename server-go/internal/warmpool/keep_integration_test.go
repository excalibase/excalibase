//go:build integration

package warmpool

import (
	"context"
	"strings"
	"testing"
)

// sqlExec runs the rule's query on a real Postgres, printed as psql -At does.
type sqlExec struct{ db *activityDB }

func (e sqlExec) ExecInPod(ctx context.Context, _, _, _ string, cmd []string) (string, error) {
	rows, err := e.db.sampler.QueryContext(ctx, cmd[len(cmd)-1])
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	columns, err := rows.Columns()
	if err != nil {
		return "", err
	}
	values := make([]string, len(columns))
	targets := make([]any, len(columns))
	for i := range values {
		targets[i] = &values[i]
	}
	rows.Next()
	if err := rows.Scan(targets...); err != nil {
		return "", err
	}
	return strings.Join(values, "|") + "\n", rows.Err()
}

// A database that reads from an outside publisher stops receiving when it
// sleeps, and leaves no slot of its own to be seen by.
func TestReplicationRuleOnRealPostgres(t *testing.T) {
	db := startActivityDB(t)
	rule := ReplicationRule(sqlExec{db})
	reason := func() string {
		t.Helper()
		got, err := rule(context.Background(), testDatabase())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	run := func(query string) {
		t.Helper()
		if _, err := db.app.Exec(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	if got := reason(); got != "" {
		t.Fatalf("a bare database: %q", got)
	}
	run("CREATE SUBSCRIPTION mirror CONNECTION 'host=publisher.invalid dbname=source' PUBLICATION everything WITH (connect = false)")
	if got := reason(); got != "" {
		t.Fatalf("a disabled subscription: %q", got)
	}
	run("ALTER SUBSCRIPTION mirror ENABLE")
	if got := reason(); got != ReasonSubscription {
		t.Fatalf("an enabled subscription: %q", got)
	}
	run("ALTER SUBSCRIPTION mirror DISABLE")
	if got := reason(); got != "" {
		t.Fatalf("disabled again: %q", got)
	}
}
