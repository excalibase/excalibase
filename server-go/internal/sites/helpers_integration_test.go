//go:build integration

package sites_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"net/url"
	"sync"
	"testing"

	pgmod "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/excalibase/provisioning-poc/internal/cfworkers"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// One migrated platform database serves every test in the package; each test uses its own ids.
var (
	sharedPlatformOnce sync.Once
	sharedPlatform     *postgres.Store
	sharedPlatformErr  error
)

func platformDB(t *testing.T) *postgres.Store {
	t.Helper()
	sharedPlatformOnce.Do(func() { sharedPlatform, sharedPlatformErr = startPlatformDB() })
	if sharedPlatformErr != nil {
		t.Fatalf("start platform database: %v", sharedPlatformErr)
	}
	return sharedPlatform
}

func startPlatformDB() (*postgres.Store, error) {
	ctx := context.Background()
	password := testutil.FixturePassword("sites-itest")
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		return nil, err
	}
	container, err := containerstart.Start(ctx, func() (*pgmod.PostgresContainer, error) {
		return pgmod.Run(ctx, testimages.Postgres16Alpine,
			pgmod.WithDatabase("platform_test"),
			pgmod.WithUsername("platform"),
			pgmod.WithPassword(password),
			pgready.Wait(),
		)
	}, containerstart.Terminate)
	if err != nil {
		return nil, err
	}
	host, err := container.Host(ctx)
	if err != nil {
		return nil, err
	}
	port, err := container.MappedPort(ctx, "5432/tcp")
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "postgres", User: url.UserPassword("platform", password),
		Host: fmt.Sprintf("%s:%s", host, port.Port()), Path: "platform_test", RawQuery: "sslmode=disable"}
	store, err := postgres.New(dsn.String())
	if err != nil {
		return nil, err
	}
	if err := store.RelaxOrgGuardForTests(); err != nil {
		return nil, err
	}
	return store, nil
}

// acceptingPublisher is a CDN that already holds every file.
type acceptingPublisher struct{}

func (acceptingPublisher) StartUploadSession(context.Context, string, map[string]cfworkers.ManifestEntry) (cfworkers.UploadSession, error) {
	return cfworkers.UploadSession{JWT: "completion"}, nil
}

func (acceptingPublisher) UploadBucket(context.Context, string, []cfworkers.Asset) (string, error) {
	return "completion", nil
}

func (acceptingPublisher) PutScript(context.Context, string, cfworkers.ScriptVersion) error {
	return nil
}

func (acceptingPublisher) DeleteScript(context.Context, string) error { return nil }

func (acceptingPublisher) PutKV(context.Context, string, string) error { return nil }

func (acceptingPublisher) DeleteKV(context.Context, string) error { return nil }

func sampleArchive(t *testing.T) []byte {
	t.Helper()
	var raw bytes.Buffer
	zipped := gzip.NewWriter(&raw)
	archive := tar.NewWriter(zipped)
	for name, body := range map[string]string{"./index.html": "<div id=app></div>", "./assets/app.js": "1"} {
		if err := archive.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatalf("header: %v", err)
		}
		if _, err := archive.Write([]byte(body)); err != nil {
			t.Fatalf("body: %v", err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatalf("tar: %v", err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatalf("gzip: %v", err)
	}
	return raw.Bytes()
}
