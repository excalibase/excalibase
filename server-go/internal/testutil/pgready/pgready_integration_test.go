//go:build integration

package pgready

import (
	"context"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// An init script keeps the temporary server (unix socket only) up for a while;
// ready must mean the real server, reachable over TCP, not that one.
func TestWait_ReadyMeansTheRealServerAcceptsTCP(t *testing.T) {
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres17Alpine); err != nil {
		t.Fatal(err)
	}
	pg, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		// A fresh reader per try: a start that failed has already drained the last one.
		slowInit := testcontainers.ContainerFile{
			Reader:            strings.NewReader("#!/bin/sh\nsleep 10\n"),
			ContainerFilePath: "/docker-entrypoint-initdb.d/slow.sh",
			FileMode:          0o755,
		}
		return postgres.Run(ctx, testimages.Postgres17Alpine,
			postgres.WithDatabase("app"), postgres.WithUsername("postgres"), postgres.WithPassword("pw"),
			testcontainers.WithFiles(slowInit), Wait())
	}, containerstart.Terminate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Terminate(ctx) })

	output := containerexec.Must(ctx, t, pg, []string{"sh", "-c", `PGPASSWORD=pw psql -h 127.0.0.1 -U postgres -d app -tAc 'SELECT 1'`})
	if strings.TrimSpace(output) != "1" {
		t.Fatalf("ready was declared before TCP worked: psql printed %q, want 1", output)
	}
}
