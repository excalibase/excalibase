//go:build integration

package pgonce_test

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testca"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// A server of this package's own, with and without TLS on one port: pgtemplate has no TLS and is shared,
// so no test may crash it.
var (
	starting sync.Once
	server   *postgres.PostgresContainer
	address  string
)

const withTLS = `#!/bin/sh
set -e
cp /tls/server.crt /tls/server.key "$PGDATA/"
chmod 600 "$PGDATA/server.key"
echo "ssl = on" >> "$PGDATA/postgresql.conf"
`

func TestMain(m *testing.M) {
	code := m.Run()
	if server != nil {
		_ = server.Terminate(context.Background())
	}
	os.Exit(code)
}

func needServer(t testing.TB) {
	t.Helper()
	starting.Do(func() { start(t) })
	if address == "" {
		t.Fatal("the server did not start")
	}
}

func start(t testing.TB) {
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres17Alpine); err != nil {
		t.Fatal(err)
	}
	pair := testca.New(t, "pgonce").Issue(t, "localhost")
	file := func(name, content string, mode int64) testcontainers.ContainerFile {
		return testcontainers.ContainerFile{Reader: strings.NewReader(content), ContainerFilePath: name, FileMode: mode}
	}
	var err error
	server, err = containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, testimages.Postgres17Alpine, postgres.WithDatabase("postgres"), postgres.WithUsername("postgres"), postgres.WithPassword("t"),
			testcontainers.WithFiles(file("/tls/server.crt", pair.CertPEM, 0o644), file("/tls/server.key", pair.KeyPEM, 0o644), file("/docker-entrypoint-initdb.d/tls.sh", withTLS, 0o755)),
			pgready.Wait())
	}, containerstart.Terminate)
	if err != nil {
		t.Fatal(err)
	}
	host, err := server.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	port, err := server.MappedPort(ctx, "5432/tcp")
	if err != nil {
		t.Fatal(err)
	}
	address = host + ":" + port.Port()
}
