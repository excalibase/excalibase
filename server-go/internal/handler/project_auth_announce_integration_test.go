//go:build integration

package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/natsauth"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"github.com/nats-io/nats.go"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// EXC-1112: the announcement reaches the subject auth subscribes to, over a real bus.
func TestSavingAHookReachesTheBus(t *testing.T) {
	url := startAnnounceNATS(t)
	opts, err := natsauth.ClientOptions(natsauth.PrincipalProvisioning, "", "CDC")
	if err != nil {
		t.Fatalf("ClientOptions: %v", err)
	}
	publisher, err := service.NewPolicyChangePublisher(url, opts...)
	if err != nil {
		t.Fatalf("publisher: %v", err)
	}
	t.Cleanup(publisher.Close)

	subscriber, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("subscriber: %v", err)
	}
	t.Cleanup(subscriber.Close)
	messages, err := subscriber.SubscribeSync("policies.*.changed")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := subscriber.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	f := setupHooksHandler(t)
	f.hooks.secretSet[testOAuthProject] = true
	f.handler.svc.SetProjectEventPublisher(publisher)
	body := map[string]any{"enabled": true, "url": testHookURL}
	if w := doJSON(f.router, http.MethodPut, testHookClaims, body); w.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", w.Code, w.Body.String())
	}

	message, err := messages.NextMsg(5 * time.Second)
	if err != nil {
		t.Fatalf("no announcement: %v", err)
	}
	var event domain.PolicyChangeEvent
	if err := json.Unmarshal(message.Data, &event); err != nil {
		t.Fatalf("payload %s: %v", message.Data, err)
	}
	if message.Subject != "policies."+testOAuthProject+".changed" || event.ProjectID != testOAuthProject || event.Kind != "project" {
		t.Fatalf("subject %s, event %+v", message.Subject, event)
	}
}

func startAnnounceNATS(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, testimages.NATS210Alpine); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image:        testimages.NATS210Alpine,
				ExposedPorts: []string{"4222/tcp"},
				WaitingFor:   wait.ForLog("Server is ready").WithStartupTimeout(60 * time.Second),
			},
			Started: true,
		})
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start nats: %v", err)
	}
	t.Cleanup(func() { _ = container.Terminate(ctx) })
	endpoint, err := container.PortEndpoint(ctx, "4222/tcp", "nats")
	if err != nil {
		t.Fatalf("endpoint: %v", err)
	}
	return endpoint
}
