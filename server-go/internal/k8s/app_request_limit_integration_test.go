//go:build integration

package k8s

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// edgeConfig serves two apps with the rules their Services carry; X-Src stands in for the client address.
func edgeConfig(rules string) string {
	config := `global
defaults
  mode http
  timeout connect 5s
  timeout client 30s
  timeout server 30s
frontend edge
  bind :8080
  http-request set-src req.hdr(X-Src)
  use_backend second if { req.hdr(host) -m beg second }
  default_backend first
frontend app
  bind :9000
  http-request return status 200 content-type text/plain string ok
`
	for _, name := range []string{"first", "second"} {
		config += "backend " + name + "\n  " + strings.ReplaceAll(rules, "\n", "\n  ") + "\n  server app 127.0.0.1:9000\n"
	}
	return config
}

func startEdge(ctx context.Context, t *testing.T, rules string) string {
	t.Helper()
	if err := imagepull.EnsureLocal(ctx, testimages.HAProxy32Alpine); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image:        testimages.HAProxy32Alpine,
				ExposedPorts: []string{"8080/tcp"},
				Files: []testcontainers.ContainerFile{{Reader: strings.NewReader(edgeConfig(rules)),
					ContainerFilePath: "/usr/local/etc/haproxy/haproxy.cfg", FileMode: 0o644}},
				WaitingFor: wait.ForHTTP("/").WithPort("8080/tcp").WithStartupTimeout(time.Minute),
			},
			Started: true,
		})
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("HAProxy does not start with the app's rules: %v", err)
	}
	t.Cleanup(func() { _ = container.Terminate(context.Background()) })
	endpoint, err := container.PortEndpoint(ctx, "8080/tcp", "http")
	if err != nil {
		t.Fatal(err)
	}
	return endpoint
}

// refused sends count requests from one address and returns how many were answered 429.
func refused(t *testing.T, endpoint, host, source string, count int) int {
	t.Helper()
	limited := 0
	for range count {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, endpoint, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		req.Header.Set("X-Src", source)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusOK:
		case http.StatusTooManyRequests:
			limited++
			if resp.Header.Get("Retry-After") == "" {
				t.Fatal("a refused visitor is not told when to come back")
			}
		default:
			t.Fatalf("status %d", resp.StatusCode)
		}
	}
	return limited
}

func TestHAProxyLimitsOneVisitorOfOneAppAndNobodyElse(t *testing.T) {
	for name, bits := range map[string]int64{"with a bandwidth cap": 80_000_000, "without": 0} {
		t.Run(name, func(t *testing.T) {
			endpoint := startEdge(context.Background(), t, edgeLimitAnnotations(minimalApp(), bits)[haproxyBackendSnippet])
			steps := []struct {
				what, host, source string
				count              int
				limited            bool
			}{
				{"a page that loads 600 files", "first", "10.0.0.5", 600, false},
				{"a flood", "first", "10.0.0.1", 1300, true},
				{"the same visitor at another app", "second", "10.0.0.1", 20, false},
				{"another visitor of the flooded app", "first", "10.0.0.2", 20, false},
				{"an IPv6 flood, first address", "first", "2001:db8:1:2::1", 700, false},
				{"an IPv6 flood, next address of the same network", "first", "2001:db8:1:2::ffff", 700, true},
				{"another IPv6 network", "first", "2001:db8:1:3::1", 20, false},
			}
			for _, step := range steps {
				if got := refused(t, endpoint, step.host, step.source, step.count); (got > 0) != step.limited {
					t.Errorf("%s: %d of %d refused, want refusals: %v", step.what, got, step.count, step.limited)
				}
			}
			waitUntilServed(t, endpoint, "10.0.0.1")
		})
	}
}

// waitUntilServed: a visitor who stops flooding is let in again by itself.
func waitUntilServed(t *testing.T, endpoint, source string) {
	t.Helper()
	start := time.Now()
	for time.Since(start) < 40*time.Second {
		if refused(t, endpoint, "first", source, 1) == 0 {
			t.Logf("served again after %s", time.Since(start).Round(time.Second))
			return
		}
		time.Sleep(time.Second)
	}
	t.Error("the visitor stays refused 40 seconds after the flood")
}
