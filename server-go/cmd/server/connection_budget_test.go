package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/excalibase/provisioning-poc/internal/config"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// Prod today: max_connections 100, PLATFORM_DB_MAX_CONNS unset (20), one
// replica. 2 pods of 41 is 82, inside the 90 left after the reserve.
func TestTheProdNumbersFitTheConnectionBudget(t *testing.T) {
	if err := connectionBudget(100, config.DefaultPlatformDBMaxConns, 1, 0); err != nil {
		t.Fatalf("prod today was refused: %v", err)
	}
}

func TestTwoReplicasOnAHundredConnectionsAreRefused(t *testing.T) {
	err := connectionBudget(100, config.DefaultPlatformDBMaxConns, 2, 0)
	if err == nil {
		t.Fatal("2 replicas on max_connections 100 were allowed")
	}
	for _, want := range []string{"164", "max_connections is 100", "PLATFORM_DB_MAX_CONNS"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not mention %q", err, want)
		}
	}
}

func TestTheConnectionBudgetKeepsTenFree(t *testing.T) {
	// 2 pods of 41 is 82: fits 92 (82 usable) exactly, not 91.
	if err := connectionBudget(92, config.DefaultPlatformDBMaxConns, 1, 0); err != nil {
		t.Errorf("82 needed, 82 usable: %v", err)
	}
	if err := connectionBudget(91, config.DefaultPlatformDBMaxConns, 1, 0); err == nil {
		t.Error("82 needed, 81 usable: allowed")
	}
	// 4 pods of 41 is 164: two old ones draining beside two new ones.
	if err := connectionBudget(174, config.DefaultPlatformDBMaxConns, 2, 0); err != nil {
		t.Errorf("164 needed, 164 usable: %v", err)
	}
	if err := connectionBudget(173, config.DefaultPlatformDBMaxConns, 2, 0); err == nil {
		t.Error("164 needed, 163 usable: allowed")
	}
}

func TestTheBudgetReadsMaxConnectionsFromTheDatabase(t *testing.T) {
	for name, tc := range map[string]struct {
		answer   *sqlmock.Rows
		replicas int
		wantErr  bool
	}{
		"prod":              {sqlmock.NewRows([]string{"max_connections"}).AddRow("100"), 1, false},
		"two replicas":      {sqlmock.NewRows([]string{"max_connections"}).AddRow("100"), 2, true},
		"two with headroom": {sqlmock.NewRows([]string{"max_connections"}).AddRow("200"), 2, false},
		"not a number":      {sqlmock.NewRows([]string{"max_connections"}).AddRow("many"), 1, true},
	} {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		mock.ExpectQuery(`SHOW max_connections`).WillReturnRows(tc.answer)
		err = checkConnectionBudget(context.Background(), db, config.DefaultPlatformDBMaxConns, tc.replicas, 0)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err = %v, want error %v", name, err, tc.wantErr)
		}
		_ = db.Close()
	}
}

func TestAnUnreadableLimitRefusesToStart(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(`SHOW max_connections`).WillReturnError(errors.New("permission denied"))
	if err := checkConnectionBudget(context.Background(), db, config.DefaultPlatformDBMaxConns, 1, 0); err == nil {
		t.Fatal("a limit that could not be read let the server start")
	}
}

func TestEachPodOpensAtMostTheDocumentedConnections(t *testing.T) {
	// OPERATOR.md: 2 x PLATFORM_DB_MAX_CONNS + 1 at the default of 20.
	if got := pgstore.ConnectionsPerReplica(20); got != 41 {
		t.Fatalf("a replica at the default opens up to %d connections, the docs say 41", got)
	}
}

// The SSH tunnel listener holds one more connection per pod while sshbastion is on (EXC-966):
// 2 pods of 42 is 84, so it fits 94 and not 93. With the flag off the budget is unchanged.
func TestTheTunnelListenerIsInTheBudgetOnlyWhileTheFlagIsOn(t *testing.T) {
	if err := connectionBudget(94, config.DefaultPlatformDBMaxConns, 1, 1); err != nil {
		t.Errorf("84 needed, 84 usable: %v", err)
	}
	if err := connectionBudget(93, config.DefaultPlatformDBMaxConns, 1, 1); err == nil {
		t.Error("84 needed, 83 usable: allowed")
	}
	if err := connectionBudget(92, config.DefaultPlatformDBMaxConns, 1, 0); err != nil {
		t.Errorf("flag off must keep the old budget: %v", err)
	}
}
