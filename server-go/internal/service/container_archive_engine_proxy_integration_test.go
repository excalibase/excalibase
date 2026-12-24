//go:build integration

package service

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/client"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// throughProxy are the engine clients of a single host: they reach the real engine through the engine
// proxy, which is what the platform talks to there (EXC-1232).
func throughProxy(t *testing.T) (*client.Client, provisioner.DockerClient) {
	t.Helper()
	socket := strings.TrimPrefix(client.DefaultDockerHost, "unix://")
	if host, ok := strings.CutPrefix(os.Getenv("DOCKER_HOST"), "unix://"); ok {
		socket = host
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "unix", socket)
	}}
	policy := engineproxy.Policy{ManagedLabel: engineproxy.ManagedLabel, ContainerPrefix: "excalibase-"}
	proxy := httptest.NewServer(engineproxy.NewHandler(policy, &url.URL{Scheme: "http", Host: "engine"}, transport))
	t.Cleanup(proxy.Close)
	host := "tcp://" + strings.TrimPrefix(proxy.URL, "http://")
	sdk, err := client.NewClientWithOpts(client.WithHost(host), client.WithAPIVersionNegotiation())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdk.Close() })
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{Host: host})
	if err != nil {
		t.Fatal(err)
	}
	return sdk, docker
}

// projectContainer is the name and labels the proxy asks of a project's database container.
func projectContainer() (string, map[string]string) {
	return "excalibase-it1232-" + strconv.FormatInt(time.Now().UnixNano(), 36),
		map[string]string{engineproxy.ManagedLabel: "true", "excalibase.project": "p1"}
}
