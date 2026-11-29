package dockerapps

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"

	"github.com/excalibase/provisioning-poc/internal/config"
)

func TestAPlanThatDeniesWebSocketsHasTheEdgeRefuseTheUpgrade(t *testing.T) {
	h := newHarness(t, withLimiter)
	if err := h.deployLimited(config.PlanLimits{DenyWebSocket: true}, "dep-1"); err != nil {
		t.Fatal(err)
	}
	h.waitServing("dep-1")
	route := h.route()
	for _, want := range []string{"@upgrade header Upgrade *", "@connection header_regexp Connection (?i)upgrade", "@connect method CONNECT", "403"} {
		if !strings.Contains(route, want) {
			t.Fatalf("the route must refuse any upgrade or tunnel (h2c and x-tunnel as much as websocket) with 403, lacks %q:\n%s", want, route)
		}
	}
	if !strings.Contains(route, "reverse_proxy") {
		t.Errorf("everything else is still proxied:\n%s", route)
	}
}

func TestWebSocketsAreProxiedUnlessThePlanDeniesThem(t *testing.T) {
	h := newHarness(t, withLimiter)
	if err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000}, "dep-1"); err != nil {
		t.Fatal(err)
	}
	h.waitServing("dep-1")
	if !strings.Contains(h.route(), "reverse_proxy") || strings.Contains(h.route(), "@upgrade") {
		t.Errorf("a plan that allows WebSockets proxies them:\n%s", h.route())
	}
}

func TestEveryHostOfAnAppBlockIsRefusedTheUpgrade(t *testing.T) {
	record := &appRecord{Project: testProject, AppID: "app-01", AppName: "web", Port: 8080, Host: "web.apps.example.com",
		Domains: []string{"shop.example.org"}, Serving: []string{"excalibase-app-0123456789ab-01234567-0"}, DenyWebSocket: true}
	h := newHarness(t, nil)
	route, err := h.rt.renderRoute(record)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(route, "@upgrade header Upgrade *") != 2 {
		t.Errorf("the platform host and the custom domain are both refused:\n%s", route)
	}
}

func TestANotRunningAppIsStillServedItsNoticeNotTheRefusal(t *testing.T) {
	record := &appRecord{Project: testProject, AppID: "app-01", AppName: "web", Port: 8080, Host: "web.apps.example.com", DenyWebSocket: true}
	h := newHarness(t, nil)
	route, err := h.rt.renderRoute(record)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(route, "not running") {
		t.Errorf("a stopped app says so: %s", route)
	}
	if strings.Contains(route, "@upgrade") {
		t.Errorf("a stopped app has nothing to refuse: %s", route)
	}
}

func (h *harness) waitServing(deployID string) {
	h.t.Helper()
	if err := h.rt.WaitForAppRollout(context.Background(), testDB, k8s.AppObjectName("web"), deployID, time.Second); err != nil {
		h.t.Fatalf("rollout: %v", err)
	}
}
