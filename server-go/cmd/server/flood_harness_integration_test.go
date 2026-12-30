//go:build integration

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

const (
	floodServeDSN = "FLOOD_SERVE_DSN"
	floodListens  = "the flood server listens on "
	floodMemory   = 512 << 20
	floodAttacker = "203.0.113.9"
)

// serveFloodIfAsked is the other half of the flood test below: in the container
// it starts, this test binary is the server and runs no test of the package.
func serveFloodIfAsked() {
	if os.Getenv(floodServeDSN) == "" {
		return
	}
	testing.Main(func(string, string) (bool, error) { return true, nil },
		[]testing.InternalTest{{Name: "floodServer", F: serveFlood}}, nil, nil)
}

func serveFlood(t *testing.T) {
	dsn := os.Getenv(floodServeDSN)
	applyMemoryLimit(os.Getenv) // as runServer does
	store, err := postgres.New(dsn)
	if err != nil {
		t.Fatal(err)
	}
	instances := fakestore.NewInstances()
	functions := edgefn.NewFunctionStore(t.TempDir())
	deps := policyDeps(t, instances, &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}, functions)
	serveFloodFunction(t, deps, instances, functions)
	deps.authHandler, _ = newStudioAuthHandlers(config.AppConfig{LoginAccountFailureCap: handler.DefaultAccountFailureCap},
		nil, store, nil, ratelimit.NewMemory(), nil)
	edge, err := clientaddr.ParseTrustedProxies("127.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.AppConfig{DeploymentMode: "cloud", TrustedProxyCIDRs: edge}
	public, _ := newListeners(cfg, buildRouter(cfg, store, instances, deps))
	// A port chosen by the test could be taken by another test before it is used here.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("\n%s%s\n", floodListens, listener.Addr())
	t.Fatal(public.Serve(listener))
}

// floodServer starts this test binary, built without cgo, as the server in a
// container with limited memory and half a processor.
type floodServer struct {
	addr      string
	container testcontainers.Container
}

func startFloodServer(t *testing.T, dsn string, runtimeURL ...string) floodServer {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "server.test")
	build := exec.Command("go", "test", "-c", "-tags", "integration", "-o", binary, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the server: %v\n%s", err, out)
	}
	if err := imagepull.EnsureLocal(t.Context(), testimages.Postgres16Alpine); err != nil {
		t.Fatal(err)
	}
	server, err := containerstart.Start(t.Context(), func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(t.Context(), testcontainers.GenericContainerRequest{Started: true,
			ContainerRequest: testcontainers.ContainerRequest{
				Image:      testimages.Postgres16Alpine,
				Entrypoint: []string{"/server.test", "-test.timeout=0"},
				Env:        map[string]string{floodServeDSN: dsn, floodRuntimeURL: strings.Join(runtimeURL, "")},
				Files:      []testcontainers.ContainerFile{{HostFilePath: binary, ContainerFilePath: "/server.test", FileMode: 0o755}},
				HostConfigModifier: func(host *container.HostConfig) {
					host.NetworkMode = "host"
					host.Memory, host.MemorySwap, host.NanoCPUs = floodMemory, floodMemory, 500_000_000
				},
				WaitingFor: wait.ForLog(floodListens).WithStartupTimeout(time.Minute),
			}})
	}, containerstart.Terminate)
	testcontainers.CleanupContainer(t, server)
	if err != nil {
		t.Fatal(err)
	}
	s := floodServer{container: server}
	_, told, _ := strings.Cut(s.logs(t), floodListens)
	s.addr, _, _ = strings.Cut(told, "\n")
	if s.addr = strings.TrimSpace(s.addr); s.addr == "" {
		t.Fatalf("the server did not say where it listens:\n%s", s.logs(t))
	}
	return s
}

func (s floodServer) logs(t *testing.T) string {
	reader, err := s.container.Logs(context.Background())
	if err != nil {
		return err.Error()
	}
	all, _ := io.ReadAll(reader)
	return string(all[max(0, len(all)-4000):])
}

func (s floodServer) alive(t *testing.T) (bool, string) {
	state, err := s.container.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	said := fmt.Sprintf("status %s, killed for memory %t, exit %d", state.Status, state.OOMKilled, state.ExitCode)
	if !state.Running {
		said += "\n" + s.logs(t)
	}
	return state.Running, said
}

// peak is the most memory the container has held.
func (s floodServer) peak(t *testing.T) string {
	_, out, err := containerexec.Run(context.Background(), s.container, []string{"cat", "/sys/fs/cgroup/memory.peak"})
	if err != nil {
		return err.Error()
	}
	return strings.TrimSpace(out)
}

// floodDatabase is the platform database with one account that can sign in.
func floodDatabase(t *testing.T) (dsn, password string) {
	t.Helper()
	store, dsn := pgstore.NewWithURL(t)
	password = testutil.FixturePassword("flood")
	hash, err := auth.HashPassword(t.Context(), password)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateUser(t.Context(), &domain.User{ID: "u-flood", Username: "flood-user", Email: "flood@example.test",
		PasswordHash: hash, Role: "user", Active: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`UPDATE users SET email_verified_at = now() WHERE id = 'u-flood'`); err != nil {
		t.Fatal(err)
	}
	return dsn, password
}
