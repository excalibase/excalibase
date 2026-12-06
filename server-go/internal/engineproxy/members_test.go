package engineproxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// EXC-683: the firewall lets only the platform's own containers reach a tenant database
// across the shared bridge, so the proxy names them, by what the engine knows of them.

const pinnedWatcher = "excalibase/watcher:1@sha256:aaaa"

func memberEngine(t *testing.T, networks map[string]any, containers map[string]string) *Handler {
	t.Helper()
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := stripVersion(r.URL.Path)
		if name, ok := strings.CutPrefix(path, "/networks/"); ok {
			network, found := networks[name]
			if !found {
				http.Error(w, `{"message":"network not found"}`, http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(network)
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/json")
		image, found := containers[id]
		if !found {
			http.Error(w, `{"message":"no such container"}`, http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Config": map[string]string{"Image": image}})
	}))
	t.Cleanup(engine.Close)
	target, _ := url.Parse(engine.URL)
	policy := testPolicy()
	policy.TenantMembers = []string{"excalibase-provisioning", "excalibase-auth"}
	// Monitored is not a member: the list for the fence is its own.
	policy.StatsContainers = []string{"excalibase-nats"}
	policy.CDCImages = []string{pinnedWatcher}
	return NewHandler(policy, target, http.DefaultTransport)
}

func endpoint(name, v4, v6 string) map[string]string {
	return map[string]string{"Name": name, "IPv4Address": v4, "IPv6Address": v6}
}

func TestResolveMembersNamesThePlatformsContainersAndAdmittedWatchers(t *testing.T) {
	handler := memberEngine(t, map[string]any{"excalibase-tenants": map[string]any{"Containers": map[string]any{
		"c1": endpoint("excalibase-provisioning", "172.19.0.5/16", ""),
		"c2": endpoint("excalibase-auth", "172.19.0.6/16", "fd00:19::6/64"),
		"c3": endpoint("excalibase-proj-a-watcher", "172.19.0.9/16", ""),
		// A database, and a container named like a watcher that runs another image.
		"c4": endpoint("excalibase-proj-a-db", "172.19.0.10/16", ""),
		"c5": endpoint("excalibase-proj-b-watcher", "172.19.0.11/16", ""),
		// A tenant that took the name of a platform service's cousin.
		"c6": endpoint("excalibase-authx", "172.19.0.12/16", ""),
		"c7": endpoint("excalibase-nats", "172.19.0.13/16", ""),
	}}}, map[string]string{"c3": pinnedWatcher, "c5": "evil/image:1"})
	lines, err := handler.ResolveMembers(context.Background(), []string{"excalibase-tenants"})
	if err != nil {
		t.Fatalf("ResolveMembers: %v", err)
	}
	want := "excalibase-tenants 172.19.0.5\nexcalibase-tenants 172.19.0.6\nexcalibase-tenants 172.19.0.9\nexcalibase-tenants fd00:19::6"
	if got := strings.Join(lines, "\n"); got != want {
		t.Fatalf("lines:\n%s\nwant:\n%s", got, want)
	}
}

func TestResolveMembersNeverGuesses(t *testing.T) {
	cases := map[string]map[string]any{
		"an address that is no address": {"Containers": map[string]any{"c1": endpoint("excalibase-auth", "172.19.0.6/16 -j ACCEPT", "")}},
		"no network":                    nil,
	}
	for name, network := range cases {
		networks := map[string]any{}
		if network != nil {
			networks["excalibase-tenants"] = network
		}
		lines, err := memberEngine(t, networks, nil).ResolveMembers(context.Background(), []string{"excalibase-tenants"})
		if name == "no network" {
			// Compose made none: nothing to name, and nothing to fail.
			if err != nil || len(lines) != 0 {
				t.Errorf("%s: %v %v", name, lines, err)
			}
			continue
		}
		if err == nil || len(lines) != 0 {
			t.Errorf("%s: resolved %v (err %v)", name, lines, err)
		}
	}
}

func TestResolveMembersNamesAnAdmittedDocumentWatcher(t *testing.T) {
	handler := memberEngine(t, map[string]any{"excalibase-tenants": map[string]any{"Containers": map[string]any{
		"c1": endpoint("excalibase-proj-a-docwatcher", "172.19.0.9/16", ""),
		"c2": endpoint("excalibase-proj-b-docwatcher", "172.19.0.11/16", ""),
		"c3": endpoint("excalibase-proj-c-xdocwatcher", "172.19.0.12/16", ""),
	}}}, map[string]string{"c1": pinnedWatcher, "c2": "evil/image:1", "c3": pinnedWatcher})
	lines, err := handler.ResolveMembers(context.Background(), []string{"excalibase-tenants"})
	if err != nil {
		t.Fatalf("ResolveMembers: %v", err)
	}
	if got, want := strings.Join(lines, "\n"), "excalibase-tenants 172.19.0.9"; got != want {
		t.Fatalf("lines:\n%s\nwant:\n%s", got, want)
	}
}
