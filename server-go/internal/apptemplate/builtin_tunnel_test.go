package apptemplate

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func tunnelTemplate(t *testing.T) *Template {
	t.Helper()
	catalog, err := Builtins()
	if err != nil {
		t.Fatalf("builtins: %v", err)
	}
	tpl, ok := catalog.Get("cloudflare-tunnel")
	if !ok {
		t.Fatal("the cloudflare-tunnel template is missing")
	}
	return tpl
}

var pinnedCloudflared = regexp.MustCompile(`^cloudflare/cloudflared@sha256:[0-9a-f]{64}$`)

// EXC-926: the customer's own cloudflared, pinned by digest, behind its flag, in the catalog.
func TestTunnelTemplateIsAPinnedFlaggedCatalogEntry(t *testing.T) {
	tpl := tunnelTemplate(t)
	if !tpl.Catalog || tpl.Feature != "tunneltemplate" || tpl.Category != "network" || tpl.License != "Apache-2.0" {
		t.Fatalf("template %+v", tpl)
	}
	if len(tpl.Apps) != 1 || !pinnedCloudflared.MatchString(tpl.Apps[0].Image) {
		t.Fatalf("apps %+v", tpl.Apps)
	}
}

// It takes the customer's tunnel token as its one input, kept as a secret, never generated or shown.
func TestTunnelTemplateRequiresTheTunnelToken(t *testing.T) {
	tpl := tunnelTemplate(t)
	if len(tpl.Inputs) != 1 || tpl.Inputs[0].Name != "TUNNEL_TOKEN" {
		t.Fatalf("inputs %+v", tpl.Inputs)
	}
	app := tpl.Apps[0]
	if len(app.Env) != 1 || app.Env[0].Name != "TUNNEL_TOKEN" || ValueSource(app.Env[0].Value) != SourceInput || app.Env[0].ShowOnce {
		t.Fatalf("env %+v", app.Env)
	}
	if strings.Contains(tpl.Source, "--token") {
		t.Fatal("the token must reach cloudflared by its variable, never on the command line")
	}
}

// No public route, no HTTP port, no disk; ready only when the tunnel is connected (/ready on metrics); nothing in the project connects to it.
func TestTunnelTemplateHasNoPublicIngress(t *testing.T) {
	tpl := tunnelTemplate(t)
	app := tpl.Apps[0]
	if !app.Internal || app.Port != 0 || app.HealthCheckPath != "/ready" || app.Disk != nil || *app.Replicas != 1 {
		t.Fatalf("app %+v", app)
	}
	if !slices.Equal(app.InternalPorts, []int{2000}) || !slices.Contains(app.Args, "0.0.0.0:2000") {
		t.Fatalf("the only port is cloudflared's metrics, the health probe: %v %v", app.InternalPorts, app.Args)
	}
	if facts := tpl.Facts(); facts.NeedsPrivateNetwork || facts.NeedsDatabase || facts.DiskBytes != 0 || !facts.TakesInputs {
		t.Fatalf("facts %+v", facts)
	}
}

// It dials out only to Cloudflare and the project's databases, and never updates itself.
func TestTunnelTemplateIsFencedAndPinned(t *testing.T) {
	app := tunnelTemplate(t).Apps[0]
	if app.Egress != apphost.EgressCloudflareTunnel {
		t.Fatalf("egress %q", app.Egress)
	}
	if !slices.Contains(app.Args, "--no-autoupdate") || app.MinMemory != "" {
		t.Fatalf("args %v, min memory %q (Free's 256Mi holds it)", app.Args, app.MinMemory)
	}
}

// The proxy guard (EXC-755) must not take the connector for a proxy node.
func TestTunnelTemplateIsNoProxyFinding(t *testing.T) {
	app := tunnelTemplate(t).Apps[0]
	names := []string{}
	for _, v := range app.Env {
		names = append(names, v.Name)
	}
	if finding := abuse.FindProxy(app.Image, app.Name, names); finding != nil {
		t.Fatalf("taken for a proxy: %s", finding.Reason())
	}
}
