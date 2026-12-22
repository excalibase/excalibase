//go:build integration

package service

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	_ "github.com/lib/pq"
	"github.com/testcontainers/testcontainers-go"
	pgmod "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// sqlExecer answers the service's psql call by running the statement on a real
// database and printing the row as psql -t -A does.
type sqlExecer struct{ db *sql.DB }

func (e sqlExecer) ExecInContainerStdin(ctx context.Context, _ string, cmd []string, _ string) (string, error) {
	row, err := e.db.QueryContext(ctx, cmd[len(cmd)-1])
	if err != nil {
		return "", err
	}
	defer row.Close()
	var lines []string
	for row.Next() {
		var a, b string
		if err := row.Scan(&a, &b); err != nil {
			return "", err
		}
		lines = append(lines, a+"|"+b)
	}
	return strings.Join(lines, "\n"), row.Err()
}

// smallPlanDatabase is a real Postgres made with the smallest plan's max_connections=60.
func smallPlanDatabase(t *testing.T) *sql.DB {
	t.Helper()
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (*pgmod.PostgresContainer, error) {
		return pgmod.Run(ctx, testimages.Postgres16Alpine,
			pgmod.WithDatabase("app"), pgmod.WithUsername("postgres"), pgmod.WithPassword("pw"),
			testcontainers.WithCmdArgs("-c", "max_connections=60"), pgready.Wait())
	}, func(ctx context.Context, c *pgmod.PostgresContainer) {
		if c != nil {
			_ = c.Terminate(ctx)
		}
	})
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = container.Terminate(context.Background()) })
	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(4)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// holdSessions keeps n more client sessions open next to the one that asks.
func holdSessions(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	for range n {
		c, err := db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
	}
}

// EXC-1081 against a real Postgres: the card counts the client sessions and
// reads the limit from the database itself.
func TestPerformanceConnectionFiguresOnARealDatabaseWithTheSmallestPlansLimit(t *testing.T) {
	ctx := context.Background()
	db := smallPlanDatabase(t)
	holdSessions(t, db, 3)
	var clients int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'client backend'").Scan(&clients); err != nil {
		t.Fatal(err)
	}

	store, _ := storage.NewFileSystemStore(t.TempDir())
	if err := store.Create(&domain.DatabaseInstance{ProjectID: testPerfDB, Namespace: "ctr-1", Status: "ACTIVE", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeDocker, DatabaseName: "app"}); err != nil {
		t.Fatal(err)
	}
	inst, err := store.FindByProjectID(testPerfDB)
	if err != nil {
		t.Fatal(err)
	}
	active, limit := NewPerformanceService(store, nil).WithDocker(sqlExecer{db: db}).connectionFigures(ctx, inst)
	if limit == nil || *limit != 60 {
		t.Fatalf("limit = %v, want the database's own 60 (not a session count)", ptrText(limit))
	}
	if active == nil || *active != clients || *active < 4 {
		t.Fatalf("connections = %v, want the %d client sessions (at least the 4 held)", ptrText(active), clients)
	}
}

func ptrText(n *int) string {
	if n == nil {
		return "none"
	}
	return fmt.Sprint(*n)
}
